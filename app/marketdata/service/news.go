package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"td-alerts/app/marketdata/domain"
	"td-alerts/app/platform/timefmt"
)

// PressRelease is one item of /press_releases.
type PressRelease struct {
	ID    string
	Title string
	// URL is the item's link; empty when the API gives none.
	URL string
	// Time is the item's datetime, in UTC.
	Time time.Time
	// Languages are the item's language tags as the API gives them, for example en-US.
	Languages []string
}

// PressReleaseQuery asks for every press release of Symbol dated at or after Start.
type PressReleaseQuery struct {
	Symbol string
	Start  time.Time
	// PageSize is the outputsize asked for each page; the API may serve fewer per page.
	PageSize int
	// MaxPages bounds the pages read; a list that has more is an error, not a partial answer.
	MaxPages int
}

// pressReleaseDateLayout is how start_date is written; the request asks for timezone=UTC.
const pressReleaseDateLayout = "2006-01-02T15:04:05"

// PressReleases reads every page of the symbol's press releases since q.Start, at the news priority
// (the lowest: it waits behind backtests, warm-up and daily data, and leaves the reserve alone).
// The list is complete or there is an error: a failed page fails the whole call. A symbol the API
// has no data for has no press releases. Items whose datetime does not parse are left out.
func (s *Service) PressReleases(ctx context.Context, q PressReleaseQuery) ([]PressRelease, error) {
	if q.PageSize < 1 || q.MaxPages < 1 {
		return nil, fmt.Errorf("press releases of %s: page size %d and max pages %d, want at least 1", q.Symbol, q.PageSize, q.MaxPages)
	}
	var out []PressRelease
	for page := 1; ; page++ {
		if page > q.MaxPages {
			return nil, fmt.Errorf("press releases of %s: more than %d pages", q.Symbol, q.MaxPages)
		}
		resp, err := s.Get(ctx, domain.Request{Endpoint: "press_releases", Priority: domain.News, Params: map[string]string{
			"symbol":     q.Symbol,
			"start_date": q.Start.UTC().Format(pressReleaseDateLayout),
			"outputsize": strconv.Itoa(q.PageSize),
			"page":       strconv.Itoa(page),
		}})
		if errors.Is(err, domain.ErrNoData) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("press releases of %s, page %d: %w", q.Symbol, page, err)
		}
		items, count, perPage, err := parsePressReleases(resp.Body)
		if err != nil {
			return nil, fmt.Errorf("press releases of %s, page %d: %w", q.Symbol, page, err)
		}
		out = append(out, items...)
		// The answer has no page count: a page shorter than its own page size is the last one.
		if perPage < 1 {
			perPage = q.PageSize
		}
		if count == 0 || count < perPage {
			return out, nil
		}
	}
}

// pressRelease is the part of an item that is read; language is a list of tags (one string is
// accepted too).
type pressRelease struct {
	ID       string          `json:"id"`
	Datetime string          `json:"datetime"`
	Title    string          `json:"title"`
	URL      string          `json:"url"`
	Language json.RawMessage `json:"language"`
}

// parsePressReleases returns a page's items (dated ones only), the number of items on the page before
// that filter (it decides whether the page is the last), and the page size the answer reports (0 when
// absent).
func parsePressReleases(body []byte) ([]PressRelease, int, int, error) {
	var doc struct {
		Pagination struct {
			PerPage int `json:"per_page"`
		} `json:"pagination"`
		PressReleases *[]pressRelease `json:"press_releases"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, 0, 0, fmt.Errorf("decode: %w", err)
	}
	if doc.PressReleases == nil {
		return nil, 0, 0, errors.New("the answer has no press_releases")
	}
	raw := *doc.PressReleases
	out := make([]PressRelease, 0, len(raw))
	for _, p := range raw {
		t, err := timefmt.Parse(p.Datetime)
		if err != nil || p.ID == "" {
			continue
		}
		out = append(out, PressRelease{ID: p.ID, Title: p.Title, URL: p.URL, Time: t, Languages: languages(p.Language)})
	}
	return out, len(raw), doc.Pagination.PerPage, nil
}

func languages(raw json.RawMessage) []string {
	var list []string
	if json.Unmarshal(raw, &list) == nil {
		return list
	}
	var one string
	if json.Unmarshal(raw, &one) == nil && one != "" {
		return []string{one}
	}
	return nil
}
