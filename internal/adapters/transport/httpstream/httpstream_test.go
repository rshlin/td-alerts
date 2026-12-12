package httpstream

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

const query = "/feed?apiKey=s3cret"

func TestStreamOutlivesTheOpenContextUntilClose(t *testing.T) {
	proceed := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept-Encoding") != "" || r.Header.Get("Authorization") != "token" || r.URL.RequestURI() != query {
			t.Errorf("request %s %v", r.URL, r.Header)
		}
		_, _ = io.WriteString(w, "first\n")
		_ = http.NewResponseController(w).Flush()
		<-proceed
		_, _ = io.WriteString(w, "second\n")
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(t.Context())
	conn, err := New(Config{URL: srv.URL + query, Header: http.Header{"Authorization": {"token"}}}).Open(ctx)
	cancel()
	close(proceed)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len("first\nsecond\n"))
	if _, err := io.ReadFull(conn, got); err != nil || string(got) != "first\nsecond\n" {
		t.Fatalf("got %q, %v", got, err)
	}
	if size := conn.(interface{ ReadBufferSize() int }).ReadBufferSize(); size <= 0 {
		t.Fatalf("read buffer size %d", size)
	}

	blocked := make(chan error, 1)
	go func() {
		_, err := conn.Read(got)
		blocked <- err
	}()
	time.Sleep(50 * time.Millisecond) // until Read blocks
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-blocked; err == nil {
		t.Fatal("a read during Close returned no error")
	}
}

func TestOpenFailsWithoutLeakingTheQuery(t *testing.T) {
	respond := func(head string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_, _ = io.WriteString(conn, head)
			_ = conn.Close()
		}))
		t.Cleanup(srv.Close)
		return srv.URL + query
	}
	closed := httptest.NewServer(nil)
	closed.Close()

	for name, url := range map[string]string{
		"echo in the status":   respond("HTTP/1.1 401 " + query + "\r\n\r\n"),
		"echo in a bad header": respond("HTTP/1.1 200 OK\r\n" + query + "\r\n\r\n"),
		"redirect":             respond("HTTP/1.1 302 Found\r\nLocation: " + query + "\r\n\r\n"),
		"malformed redirect":   respond("HTTP/1.1 302 Found\r\nLocation: https://host:port" + query + "\r\n\r\n"),
		"refused":              closed.URL + query,
		"invalid URL":          "http://host:port" + query,
		"wrong scheme":         "ftp://host" + query,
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

func TestReadErrorDoesNotLeakTheQuery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n"+r.URL.RequestURI()+"\r\n\r\n")
		_ = conn.Close()
	}))
	defer srv.Close()
	conn, err := New(Config{URL: srv.URL + query}).Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.ReadAll(conn); err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("got %v, want an error without the API key", err)
	}
}

func TestContextCancelsOpen(t *testing.T) {
	asked := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(asked)
		<-r.Context().Done()
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-asked
		cancel()
	}()
	if _, err := New(Config{URL: srv.URL + query}).Open(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
}

// net/http goes on with a TLS handshake after its request was cancelled.
func TestCancelledOpenClosesAStalledTLSHandshake(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	socketClosed := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			socketClosed <- err
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = conn.Read(make([]byte, 1))
		cancel()
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, err = io.Copy(io.Discard, conn)
		socketClosed <- err
	}()

	if _, err := New(Config{URL: "https://" + listener.Addr().String() + query}).Open(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v, want context.Canceled", err)
	}
	if err := <-socketClosed; errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal("the socket is still open 5 s after Open returned")
	}
}
