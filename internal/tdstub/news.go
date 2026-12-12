package tdstub

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

func sortPress(list []PressRelease) {
	slices.SortStableFunc(list, func(a, b PressRelease) int { return b.T.Compare(a.T) })
}

// pressReleases serves /press_releases from the recorded pool of the symbol plus injected items. The
// recording shows a default page size of 2; paging and start_date/end_date are honoured, newest first.
func (s *Server) pressReleases(w http.ResponseWriter, q url.Values) {
	symbol := SymbolKey(q.Get("symbol"))
	if symbol == "" || !s.sm.symbols[symbol] {
		s.recordedErr(w, s.sm.errs.unknownSymbolOther)
		return
	}
	per, page := 2, 1
	for _, p := range []struct {
		name string
		dst  *int
	}{{"outputsize", &per}, {"page", &page}} {
		if v := q.Get(p.name); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 {
				s.apiError(w, 400, "Invalid **"+p.name+"** provided: "+v+".")
				return
			}
			*p.dst = n
		}
	}
	var from, to *time.Time
	for _, p := range []struct {
		name string
		dst  **time.Time
	}{{"start_date", &from}, {"end_date", &to}} {
		if v := q.Get(p.name); v != "" {
			t, err := parseTime(v)
			if err != nil {
				s.apiError(w, 400, "Invalid **"+p.name+"** provided: "+v+".")
				return
			}
			*p.dst = &t
		}
	}
	var items []string
	skip := (page - 1) * per
	for _, pr := range s.pressPool(symbol) {
		if (from != nil && pr.T.Before(*from)) || (to != nil && pr.T.After(*to)) {
			continue
		}
		if skip > 0 {
			skip--
			continue
		}
		if len(items) == per {
			break
		}
		items = append(items, pr.Raw)
	}
	body := `{"pagination":{"current_page":` + strconv.Itoa(page) + `,"per_page":` + strconv.Itoa(per) +
		`},"press_releases":[` + strings.Join(items, ",") + `],"status":"ok"}`
	s.writeBody(w, 200, "application/json; charset=utf-8", []byte(body))
}
