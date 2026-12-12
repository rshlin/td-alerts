package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"td-alerts/internal/ports"
)

const (
	streamBuffer = 256 << 10
	heartbeat    = 15 * time.Second
)

func (a *api) stream(w http.ResponseWriter, r *http.Request) {
	last, hasLast, err := lastEventID(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	owner := r.URL.Query().Get("owner")
	if r.Method != http.MethodHead && !a.admitOwner(owner) {
		rules, err := a.Store.List(r.Context(), owner)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if len(rules) == 0 {
			writeError(w, http.StatusServiceUnavailable, errors.New("too many distinct owners"))
			return
		}
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	if r.Method == http.MethodHead {
		return // the server would discard the frames, and Commit would lose them
	}
	cursor := a.Journal.Open(owner, last, hasLast)
	defer cursor.Close()
	_ = newStream(w, cursor, a.RecordLatency).run(r.Context(), a.Complete)
}

// lastEventID prefers the header: EventSource sends it on a reconnect to a URL
// that still has the old parameter.
func lastEventID(r *http.Request) (id uint64, ok bool, err error) {
	s := r.Header.Get("Last-Event-ID")
	if s == "" {
		s = r.URL.Query().Get("last_event_id")
	}
	if s == "" {
		return 0, false, nil
	}
	if id, err = strconv.ParseUint(s, 10, 64); err != nil {
		return 0, false, fmt.Errorf("last event id: %q is not a sequence number", s)
	}
	return id, true, nil
}

func (a *api) admitOwner(name string) bool {
	if name == "" {
		return true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.owners[name]; ok {
		return true
	}
	if len(a.owners) >= a.MaxOwners {
		return false
	}
	a.owners[name] = struct{}{}
	return true
}

// stream copies one cursor to one connection.
type stream struct {
	w      http.ResponseWriter
	flush  func() error
	cursor ports.Cursor
	record func(recv []int64, now int64)
	buf    []byte
}

func newStream(w http.ResponseWriter, c ports.Cursor, record func([]int64, int64)) *stream {
	return &stream{
		w: w, flush: http.NewResponseController(w).Flush,
		cursor: c, record: record, buf: make([]byte, 0, streamBuffer),
	}
}

// run returns when ctx is done, when a write fails, or at the end of a complete
// journal.
func (s *stream) run(ctx, complete context.Context) error {
	if err := s.flush(); err != nil {
		return err
	}
	for {
		// If complete ends while Next waits, Next may miss an append just before it.
		// So the stream ends only after a round that started later.
		last := complete.Err() != nil
		// One timeout serves all calls of Next until it expires, which keeps it off
		// the firing path. A busy stream can so get a heartbeat in its first pause.
		idle, cancel := context.WithTimeout(ctx, heartbeat)
		unhook := context.AfterFunc(complete, cancel)
		var err error
		// Next ignores ctx while it has data, so a busy stream must check it here.
		for err == nil && ctx.Err() == nil {
			err = s.deliver(idle)
		}
		unhook()
		cancel()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, context.Canceled) {
			if last {
				return nil
			}
			continue
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		if _, err := s.w.Write([]byte(": hb\n\n")); err != nil {
			return err
		}
		if err := s.flush(); err != nil {
			return err
		}
	}
}

// deliver sends what one call of Next returns.
func (s *stream) deliver(ctx context.Context) error {
	frames, recv, _, err := s.cursor.Next(ctx, s.buf)
	if err != nil {
		return err
	}
	if _, err := s.w.Write(frames); err != nil {
		return err
	}
	if err := s.flush(); err != nil {
		return err
	}
	now := time.Now().UnixNano()
	s.cursor.Commit()
	// Insertion firings have recv 0. The slice belongs to the cursor, so they are
	// skipped, not removed.
	for len(recv) > 0 {
		n := slices.Index(recv, 0)
		if n < 0 {
			n = len(recv)
		}
		if n > 0 {
			s.record(recv[:n], now)
		}
		recv = recv[min(n+1, len(recv)):]
	}
	return nil
}
