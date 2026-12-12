package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"td-alerts/internal/adapters/framing"
	"td-alerts/internal/adapters/transport/ws"
	"td-alerts/internal/flood"
)

const (
	chunk = 512 << 10 // bytes of generated messages per write, unless a rate is set

	normalClosure = 1000 // RFC 6455, section 7.4.1
	// closeTimeout is how long a client may take to read what the sockets still hold.
	closeTimeout = time.Minute
)

// params determine the flood: flood.New(p.Config).Replay() repeats its ticks.
type params struct {
	flood.Config
	Connections int // each symbol is sent on one of them
}

type result struct {
	params
	Lost    int // connections that broke before their last message
	Seconds float64
}

// server starts a run when one is requested and enough connections wait for it.
type server struct {
	params params
	report func(result) // called after each run

	mu        sync.Mutex
	requested int         // runs
	waiting   []chan part // connections, the oldest first
}

func newServer(p params, runs int, report func(result)) *server {
	return &server{params: p, requested: runs, report: report}
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ws", s.serveWS)
	mux.HandleFunc("GET /stream", func(w http.ResponseWriter, r *http.Request) {
		s.serveHTTP(w, r, "application/x-ndjson", func(_, lines []byte) []byte { return lines })
	})
	mux.HandleFunc("GET /sse", func(w http.ResponseWriter, r *http.Request) {
		s.serveHTTP(w, r, "text/event-stream", appendEvents)
	})
	mux.HandleFunc("GET /params", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(s.params)
	})
	mux.HandleFunc("POST /run", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.requested++
		s.startLocked()
		w.WriteHeader(http.StatusAccepted)
	})
	return mux
}

// run is shared by its connections.
type run struct {
	start time.Time
	mu    sync.Mutex
	left  int
	lost  int
}

// part is what one connection sends in a run.
type part struct {
	run   *run
	index int
}

// join waits for the start of a run, or returns ok == false once gone is closed.
func (s *server) join(gone <-chan struct{}) (p part, ok bool) {
	started := make(chan part, 1)
	s.mu.Lock()
	s.waiting = append(s.waiting, started)
	s.startLocked()
	s.mu.Unlock()
	select {
	case p = <-started:
		return p, true
	case <-gone:
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.Index(s.waiting, started); i >= 0 {
		s.waiting = slices.Delete(s.waiting, i, i+1)
		return part{}, false
	}
	return <-started, true // it left too late: the run counts it as lost
}

func (s *server) startLocked() {
	n := s.params.Connections
	for s.requested > 0 && len(s.waiting) >= n {
		s.requested--
		r := &run{start: time.Now(), left: n}
		for i, started := range s.waiting[:n] {
			started <- part{r, i}
		}
		s.waiting = slices.Delete(s.waiting, 0, n)
	}
}

func (s *server) finish(r *run, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		slog.Warn("connection lost", "err", err)
		r.lost++
	}
	if r.left--; r.left == 0 {
		s.report(result{params: s.params, Lost: r.lost, Seconds: time.Since(r.start).Seconds()})
	}
}

// encode appends the messages in lines to dst in the format of a connection, or returns
// lines itself.
type encode func(dst, lines []byte) []byte

func (s *server) send(p part, write func([]byte) error, format encode) error {
	g := flood.NewPart(s.params.Config, p.index, s.params.Connections)
	lines := make([]byte, chunk)
	var out []byte
	for {
		n, done := g.Fill(lines)
		if n > 0 {
			out = format(out[:0], lines[:n])
			if err := write(out); err != nil {
				return err
			}
		}
		if done {
			return nil
		}
	}
}

func (s *server) serveHTTP(w http.ResponseWriter, r *http.Request, contentType string, format encode) {
	w.Header().Set("Content-Type", contentType)
	flush := http.NewResponseController(w).Flush
	if flush() != nil { // the client needs the response head before the run starts
		return
	}
	p, ok := s.join(r.Context().Done())
	if !ok {
		return
	}
	s.finish(p.run, s.send(p, func(b []byte) error {
		if _, err := w.Write(b); err != nil {
			return err
		}
		return flush()
	}, format))
}

func (s *server) serveWS(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("Sec-WebSocket-Key")
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") || key == "" {
		http.Error(w, "this is a websocket endpoint", http.StatusBadRequest)
		return
	}
	conn, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
		"Sec-WebSocket-Accept: "+ws.AcceptKey(key)+"\r\n\r\n"); err != nil {
		return
	}

	// Frames of the client have no meaning here, but closing a socket with unread bytes
	// would destroy what the client has not read yet.
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		_, _ = io.Copy(io.Discard, buffered)
	}()
	p, ok := s.join(gone)
	if !ok {
		return
	}
	write := func(b []byte) error {
		_, err := conn.Write(b)
		return err
	}
	err = s.send(p, write, appendFrames)
	if err == nil {
		err = write(framing.AppendFrame(nil, framing.OpClose, binary.BigEndian.AppendUint16(nil, normalClosure), false))
		_ = conn.SetReadDeadline(time.Now().Add(closeTimeout))
		<-gone
	}
	s.finish(p.run, err)
}

func appendFrames(dst, lines []byte) []byte {
	for len(lines) > 0 {
		end := bytes.IndexByte(lines, '\n')
		dst = framing.AppendFrame(dst, framing.OpText, lines[:end], false)
		lines = lines[end+1:]
	}
	return dst
}

func appendEvents(dst, lines []byte) []byte {
	for len(lines) > 0 {
		end := bytes.IndexByte(lines, '\n') + 1
		dst = append(dst, "data: "...)
		dst = append(dst, lines[:end]...)
		dst = append(dst, '\n')
		lines = lines[end:]
	}
	return dst
}
