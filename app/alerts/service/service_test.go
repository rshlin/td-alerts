package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"td-alerts/app/alerts/domain"
	"td-alerts/app/platform/apperr"
)

type fakeStore struct {
	user  string
	since time.Time
	out   []domain.Alert
	err   error
}

func (f *fakeStore) List(_ context.Context, user string, since time.Time) ([]domain.Alert, error) {
	f.user, f.since = user, since
	return f.out, f.err
}

func TestListParsesSince(t *testing.T) {
	want := time.Date(2026, 12, 12, 15, 4, 10, 12_345_000, time.UTC)
	tests := []struct {
		name, since string
		want        time.Time
	}{
		{"absent", "", time.Time{}},
		{"rfc3339 micro", "2026-12-12T15:04:10.012345Z", want},
		{"offset", "2026-12-12T18:04:10.012345+03:00", want},
		{"date", "2026-12-12", time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)},
		{"unix seconds", "1797087850", time.Unix(1797087850, 0).UTC()},
		{"unix millis", "1797087850012", time.UnixMilli(1797087850012).UTC()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := &fakeStore{}
			if _, err := New(st).List(context.Background(), "u1", tt.since); err != nil {
				t.Fatal(err)
			}
			if st.user != "u1" || !st.since.Equal(tt.want) {
				t.Errorf("store got user %q since %v, want u1 %v", st.user, st.since, tt.want)
			}
		})
	}
}

func TestListRejectsBadSince(t *testing.T) {
	st := &fakeStore{}
	_, err := New(st).List(context.Background(), "u1", "yesterday")
	if !errors.Is(err, apperr.Invalid) {
		t.Fatalf("err = %v, want kind Invalid", err)
	}
	if got := err.Error(); len(got) < 6 || got[:6] != "since:" {
		t.Errorf("err = %q, want it to start with since:", got)
	}
}

func TestListStoreError(t *testing.T) {
	boom := errors.New("boom")
	_, err := New(&fakeStore{err: boom}).List(context.Background(), "u1", "")
	if !errors.Is(err, boom) {
		t.Errorf("err = %v, want it to wrap the store error", err)
	}
	if _, ok := apperr.KindOf(err); ok {
		t.Errorf("store failure must stay a plain error (500), got %v", err)
	}
}
