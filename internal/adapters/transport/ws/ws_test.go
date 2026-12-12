package ws

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"td-alerts/internal/adapters/framing"
)

const query = "?apiKey=s3cret"

// upgrade accepts the WebSocket handshake and sends first in the same write as the
// response head.
func upgrade(t *testing.T, w http.ResponseWriter, r *http.Request, first []byte) net.Conn {
	conn, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		t.Error(err)
		return nil
	}
	head := "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: keep-alive\r\nConnection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + AcceptKey(r.Header.Get("Sec-WebSocket-Key")) + "\r\n\r\n"
	if _, err := conn.Write(append([]byte(head), first...)); err != nil {
		t.Error(err)
	}
	return conn
}

func wsURL(srv *httptest.Server) string {
	return "ws" + strings.TrimPrefix(srv.URL, "http") + "/feed" + query
}

// The example of RFC 6455, section 1.3.
func TestAcceptKey(t *testing.T) {
	if got := AcceptKey("dGhlIHNhbXBsZSBub25jZQ=="); got != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		t.Fatal(got)
	}
}

func TestWSKeepsBytesAfterHandshake(t *testing.T) {
	var want []byte
	for range 100 {
		want = framing.AppendFrame(want, framing.OpText, []byte(`{"ev":"T"}`), false)
	}
	early, late := want[:333], want[333:]
	release := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != query[1:] || r.Header.Get("Authorization") != "token" || r.Header.Get("Sec-WebSocket-Extensions") != "" {
			t.Errorf("request %s %v", r.URL, r.Header)
		}
		conn := upgrade(t, w, r, early)
		<-release
		if _, err := conn.Write(late); err != nil {
			t.Error(err)
		}
		_ = conn.Close()
	})
	plain, secure := httptest.NewServer(handler), httptest.NewTLSServer(handler)
	defer plain.Close()
	defer secure.Close()
	defer close(release)

	for _, srv := range []*httptest.Server{plain, secure} {
		t.Run(wsURL(srv)[:3], func(t *testing.T) {
			c := client{cfg: Config{URL: wsURL(srv), Header: http.Header{"Authorization": {"token"}}}}
			if srv == secure {
				c.tls = srv.Client().Transport.(*http.Transport).TLSClientConfig
			}
			opened, err := c.Open(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			conn := opened.(*conn)
			defer func() { _ = conn.Close() }()
			if err := conn.raw.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			got := make([]byte, len(early))
			if _, err := io.ReadFull(conn, got); err != nil {
				t.Fatal(err)
			}
			release <- struct{}{}
			rest, err := io.ReadAll(conn)
			if err != nil {
				t.Fatal(err)
			}
			if got = append(got, rest...); !bytes.Equal(got, want) {
				t.Fatalf("got %d bytes, want the %d bytes sent after the handshake", len(got), len(want))
			}
			if size := conn.ReadBufferSize(); size <= 0 {
				t.Fatalf("read buffer size %d", size)
			}
		})
	}
}

// The subscribe message, heartbeats and pongs share the connection. The server must see
// whole masked frames, the subscribe message first.
func TestWSClientFrames(t *testing.T) {
	const pings = 500
	var pingFrames []byte
	for range pings {
		pingFrames = framing.AppendFrame(pingFrames, framing.OpPing, []byte("ping payload"), false)
	}
	received := make(chan []byte, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn := upgrade(t, w, r, pingFrames)
		data, err := io.ReadAll(conn)
		if err != nil {
			t.Error(err)
		}
		received <- data
	}))
	defer srv.Close()

	conn, err := New(Config{
		URL: wsURL(srv), Subscribe: "subscribe", Heartbeat: "heartbeat", HeartbeatEvery: 50 * time.Microsecond,
	}).Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, len(pingFrames))
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatal(err)
	}
	framer := framing.WebSocket().NewFramer(conn)
	for len(buf) > 0 {
		_, advance, err := framer.Next(buf)
		if err != nil {
			t.Fatal(err)
		}
		buf = buf[advance:]
		time.Sleep(20 * time.Microsecond)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}

	data := <-received
	pongs, heartbeats := 0, 0
	framer = framing.WebSocket().NewFramer(io.Discard)
	for first := true; len(data) > 0; first = false {
		opcode, masked := data[0]&0x0f, data[1]&0x80 != 0
		msg, advance, err := framer.Next(data)
		if err != nil || advance == 0 || !masked {
			t.Fatalf("advance %d, masked %v, error %v", advance, masked, err)
		}
		switch {
		case first && string(msg) == "subscribe":
		case string(msg) == "heartbeat":
			heartbeats++
		case opcode == framing.OpPong && bytes.HasSuffix(data[:advance], []byte("ping payload")):
			pongs++
		default:
			t.Fatalf("unexpected frame: opcode %d, message %q", opcode, msg)
		}
		data = data[advance:]
	}
	if pongs != pings || heartbeats == 0 {
		t.Fatalf("%d pongs for %d pings, %d heartbeats", pongs, pings, heartbeats)
	}
}

func TestOpenFailsWithoutLeakingTheQuery(t *testing.T) {
	respond := func(head string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			accept := AcceptKey(r.Header.Get("Sec-WebSocket-Key"))
			_, _ = io.WriteString(conn, strings.ReplaceAll(head, "$accept", accept))
			_ = conn.Close()
		}))
		t.Cleanup(srv.Close)
		return wsURL(srv)
	}
	closed := httptest.NewServer(nil)
	closed.Close()

	const switching = "HTTP/1.1 101 Switching Protocols\r\n"
	const upgraded = switching + "Upgrade: websocket\r\nConnection: Upgrade\r\n"
	for name, url := range map[string]string{
		"echo in the status":      respond("HTTP/1.1 401 " + query + "\r\n\r\n"),
		"echo in a bad header":    respond(upgraded + query + "\r\n\r\n"),
		"wrong accept key":        respond(upgraded + "Sec-WebSocket-Accept: x\r\n\r\n"),
		"no upgrade":              respond(switching + "Sec-WebSocket-Accept: $accept\r\n\r\n"),
		"unrequested extension":   respond(upgraded + "Sec-WebSocket-Accept: $accept\r\nSec-WebSocket-Extensions: permessage-deflate\r\n\r\n"),
		"unrequested subprotocol": respond(upgraded + "Sec-WebSocket-Accept: $accept\r\nSec-WebSocket-Protocol: chat\r\n\r\n"),
		"no response":             respond(""),
		"refused":                 wsURL(closed),
		"invalid URL":             "ws://host:port/" + query,
		"wrong scheme":            "ftp://host/" + query,
	} {
		t.Run(name, func(t *testing.T) {
			conn, err := New(Config{URL: url}).Open(t.Context())
			if err == nil {
				_ = conn.Close()
				t.Fatal("no error")
			}
			if strings.Contains(err.Error(), "s3cret") {
				t.Fatalf("the error holds the API key: %v", err)
			}
		})
	}
}

// The context bounds the handshake with a silent server, and only the handshake.
func TestContextCoversOnlyTheHandshake(t *testing.T) {
	asked := make(chan struct{})
	silent := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(asked)
		<-r.Context().Done()
	}))
	defer silent.Close()
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-asked
		cancel()
	}()
	if _, err := New(Config{URL: wsURL(silent)}).Open(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}

	proceed := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn := upgrade(t, w, r, nil)
		<-proceed
		_, _ = io.WriteString(conn, "later")
		_ = conn.Close()
	}))
	defer srv.Close()
	ctx, cancel = context.WithCancel(t.Context())
	conn, err := New(Config{URL: wsURL(srv)}).Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	cancel()
	close(proceed)
	if got, err := io.ReadAll(conn); err != nil || string(got) != "later" {
		t.Fatalf("got %q, %v", got, err)
	}
}
