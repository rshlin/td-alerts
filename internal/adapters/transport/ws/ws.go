// Package ws opens client WebSocket connections and hands out their raw frames.
package ws

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"td-alerts/internal/adapters/framing"
	"td-alerts/internal/adapters/transport"
	"td-alerts/internal/ports"
)

const (
	defaultHeartbeatEvery = 10 * time.Second
	writeTimeout          = 10 * time.Second
)

// Config describes the feed. Its URL may carry an API key in the query, so errors never
// include the URL.
type Config struct {
	URL    string
	Header http.Header
	// Subscribe, if set, is sent as a text message right after the handshake.
	Subscribe string
	// Heartbeat, if set, is sent as a text message every HeartbeatEvery, by default 10 s.
	Heartbeat      string
	HeartbeatEvery time.Duration
}

type client struct {
	cfg Config
	tls *tls.Config
}

// New returns a transport for ws:// and wss:// URLs. The context of Open bounds only the
// opening; Close ends the connection. The connection needs the WebSocket framing.
func New(cfg Config) ports.Transport {
	if cfg.HeartbeatEvery <= 0 {
		cfg.HeartbeatEvery = defaultHeartbeatEvery
	}
	return &client{cfg: cfg}
}

func (c *client) Open(ctx context.Context) (io.ReadWriteCloser, error) {
	u, err := url.Parse(c.cfg.URL)
	if err != nil {
		return nil, errors.New("websocket: invalid URL")
	}
	port := u.Port()
	switch {
	case u.Scheme == "ws" && port == "":
		port = "80"
	case u.Scheme == "wss" && port == "":
		port = "443"
	case u.Scheme != "ws" && u.Scheme != "wss":
		return nil, fmt.Errorf("websocket: unsupported URL scheme %q", u.Scheme)
	}

	ctx, cancel := context.WithTimeout(ctx, transport.OpenTimeout)
	defer cancel()
	raw, readBuffer, err := transport.Dial(ctx, net.JoinHostPort(u.Hostname(), port))
	if err != nil {
		return nil, fmt.Errorf("websocket: %w", err)
	}
	if u.Scheme == "wss" {
		raw = tls.Client(raw, c.tlsConfig(u.Hostname()))
	}
	// A deadline in the past fails the pending read or write at once.
	stop := context.AfterFunc(ctx, func() { _ = raw.SetDeadline(time.Unix(1, 0)) })
	head, err := c.handshake(raw, u)
	if !stop() {
		err = ctx.Err()
	}
	if err != nil {
		_ = raw.Close()
		return nil, fmt.Errorf("websocket: handshake: %w", err)
	}

	conn := &conn{raw: raw, head: head, readBuffer: readBuffer, done: make(chan struct{})}
	if c.cfg.Heartbeat != "" {
		conn.heartbeat.Go(func() { conn.beat([]byte(c.cfg.Heartbeat), c.cfg.HeartbeatEvery) })
	}
	return conn, nil
}

func (c *client) tlsConfig(host string) *tls.Config {
	cfg := c.tls.Clone()
	if cfg == nil {
		cfg = new(tls.Config)
	}
	cfg.ServerName = host
	cfg.NextProtos = []string{"http/1.1"}
	return cfg
}

// handshake upgrades raw, sends the subscribe message and returns the bytes that the
// server sent behind its response head.
func (c *client) handshake(raw net.Conn, u *url.URL) ([]byte, error) {
	var nonce [16]byte
	_, _ = rand.Read(nonce[:]) // never fails
	key := base64.StdEncoding.EncodeToString(nonce[:])

	header := c.cfg.Header.Clone()
	if header == nil {
		header = make(http.Header)
	}
	header.Set("Upgrade", "websocket")
	header.Set("Connection", "Upgrade")
	header.Set("Sec-WebSocket-Version", "13")
	header.Set("Sec-WebSocket-Key", key)
	req := &http.Request{Method: http.MethodGet, URL: u, Host: u.Host, Header: header}
	if err := req.Write(raw); err != nil {
		return nil, err
	}

	br := bufio.NewReader(raw)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		return nil, transport.RequestError(err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		// The body stays open: closing it would first read it to its end.
		return nil, fmt.Errorf("unexpected status %d", resp.StatusCode)
	}
	_ = resp.Body.Close()
	switch got := resp.Header; {
	case !strings.EqualFold(got.Get("Upgrade"), "websocket"),
		!strings.Contains(strings.ToLower(strings.Join(got.Values("Connection"), ",")), "upgrade"):
		return nil, errors.New("the server did not upgrade to websocket")
	case got.Get("Sec-WebSocket-Accept") != AcceptKey(key):
		return nil, errors.New("wrong Sec-WebSocket-Accept")
	case got.Get("Sec-WebSocket-Extensions") != "":
		return nil, errors.New("the server chose an extension that was not offered")
	case got.Get("Sec-WebSocket-Protocol") != "" && header.Get("Sec-WebSocket-Protocol") == "":
		return nil, errors.New("the server chose a subprotocol that was not offered")
	}
	if c.cfg.Subscribe != "" {
		if _, err := raw.Write(framing.AppendFrame(nil, framing.OpText, []byte(c.cfg.Subscribe), true)); err != nil {
			return nil, err
		}
	}
	return br.Peek(br.Buffered())
}

// AcceptKey returns the server's answer to a Sec-WebSocket-Key.
func AcceptKey(key string) string {
	sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	return base64.StdEncoding.EncodeToString(sum[:])
}

type conn struct {
	raw        net.Conn
	head       []byte // received with the handshake, read before raw
	readBuffer int

	writing   sync.Mutex
	done      chan struct{}
	closing   sync.Once
	heartbeat sync.WaitGroup
}

func (c *conn) Read(p []byte) (int, error) {
	if len(c.head) == 0 {
		return c.raw.Read(p)
	}
	n := copy(p, c.head)
	c.head = c.head[n:]
	if len(c.head) == 0 {
		c.head = nil
	}
	return n, nil
}

// Write sends p, which must be one whole frame. It is safe for concurrent use.
func (c *conn) Write(p []byte) (int, error) {
	c.writing.Lock()
	defer c.writing.Unlock()
	if err := c.raw.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
		return 0, err
	}
	return c.raw.Write(p)
}

// Close also ends a blocked Read or Write and waits for the heartbeat goroutine.
func (c *conn) Close() error {
	var err error
	c.closing.Do(func() {
		close(c.done)
		err = c.raw.Close()
		c.heartbeat.Wait()
	})
	return err
}

// ReadBufferSize is the kernel's receive buffer in bytes, 0 if unknown.
func (c *conn) ReadBufferSize() int { return c.readBuffer }

func (c *conn) beat(msg []byte, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	var frame []byte
	for {
		select {
		case <-c.done:
			return
		case <-ticker.C:
		}
		frame = framing.AppendFrame(frame[:0], framing.OpText, msg, true)
		if _, err := c.Write(frame); err != nil {
			select {
			case <-c.done:
			default:
				slog.Warn("feed heartbeat failed, closing the connection", "error", err)
				_ = c.raw.Close()
			}
			return
		}
	}
}
