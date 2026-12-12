package service_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"td-alerts/app/marketdata/domain"
	"td-alerts/app/marketdata/service"
)

// pagesFetcher serves /press_releases pages from a list of bodies (page n is bodies[n-1]); a page
// beyond the list is an empty page, and a page in fail is a server error.
type pagesFetcher struct {
	mu     sync.Mutex
	bodies []string
	fail   map[string]bool
	noData bool
	reqs   []domain.Request
}

func (f *pagesFetcher) Fetch(_ context.Context, req domain.Request) (domain.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, req)
	if f.noData {
		return domain.Response{}, &domain.Error{Reason: domain.ReasonNoData, Status: 404, Credits: domain.NoCredits}
	}
	page := req.Params["page"]
	if f.fail[page] {
		return domain.Response{}, &domain.Error{Reason: domain.ReasonUnavailable, Status: 503, Credits: domain.NoCredits}
	}
	var n int
	_, _ = fmt.Sscan(page, &n)
	body := `{"pagination":{"current_page":` + page + `,"per_page":2},"press_releases":[],"status":"ok"}`
	if n >= 1 && n <= len(f.bodies) {
		body = f.bodies[n-1]
	}
	return domain.Response{Body: []byte(body), Credits: domain.NoCredits}, nil
}

func prPage(perPage int, items ...string) string {
	return fmt.Sprintf(`{"pagination":{"current_page":1,"per_page":%d},"press_releases":[%s],"status":"ok"}`, perPage, strings.Join(items, ","))
}

func pr(id, at, lang string) string {
	return fmt.Sprintf(`{"id":%q,"datetime":%q,"title":"T %s","url":"https://x/%s","language":[%q],"body":""}`, id, at, id, id, lang)
}

func query() service.PressReleaseQuery {
	return service.PressReleaseQuery{Symbol: "AAPL", Start: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), PageSize: 2, MaxPages: 5}
}

func TestPressReleasesReadsEveryPage(t *testing.T) {
	f := &pagesFetcher{bodies: []string{
		prPage(2, pr("a", "2026-12-03T14:57:00Z", "en-US"), pr("b", "2026-11-11T13:37:00Z", "es")),
		prPage(2, pr("c", "2026-11-09T16:46:00Z", "en-US"), `{"id":"d","datetime":"not a date"}`),
		prPage(2, pr("e", "2026-11-02T12:30:00Z", "en-US")),
	}}
	s := newService(t, 50, f, newFakeClock())
	got, err := s.PressReleases(context.Background(), query())
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, p := range got {
		ids = append(ids, p.ID)
	}
	// d has no date and is left out, yet its page was full, so page 3 is read.
	if strings.Join(ids, ",") != "a,b,c,e" {
		t.Errorf("ids %v, want a,b,c,e", ids)
	}
	a := got[0]
	if a.Title != "T a" || a.URL != "https://x/a" || !a.Time.Equal(time.Date(2026, 12, 3, 14, 57, 0, 0, time.UTC)) || a.Languages[0] != "en-US" {
		t.Errorf("first item %+v", a)
	}
	if len(f.reqs) != 3 {
		t.Fatalf("%d requests, want 3", len(f.reqs))
	}
	r := f.reqs[0]
	if r.Endpoint != "press_releases" || r.Priority != domain.News || r.Params["start_date"] != "2026-11-01T00:00:00" ||
		r.Params["outputsize"] != "2" || r.Params["page"] != "1" || r.Params["symbol"] != "AAPL" {
		t.Errorf("request %+v", r)
	}
}

// A full last page costs one more request, which answers an empty page.
func TestPressReleasesStopsAtAnEmptyPage(t *testing.T) {
	f := &pagesFetcher{bodies: []string{prPage(2, pr("a", "2026-12-03T14:57:00Z", "en"), pr("b", "2026-12-02T14:57:00Z", "en"))}}
	got, err := newService(t, 50, f, newFakeClock()).PressReleases(context.Background(), query())
	if err != nil || len(got) != 2 || len(f.reqs) != 2 {
		t.Errorf("got %d items, %d requests, err %v; want 2, 2, nil", len(got), len(f.reqs), err)
	}
}

// The page size the answer reports decides the last page, not the size asked for.
func TestPressReleasesUsesTheAnsweredPageSize(t *testing.T) {
	f := &pagesFetcher{bodies: []string{
		prPage(1, pr("a", "2026-12-03T14:57:00Z", "en")),
		prPage(1, pr("b", "2026-12-02T14:57:00Z", "en")),
	}}
	q := query()
	q.PageSize = 10
	got, err := newService(t, 50, f, newFakeClock()).PressReleases(context.Background(), q)
	if err != nil || len(got) != 2 {
		t.Errorf("got %d items, err %v; want both pages", len(got), err)
	}
}

func TestPressReleasesFailedPageFailsTheList(t *testing.T) {
	f := &pagesFetcher{
		bodies: []string{prPage(2, pr("a", "2026-12-03T14:57:00Z", "en"), pr("b", "2026-12-02T14:57:00Z", "en"))},
		fail:   map[string]bool{"2": true},
	}
	got, err := newService(t, 50, f, newFakeClock()).PressReleases(context.Background(), query())
	if !errors.Is(err, domain.ErrUnavailable) || got != nil {
		t.Errorf("got %v, err %v; want no list and an unavailable error", got, err)
	}
}

func TestPressReleasesTooManyPagesIsAnError(t *testing.T) {
	full := prPage(2, pr("a", "2026-12-03T14:57:00Z", "en"), pr("b", "2026-12-02T14:57:00Z", "en"))
	f := &pagesFetcher{bodies: []string{full, full, full}}
	q := query()
	q.MaxPages = 2
	if _, err := newService(t, 50, f, newFakeClock()).PressReleases(context.Background(), q); err == nil {
		t.Error("a list longer than MaxPages was returned")
	}
}

func TestPressReleasesNoDataIsAnEmptyList(t *testing.T) {
	got, err := newService(t, 50, &pagesFetcher{noData: true}, newFakeClock()).PressReleases(context.Background(), query())
	if err != nil || len(got) != 0 {
		t.Errorf("got %v, err %v; want an empty list", got, err)
	}
}

func TestPressReleasesBadAnswerIsAnError(t *testing.T) {
	f := &pagesFetcher{bodies: []string{`{"status":"ok"}`}}
	if _, err := newService(t, 50, f, newFakeClock()).PressReleases(context.Background(), query()); err == nil {
		t.Error("an answer without press_releases was accepted")
	}
	q := query()
	q.PageSize = 0
	if _, err := newService(t, 50, f, newFakeClock()).PressReleases(context.Background(), q); err == nil {
		t.Error("page size 0 was accepted")
	}
}
