// Package tdstub is a local stand-in for the Twelve Data API. The REST half (this file, fault.go,
// series.go, news.go) replays responses recorded from the real API; shift.go holds the time logic
// shared with the WebSocket half. The package never imports app/.
//
// WS ticks reproduce each 1min bar's close and stay within its high/low; they do not reproduce high/low.
package tdstub

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultCreditLimit is the credit budget of one minute window on the recorded plan.
const DefaultCreditLimit = 610

// Config configures a Server. Samples is required; the rest has defaults.
type Config struct {
	Samples     *Samples
	Shift       time.Duration    // whole hours between the wall clock and the recording
	Now         func() time.Time // wall clock, default time.Now
	Logger      *slog.Logger     // default slog.Default()
	CreditLimit int              // credits per minute window, default DefaultCreditLimit
}

// Server is the REST half of the stub.
type Server struct {
	sm     *Samples
	shift  time.Duration
	now    func() time.Time
	log    *slog.Logger
	limit  int
	mux    *http.ServeMux
	mu     sync.Mutex
	faults faultState
	credit creditWindow
	noTZ   int // series and indicator requests without timezone=UTC
}

type creditWindow struct {
	start    time.Time
	used     int
	attempts int
}

// New builds a Server. The shift must be a whole number of hours.
func New(cfg Config) (*Server, error) {
	if cfg.Samples == nil {
		return nil, fmt.Errorf("tdstub: samples are required")
	}
	if cfg.Shift%time.Hour != 0 {
		return nil, fmt.Errorf("tdstub: shift %s is not a whole number of hours", cfg.Shift)
	}
	s := &Server{sm: cfg.Samples, shift: cfg.Shift, now: cfg.Now, log: cfg.Logger, limit: cfg.CreditLimit}
	if s.now == nil {
		s.now = time.Now
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	if s.limit <= 0 {
		s.limit = DefaultCreditLimit
	}
	s.faults = newFaultState()
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("POST /_stub/fault", s.handleFault)
	s.mux.HandleFunc("GET /_stub/stats", s.handleStats)
	s.mux.HandleFunc("/", s.handleAPI)
	return s, nil
}

// Handler is the whole REST surface, including /_stub/fault.
func (s *Server) Handler() http.Handler { return s.mux }

// Shift is the fixed shift between the wall clock and the recording.
func (s *Server) Shift() time.Duration { return s.shift }

func (s *Server) handleAPI(w http.ResponseWriter, r *http.Request) {
	endpoint := strings.Trim(r.URL.Path, "/")
	if !validAuth(r.Header.Get("Authorization")) {
		s.writeBody(w, http.StatusUnauthorized, "application/json; charset=utf-8", s.sm.errs.badKey)
		return
	}
	if status, ok := s.takeServerFault(); ok {
		s.apiError(w, status, "Service temporarily unavailable (injected by the stub)")
		return
	}
	if !s.knownEndpoint(endpoint) {
		d := s.sm.errs.unknownEndpoint
		s.writeBody(w, http.StatusNotFound, d.contentType, d.body)
		return
	}
	used, left, ok := s.charge()
	w.Header().Set("api-credits-used", strconv.Itoa(used))
	w.Header().Set("api-credits-left", strconv.Itoa(left))
	if !ok {
		s.apiError(w, http.StatusTooManyRequests, fmt.Sprintf(
			"You have run out of API credits for the current minute. %d API credits were used, with the current limit being %d. "+
				"Wait for the next minute or consider switching to a higher tier plan at https://twelvedata.com/pricing",
			s.attempts(), s.limit))
		return
	}
	if code, msg, ok := s.takeBodyError(); ok {
		s.apiErrorCode(w, http.StatusOK, code, msg)
		return
	}
	q := r.URL.Query()
	switch {
	case endpoint == "press_releases":
		s.pressReleases(w, q)
	case endpoint == "technical_indicators" || !s.isSeries(endpoint):
		s.rawEndpoint(w, endpoint, q)
	default:
		s.seriesEndpoint(w, endpoint, q)
	}
}

// validAuth accepts "apikey X" with any non-empty X.
func validAuth(h string) bool {
	key, ok := strings.CutPrefix(h, "apikey ")
	return ok && strings.TrimSpace(key) != ""
}

func (s *Server) knownEndpoint(endpoint string) bool {
	if endpoint == "press_releases" || s.isSeries(endpoint) {
		return true
	}
	for k := range s.sm.raw {
		if k.endpoint == endpoint {
			return true
		}
	}
	return false
}

func (s *Server) isSeries(endpoint string) bool {
	if endpoint == "time_series" {
		return true
	}
	for k := range s.sm.series {
		if k.endpoint == endpoint {
			return true
		}
	}
	return false
}

// charge takes one credit from the current minute window. It reports the headers' values and whether
// the call fits into the window.
func (s *Server) charge() (used, left int, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	start := s.now().Truncate(time.Minute)
	if !start.Equal(s.credit.start) {
		s.credit = creditWindow{start: start}
	}
	s.credit.attempts++
	if s.credit.used >= s.limit {
		return s.credit.used, 0, false
	}
	s.credit.used++
	return s.credit.used, s.limit - s.credit.used, true
}

func (s *Server) attempts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.credit.attempts
}

type errorBody struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Status  string `json:"status"`
}

// apiError writes the API's error shape; the "code" in the body equals the HTTP status.
func (s *Server) apiError(w http.ResponseWriter, status int, msg string) {
	s.apiErrorCode(w, status, status, msg)
}

// apiErrorCode writes the API's error shape with a "code" that may differ from the HTTP status (the
// API can answer HTTP 200 with an error body).
func (s *Server) apiErrorCode(w http.ResponseWriter, status, code int, msg string) {
	b, _ := json.Marshal(errorBody{Code: code, Message: msg, Status: "error"})
	s.writeBody(w, status, "application/json; charset=utf-8", b)
}

func (s *Server) writeBody(w http.ResponseWriter, status int, contentType string, body []byte) {
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// recordedErr writes a recorded error body, with the HTTP status taken from its "code".
func (s *Server) recordedErr(w http.ResponseWriter, body []byte) {
	var e errorBody
	_ = json.Unmarshal(body, &e)
	s.writeBody(w, e.Code, "application/json; charset=utf-8", body)
}

// customised writes a recorded error body with its meta symbol and interval replaced by the request's.
func (s *Server) customised(w http.ResponseWriter, body []byte, symbol, interval, oldInterval string) {
	type meta struct {
		Symbol   string `json:"symbol"`
		Interval string `json:"interval"`
		Exchange string `json:"exchange"`
	}
	var e struct {
		errorBody
		Meta meta `json:"meta"`
	}
	_ = json.Unmarshal(body, &e)
	if oldInterval != "" {
		e.Message = strings.Replace(e.Message, "provided: "+oldInterval+".", "provided: "+interval+".", 1)
	}
	e.Meta = meta{Symbol: symbol, Interval: interval}
	out, _ := json.Marshal(e)
	s.writeBody(w, e.Code, "application/json; charset=utf-8", out)
}

func (s *Server) unknownSymbol(w http.ResponseWriter, endpoint string) {
	if s.isSeries(endpoint) {
		s.recordedErr(w, s.sm.errs.unknownSymbol)
		return
	}
	s.recordedErr(w, s.sm.errs.unknownSymbolOther)
}

var supportedIntervals = []string{"1min", "5min", "15min", "30min", "45min", "1h", "2h", "4h", "8h", "1day", "1week", "1month"}

var periodParams = []string{"time_period", "fast_period", "slow_period", "signal_period"}

// rawEndpoint serves a recorded body as is: fundamentals and the indicator catalog.
func (s *Server) rawEndpoint(w http.ResponseWriter, endpoint string, q url.Values) {
	get := q.Get
	symbol := SymbolKey(get("symbol"))
	if endpoint != "technical_indicators" {
		if symbol == "" || !s.sm.symbols[symbol] {
			s.unknownSymbol(w, endpoint)
			return
		}
	} else {
		symbol = ""
	}
	d, ok := s.sm.raw[rawKey{endpoint, symbol}]
	if !ok {
		s.apiError(w, http.StatusNotFound, fmt.Sprintf("tdstub: no recording of %s for %s", endpoint, symbol))
		return
	}
	s.writeBody(w, http.StatusOK, d.contentType, d.body)
}

func (s *Server) seriesEndpoint(w http.ResponseWriter, endpoint string, q url.Values) {
	get := q.Get
	symbolRaw := get("symbol")
	symbol := SymbolKey(symbolRaw)
	if symbol == "" || !s.sm.symbols[symbol] {
		s.unknownSymbol(w, endpoint)
		return
	}
	s.countSeriesRequest(get("timezone"))
	interval := get("interval")
	if interval == "" {
		s.apiError(w, http.StatusBadRequest, "**interval** parameter is missing")
		return
	}
	if !slices.Contains(supportedIntervals, interval) {
		s.customised(w, s.sm.errs.badInterval, symbolRaw, interval, "13min")
		return
	}
	for _, p := range periodParams {
		if v := get(p); v != "" {
			if n, err := strconv.Atoi(v); err != nil || n < 1 {
				s.customised(w, s.sm.errs.badParameter, symbolRaw, interval, "")
				return
			}
		}
	}
	ma := strings.ToUpper(get("ma_type"))
	if ma == "SMA" {
		ma = ""
	}
	se := s.sm.series[seriesKey{endpoint, symbol, interval, ma}]
	if se == nil {
		s.apiError(w, http.StatusNotFound, fmt.Sprintf("tdstub: no recording of %s for %s at %s", endpoint, symbolRaw, interval))
		return
	}
	for k, have := range se.params {
		if want := get(k); want != "" && !strings.EqualFold(want, have) && !sameNumber(want, have) {
			s.apiError(w, http.StatusNotFound, fmt.Sprintf("tdstub: no recording of %s for %s at %s with %s=%s (recorded: %s)",
				endpoint, symbolRaw, interval, k, want, have))
			return
		}
	}
	opts, bad := parseWindow(get)
	if bad != "" {
		s.apiError(w, http.StatusBadRequest, bad)
		return
	}

	rec := RecordedTime(s.now(), s.shift)
	if n := s.holdBars(symbol); n > 0 {
		rec = s.sm.withholdNewest(symbol, rec, n)
	}
	var offset time.Duration
	if se.intraday {
		offset = s.shift
		if se.forex && !strings.EqualFold(get("timezone"), "UTC") {
			offset += ForexOffset
		}
	}
	rows := selectRows(s.sm.visibleRows(se, rec), offset, opts)

	var b strings.Builder
	b.WriteString(`{"meta":`)
	b.Write(se.meta)
	b.WriteString(`,"values":[`)
	for i, r := range rows {
		if i > 0 {
			b.WriteByte(',')
		}
		if offset == 0 {
			b.WriteString(r.Raw)
		} else {
			b.WriteString(r.withDatetime(r.T.Add(offset).Format(dateTimeLayout)))
		}
	}
	b.WriteString(`],"status":"ok"}`)
	s.writeBody(w, http.StatusOK, "application/json; charset=utf-8", []byte(b.String()))
}

func sameNumber(a, b string) bool {
	x, errA := strconv.ParseFloat(a, 64)
	y, errB := strconv.ParseFloat(b, 64)
	return errA == nil && errB == nil && x == y
}

type window struct {
	size       int
	hasDates   bool
	start, end *time.Time
	asc        bool
}

// parseWindow reads outputsize, start_date, end_date and order; a non-empty string is the API's complaint.
func parseWindow(get func(string) string) (window, string) {
	var w window
	w.size = 30
	if v := get("outputsize"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return w, "Invalid **outputsize** provided: " + v + ". Use a number from 1 to 5000."
		}
		w.size = min(n, 5000)
	}
	for _, p := range []struct {
		name string
		dst  **time.Time
	}{{"start_date", &w.start}, {"end_date", &w.end}} {
		if v := get(p.name); v != "" {
			t, err := parseTime(v)
			if err != nil {
				return w, "Invalid **" + p.name + "** provided: " + v + "."
			}
			*p.dst = &t
		}
	}
	if w.start != nil || w.end != nil {
		w.hasDates = true
		if get("outputsize") == "" {
			w.size = 5000
		}
	}
	switch strings.ToUpper(get("order")) {
	case "", "DESC":
	case "ASC":
		w.asc = true
	default:
		return w, "Invalid **order** provided: " + get("order") + ". Use ASC or DESC."
	}
	return w, ""
}

// selectRows applies start_date, end_date (compared on the output axis), outputsize and order to rows
// that arrive newest first.
func selectRows(rows []Row, offset time.Duration, w window) []Row {
	out := make([]Row, 0, min(len(rows), w.size))
	for _, r := range rows {
		t := r.T.Add(offset)
		if w.end != nil && t.After(*w.end) {
			continue
		}
		if w.start != nil && t.Before(*w.start) {
			break
		}
		if len(out) == w.size {
			break
		}
		out = append(out, r)
	}
	if w.asc {
		slices.Reverse(out)
	}
	return out
}

func (s *Server) countSeriesRequest(timezone string) {
	if strings.EqualFold(timezone, "UTC") {
		return
	}
	s.mu.Lock()
	s.noTZ++
	s.mu.Unlock()
}

// handleStats answers GET /_stub/stats, so engine tests can assert that every series and indicator
// request carried timezone=UTC (the count must stay 0).
func (s *Server) handleStats(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	n := s.noTZ
	s.mu.Unlock()
	s.writeBody(w, http.StatusOK, "application/json; charset=utf-8", []byte(`{"series_requests_without_utc_timezone":`+strconv.Itoa(n)+`}`))
}
