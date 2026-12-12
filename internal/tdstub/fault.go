package tdstub

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

// faultState is what POST /_stub/fault has armed.
type faultState struct {
	failNext   int
	failStatus int
	errNext    int
	errCode    int
	errMsg     string
	hold       map[string]int // symbol key -> number of newest minutes withheld
	injected   map[string][]PressRelease
	seq        int
}

func newFaultState() faultState {
	return faultState{hold: map[string]int{}, injected: map[string][]PressRelease{}}
}

// faultRequest is the body of POST /_stub/fault. Every field is optional; several can be combined.
//
//	fail_next        next N API requests answer HTTP fail_status (default 503) without costing a credit
//	error_body_next  next N API requests answer HTTP 200 with {"status":"error"} (code error_code, default 500)
//	hold             withhold the newest N published minutes of one symbol ("bar not yet published"), 0 clears
//	press_release    inject a press release for a symbol, newest first, datetime default now (UTC)
//	reset            clear every armed fault, the credit window and the stats counter
type faultRequest struct {
	FailNext      int    `json:"fail_next"`
	FailStatus    int    `json:"fail_status"`
	ErrorBodyNext int    `json:"error_body_next"`
	ErrorCode     int    `json:"error_code"`
	ErrorMessage  string `json:"error_message"`
	Hold          *struct {
		Symbol string `json:"symbol"`
		Bars   int    `json:"bars"`
	} `json:"hold"`
	PressRelease *struct {
		Symbol   string `json:"symbol"`
		Title    string `json:"title"`
		Datetime string `json:"datetime"`
	} `json:"press_release"`
	Reset bool `json:"reset"`
}

func (s *Server) handleFault(w http.ResponseWriter, r *http.Request) {
	var req faultRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		s.apiError(w, http.StatusBadRequest, "invalid fault request: "+err.Error())
		return
	}
	if msg := s.arm(req); msg != "" {
		s.apiError(w, http.StatusBadRequest, msg)
		return
	}
	s.writeBody(w, http.StatusOK, "application/json; charset=utf-8", []byte(`{"status":"ok"}`))
}

func (s *Server) arm(req faultRequest) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := &s.faults
	if req.Reset {
		*f = newFaultState()
		s.credit = creditWindow{}
		s.noTZ = 0
	}
	if req.FailNext > 0 {
		f.failNext = req.FailNext
		f.failStatus = http.StatusServiceUnavailable
		if req.FailStatus != 0 {
			if req.FailStatus < 500 || req.FailStatus > 599 {
				return "fail_status must be a 5xx status"
			}
			f.failStatus = req.FailStatus
		}
	}
	if req.ErrorBodyNext > 0 {
		f.errNext = req.ErrorBodyNext
		f.errCode = http.StatusInternalServerError
		if req.ErrorCode != 0 {
			f.errCode = req.ErrorCode
		}
		f.errMsg = req.ErrorMessage
		if f.errMsg == "" {
			f.errMsg = "Internal error (injected by the stub). Please try again later."
		}
	}
	if h := req.Hold; h != nil {
		key := SymbolKey(h.Symbol)
		if !s.sm.symbols[key] || h.Bars < 0 {
			return "hold needs a known symbol and bars >= 0"
		}
		if h.Bars == 0 {
			delete(f.hold, key)
		} else {
			f.hold[key] = h.Bars
		}
	}
	if p := req.PressRelease; p != nil {
		key := SymbolKey(p.Symbol)
		if !s.sm.symbols[key] || strings.TrimSpace(p.Title) == "" {
			return "press_release needs a known symbol and a title"
		}
		t := s.now().UTC().Truncate(time.Second)
		if p.Datetime != "" {
			var err error
			if t, err = parseTime(p.Datetime); err != nil {
				return "press_release datetime: " + err.Error()
			}
		}
		f.seq++
		id := t.Format("20060102") + "ST" + itoa(f.seq)
		raw, _ := json.Marshal(map[string]any{
			"id": id, "datetime": t.Format("2006-01-02T15:04:05Z"), "title": p.Title,
			"body": "", "style": "", "language": []string{"en-US"}, "source": "tdstub", "subjects": []string{},
		})
		f.injected[key] = append(f.injected[key], PressRelease{ID: id, T: t, Raw: string(raw)})
	}
	return ""
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func (s *Server) takeServerFault() (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.faults.failNext <= 0 {
		return 0, false
	}
	s.faults.failNext--
	return s.faults.failStatus, true
}

func (s *Server) takeBodyError() (int, string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.faults.errNext <= 0 {
		return 0, "", false
	}
	s.faults.errNext--
	return s.faults.errCode, s.faults.errMsg, true
}

func (s *Server) holdBars(symbol string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.faults.hold[symbol]
}

// pressPool is the recorded and injected press releases of a symbol, newest first.
func (s *Server) pressPool(symbol string) []PressRelease {
	s.mu.Lock()
	defer s.mu.Unlock()
	pool := append([]PressRelease(nil), s.faults.injected[symbol]...)
	pool = append(pool, s.sm.news[symbol]...)
	sortPress(pool)
	return pool
}
