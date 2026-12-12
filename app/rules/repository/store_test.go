package repository

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"td-alerts/app/platform/sqlite"
	"td-alerts/app/rules/domain"
	"td-alerts/app/rules/service"
)

func TestStoreRoundTripAndUserScope(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	s := NewStore(db.Write, db.Read)

	base := time.Date(2026, 12, 12, 10, 0, 0, 123456789, time.UTC)
	mk := func(id, user string, at time.Time) domain.Rule {
		return domain.Rule{ID: id, UserID: user, Name: id, Symbols: []string{"EUR/USD", "AAPL"},
			Condition: json.RawMessage(`{"a":1}`), Class: domain.ClassDaily, CreatedAt: at}
	}
	newer, older, other := mk("r2", "u1", base.Add(time.Second)), mk("r1", "u1", base), mk("r3", "u2", base)
	for _, r := range []domain.Rule{newer, older, other} {
		if err := s.Insert(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.List(ctx, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if want := []domain.Rule{older, newer}; !reflect.DeepEqual(got, want) {
		t.Errorf("List = %+v, want %+v", got, want)
	}
	if none, err := s.List(ctx, "nobody"); err != nil || none == nil || len(none) != 0 {
		t.Errorf("List of unknown user = %v, %v, want empty non-nil", none, err)
	}
	if _, err := s.Get(ctx, "u2", "r1"); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("Get of another user's rule = %v, want ErrNotFound", err)
	}
	if r, err := s.Get(ctx, "u1", "r1"); err != nil || !reflect.DeepEqual(r, older) {
		t.Errorf("Get = %+v, %v", r, err)
	}
	if err := s.Delete(ctx, "u2", "r1"); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("Delete of another user's rule = %v, want ErrNotFound", err)
	}
	if err := s.Delete(ctx, "u1", "r1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.List(ctx, "u1"); len(got) != 1 || got[0].ID != "r2" {
		t.Errorf("after delete List = %+v", got)
	}
}
