package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"td-alerts/internal/flood"
)

var errCut = errors.New("connection cut by the bench")

const slowRate = 4 << 20 // bytes per second that a slow client reads

// subscriber receives the alerts of one owner and checks their order, which the oracle
// does not. Except for received and what mu guards, its fields belong to run until it
// returns.
type subscriber struct {
	owner, url string
	client     *http.Client
	transport  *http.Transport
	slow       bool
	released   chan struct{} // nil, or it reads nothing until this is closed

	lastID   uint64
	slots    []slot
	slotOf   map[string]map[string]uint32 // rule ID, symbol -> index in slots
	lastN    map[string]*uint64           // by symbol
	fires    []fire
	disorder int
	samples  []string // of disorder

	received atomic.Int64 // len(fires), for other goroutines

	mu      sync.Mutex // guards the rest
	rng     *rand.Rand
	planned int // cuts still to be made, each at the next bytes that arrive
	cuts    int
	resyncs int
	dropped int // connections that the server has closed; an error unless released is set
	opened  int // requests answered or failed
}

type slot struct {
	rule, symbol string
	fireNo       uint64
	lastN        *uint64 // shared by the slots of a symbol
	resyncs      int     // of the subscriber when fireNo arrived
}

// fire has no pointers, so that the garbage collector skips the millions of them.
type fire struct {
	n, fireNo uint64
	recv, at  int64 // when the engine read the tick and when the alert arrived, ns
	slot      uint32
	up        bool
}

func newSubscriber(base, owner string, seed uint64) *subscriber {
	s := &subscriber{
		owner:  owner,
		url:    base + "/alerts/stream?owner=" + owner,
		slotOf: map[string]map[string]uint32{},
		lastN:  map[string]*uint64{},
		rng:    rand.New(rand.NewPCG(seed, 2)),
	}
	s.transport = &http.Transport{
		ReadBufferSize: 256 << 10,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return &conn{Conn: c, subscriber: s}, nil
		},
	}
	s.client = &http.Client{Transport: s}
	return s
}

// RoundTrip implements http.RoundTripper.
func (s *subscriber) RoundTrip(r *http.Request) (*http.Response, error) {
	s.mu.Lock()
	cuts := s.cuts
	s.mu.Unlock()
	resp, err := s.transport.RoundTrip(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.opened++
	if err != nil && s.cuts > cuts {
		err = errCut // the transport reports a header cut in two as malformed
	}
	return resp, err
}

// conn breaks when the subscriber wants it, at a random byte of what it has received.
type conn struct {
	net.Conn
	subscriber *subscriber
	broken     bool // guarded by subscriber.mu
}

func (c *conn) Read(p []byte) (int, error) {
	s := c.subscriber
	if s.released != nil {
		<-s.released
	}
	n, err := c.Conn.Read(p)
	if s.slow {
		time.Sleep(time.Duration(n) * time.Second / slowRate)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.broken {
		return 0, errCut
	}
	if n == 0 || s.planned == 0 {
		return n, err
	}
	c.broken = true
	s.planned--
	s.cuts++
	_ = c.Close()
	return s.rng.IntN(n), errCut
}

// cut makes the connection break soon.
func (s *subscriber) cut(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.planned++
	return nil
}

// release lets a stuck client read.
func (s *subscriber) release(context.Context) error {
	close(s.released)
	return nil
}

// settle rules out further cuts and reports whether the subscriber is connected, and a
// stuck one also has learned of its loss.
func (s *subscriber) settle() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.planned = 0
	if s.released != nil && (s.dropped == 0 || s.resyncs == 0) {
		return false
	}
	return s.opened == s.cuts+s.dropped+s.resyncs+1
}

// run returns when the server ends the stream.
func (s *subscriber) run(ctx context.Context) error {
	last := ""
	for {
		var err error
		last, err = flood.Collect(ctx, s.client, s.url, last, s.receive)
		if err == nil {
			return nil
		}
		if last == "" {
			// Without an id the server would go on after the firings that it had
			// flushed before the cut: rule 24 in docs/semantics.md.
			last = "0"
		}
		if _, ok := errors.AsType[*flood.ResyncError](err); ok {
			s.mu.Lock()
			s.resyncs++
			s.mu.Unlock()
		} else if s.released != nil && (errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET)) {
			s.mu.Lock()
			s.dropped++
			s.mu.Unlock()
		} else if !errors.Is(err, errCut) {
			return fmt.Errorf("stream %s: %w", s.url, err)
		}
	}
}

func (s *subscriber) receive(id uint64, rule, symbol, tickSymbol []byte, fireNo, n uint64, up bool, recv int64) {
	now := time.Now().UnixNano()
	i, ok := s.slotOf[string(rule)][string(symbol)]
	if !ok {
		i = s.addSlot(string(rule), string(symbol))
	}
	slot := &s.slots[i]
	byOther := len(tickSymbol) > 0 // then n says nothing about the ticks of symbol
	// Only a resync may leave a gap, once in each slot.
	gap := fireNo > slot.fireNo+1 && slot.resyncs == s.resyncs
	if id <= s.lastID || fireNo <= slot.fireNo || gap || !byOther && n < *slot.lastN {
		s.disorder++
		if len(s.samples) < 3 {
			s.samples = append(s.samples, fmt.Sprintf("id %d after %d, rule %s on %s: fire_no %d after %d, n %d after %d",
				id, s.lastID, rule, symbol, fireNo, slot.fireNo, n, *slot.lastN))
		}
	}
	s.lastID, slot.fireNo, slot.resyncs = id, fireNo, s.resyncs
	if !byOther {
		*slot.lastN = n
	}
	s.fires = append(s.fires, fire{n: n, fireNo: fireNo, recv: recv, at: now, slot: i, up: up})
	s.received.Store(int64(len(s.fires)))
}

func (s *subscriber) addSlot(rule, symbol string) uint32 {
	if s.slotOf[rule] == nil {
		s.slotOf[rule] = map[string]uint32{}
	}
	if s.lastN[symbol] == nil {
		s.lastN[symbol] = new(uint64)
	}
	i := uint32(len(s.slots))
	s.slotOf[rule][symbol] = i
	s.slots = append(s.slots, slot{rule: rule, symbol: symbol, lastN: s.lastN[symbol]})
	return i
}
