// Package httpstream reads a feed from the endless body of an HTTP response.
package httpstream

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"

	"td-alerts/internal/adapters/transport"
	"td-alerts/internal/ports"
)

// Config describes the feed. Its URL may carry an API key in the query, so errors never
// include the URL.
type Config struct {
	URL    string
	Header http.Header
}

type client struct {
	cfg Config
}

// New returns a transport for http:// and https:// URLs. The context of Open bounds only
// the opening; Close ends the stream. Redirects are not followed: they would send an API
// key to another address.
func New(cfg Config) ports.Transport { return &client{cfg: cfg} }

func (c *client) Open(ctx context.Context) (io.ReadWriteCloser, error) {
	// The request context also ends the body, so it must outlive ctx.
	streamCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	req, err := http.NewRequestWithContext(streamCtx, http.MethodGet, c.cfg.URL, http.NoBody)
	if err != nil {
		cancel()
		return nil, errors.New("http stream: invalid URL")
	}
	if scheme := req.URL.Scheme; scheme != "http" && scheme != "https" {
		cancel()
		return nil, fmt.Errorf("http stream: unsupported URL scheme %q", scheme)
	}
	if c.cfg.Header != nil {
		req.Header = c.cfg.Header.Clone()
	}

	s := &stream{cancel: cancel}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			conn, size, err := transport.Dial(ctx, addr)
			s.readBuffer = size
			return conn, err
		},
		DisableCompression: true,
		DisableKeepAlives:  true,
		ReadBufferSize:     256 << 10,
	}

	openCtx, opened := context.WithTimeout(ctx, transport.OpenTimeout)
	defer opened()
	stop := context.AfterFunc(openCtx, cancel)
	resp, err := tr.RoundTrip(req)
	if !stop() {
		if err == nil {
			_ = resp.Body.Close()
		}
		err = openCtx.Err()
	} else if err != nil {
		err = transport.RequestError(err)
	}
	if err != nil {
		cancel()
		// Cancelling the request does not stop its dial or TLS handshake; this does.
		tr.CloseIdleConnections()
		return nil, fmt.Errorf("http stream: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		cancel()
		_ = resp.Body.Close()
		return nil, fmt.Errorf("http stream: unexpected status %d", resp.StatusCode)
	}
	s.ReadCloser = resp.Body
	return s, nil
}

type stream struct {
	io.ReadCloser
	cancel     context.CancelFunc
	readBuffer int
}

// Read hides errors that may quote the server, for example a malformed trailer.
func (s *stream) Read(p []byte) (int, error) {
	n, err := s.ReadCloser.Read(p)
	if err != nil {
		err = transport.RequestError(err)
	}
	return n, err
}

// Write always fails: the request has no body to write to.
func (s *stream) Write([]byte) (int, error) { return 0, errors.ErrUnsupported }

func (s *stream) Close() error {
	s.cancel()
	return s.ReadCloser.Close()
}

// ReadBufferSize is the kernel's receive buffer in bytes, 0 if unknown.
func (s *stream) ReadBufferSize() int { return s.readBuffer }
