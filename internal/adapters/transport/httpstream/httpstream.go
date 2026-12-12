// Package httpstream reads a feed from the endless body of an HTTP response.
package httpstream

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"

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
// the opening; Close ends the stream.
func New(cfg Config) ports.Transport { return &client{cfg: cfg} }

func (c *client) Open(ctx context.Context) (io.ReadWriteCloser, error) {
	// The request context also ends the body, so it must outlive ctx.
	streamCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	req, err := http.NewRequestWithContext(streamCtx, http.MethodGet, c.cfg.URL, http.NoBody)
	if err != nil {
		cancel()
		return nil, errors.New("http stream: invalid URL")
	}
	if c.cfg.Header != nil {
		req.Header = c.cfg.Header.Clone()
	}

	s := &stream{cancel: cancel}
	hc := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
				conn, size, err := transport.Dial(ctx, addr)
				s.readBuffer = size
				return conn, err
			},
			DisableCompression: true,
			DisableKeepAlives:  true,
			ReadBufferSize:     256 << 10,
		},
		// A redirect would send the API key to another address.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	openCtx, opened := context.WithTimeout(ctx, transport.OpenTimeout)
	defer opened()
	stop := context.AfterFunc(openCtx, cancel)
	resp, err := hc.Do(req)
	if !stop() {
		if err == nil {
			_ = resp.Body.Close()
		}
		err = openCtx.Err()
	}
	if err != nil {
		cancel()
		if withURL, ok := errors.AsType[*url.Error](err); ok {
			err = withURL.Err
		}
		return nil, fmt.Errorf("http stream: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		cancel()
		_ = resp.Body.Close()
		return nil, fmt.Errorf("http stream: unexpected status %s", resp.Status)
	}
	s.ReadCloser = resp.Body
	return s, nil
}

type stream struct {
	io.ReadCloser
	cancel     context.CancelFunc
	readBuffer int
}

// Write always fails: the request has no body to write to.
func (s *stream) Write([]byte) (int, error) { return 0, errors.ErrUnsupported }

func (s *stream) Close() error {
	s.cancel()
	return s.ReadCloser.Close()
}

// ReadBufferSize is the kernel's receive buffer in bytes, 0 if unknown.
func (s *stream) ReadBufferSize() int { return s.readBuffer }
