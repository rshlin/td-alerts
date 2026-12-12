package httpstream

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-blocked; err == nil {
		t.Fatal("a read during Close returned no error")
	}
}

func TestOpenFailsWithoutLeakingTheQuery(t *testing.T) {
	respond := func(status int) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", r.URL.String())
			w.WriteHeader(status)
		}))
		t.Cleanup(srv.Close)
		return srv.URL + query
	}
	closed := httptest.NewServer(nil)
	closed.Close()

	for name, url := range map[string]string{
		"unauthorized": respond(http.StatusUnauthorized),
		"redirect":     respond(http.StatusFound),
		"refused":      closed.URL + query,
		"invalid URL":  "http://host:port" + query,
		"wrong scheme": "ftp://host" + query,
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
