package tdload

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"td-alerts/internal/tdstub"
)

// dailyAlias matches the synthetic daily symbols (DailySymbol); the stub serves them as AAPL.
var dailyAlias = regexp.MustCompile(`^D\d+$`)

// intradayRecorded are the symbols with recorded 1min, 5min and 1h series. A live symbol without one
// is served as BTC/USD when the engine asks REST for it (warm-up).
var intradayRecorded = map[string]bool{"BTC/USD": true, "EUR/USD": true}

// Stub is the Twelve Data stub of the load test: the REST half behind a proxy that multiplies the
// recorded symbols and counts the calls per wall-clock minute, and the WebSocket half as is.
type Stub struct {
	URL   string // http://host:port
	WSURL string
	ws    *tdstub.WSServer
	hs    *http.Server
	live  map[string]bool
	Live  []string // the live symbols, from the stub's WebSocket catalogue

	mu        sync.Mutex
	calls     map[time.Time]int // per minute
	r429      map[time.Time]int
	endpoints map[string]int
}

// StartStub loads the samples and serves the stub on addr until Close. live is how many catalogue
// symbols the scenario streams (at most the catalogue's size).
func StartStub(samplesDir, addr string, creditLimit, live int) (*Stub, error) {
	sm, err := tdstub.LoadSamples(samplesDir)
	if err != nil {
		return nil, err
	}
	shift := tdstub.ComputeShift(time.Now(), sm.RecordingEnd())
	discard := slog.New(slog.DiscardHandler)
	rest, err := tdstub.New(tdstub.Config{Samples: sm, Shift: shift, CreditLimit: creditLimit, Logger: discard})
	if err != nil {
		return nil, err
	}
	src, err := tdstub.LoadWSSource(samplesDir)
	if err != nil {
		return nil, err
	}
	ws, err := tdstub.NewWSServer(tdstub.WSConfig{Source: src, Shift: shift})
	if err != nil {
		return nil, err
	}
	s := &Stub{ws: ws, live: map[string]bool{}, calls: map[time.Time]int{}, r429: map[time.Time]int{}, endpoints: map[string]int{}}
	s.Live = pickLive(src, live)
	for _, sym := range s.Live {
		s.live[sym] = true
	}

	mux := http.NewServeMux()
	// The WebSocket needs the raw ResponseWriter (hijack), so it bypasses the counting proxy.
	mux.Handle(tdstub.WSPath, ws.Handler())
	mux.Handle(tdstub.WSFaultPath, ws.Handler())
	mux.Handle("/", s.proxy(rest.Handler()))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	s.URL = "http://" + ln.Addr().String()
	s.WSURL = "ws://" + ln.Addr().String() + tdstub.WSPath
	s.hs = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := s.hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("stub stopped", "err", err)
		}
	}()
	return s, nil
}

// pickLive takes the first n catalogue symbols in a stable order, the recorded ones first.
func pickLive(src *tdstub.WSSource, n int) []string {
	var recorded, rest []string
	for _, in := range src.Instruments {
		if _, ok := src.Series[in.Symbol]; ok {
			recorded = append(recorded, in.Symbol)
		} else {
			rest = append(rest, in.Symbol)
		}
	}
	sort.Strings(recorded)
	sort.Strings(rest)
	all := append(recorded, rest...)
	return all[:min(n, len(all))]
}

// DropAll cuts every WebSocket connection; it returns how many were cut.
func (s *Stub) DropAll() int { return s.ws.DropAll() }

// Close stops the stub.
func (s *Stub) Close(ctx context.Context) error { return s.hs.Shutdown(ctx) }

// Minute is the API traffic of one wall-clock minute.
type Minute struct {
	Start time.Time `json:"start"`
	Calls int       `json:"calls"`
	R429  int       `json:"r429"`
}

// Minutes returns the calls per minute, oldest first, and the calls per endpoint.
func (s *Stub) Minutes() ([]Minute, map[string]int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Minute, 0, len(s.calls))
	for m, n := range s.calls {
		out = append(out, Minute{Start: m, Calls: n, R429: s.r429[m]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
	eps := make(map[string]int, len(s.endpoints))
	for k, v := range s.endpoints {
		eps[k] = v
	}
	return out, eps
}

func (s *Stub) proxy(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/_stub/") {
			next.ServeHTTP(w, r)
			return
		}
		q := r.URL.Query()
		sym := q.Get("symbol")
		switch {
		case dailyAlias.MatchString(sym):
			q.Set("symbol", "AAPL")
		case s.live[sym] && !intradayRecorded[sym]:
			q.Set("symbol", "BTC/USD")
		}
		r.URL.RawQuery = q.Encode()
		minute := time.Now().Truncate(time.Minute)
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		s.mu.Lock()
		s.calls[minute]++
		s.endpoints[strings.Trim(r.URL.Path, "/")]++
		if rec.status == http.StatusTooManyRequests {
			s.r429[minute]++
		}
		s.mu.Unlock()
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}
