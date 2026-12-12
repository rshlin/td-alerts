package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"

	"td-alerts/app/condition"
	"td-alerts/app/platform/sqlite"
	"td-alerts/app/rules/domain"
)

func TestSaveStateRoundTrip(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Write.Exec(`INSERT INTO rules VALUES ('r1', 'u1', 'n', '["A"]', '{}', 'stream', 0)`); err != nil {
		t.Fatal(err)
	}
	held := domain.RuleState{RuleID: "r1", Symbol: "A", Active: true, LastStep: "s1",
		Held: condition.Frame{"price": condition.Of(1.5), "rsi": {}}}
	save := func(states ...domain.RuleState) {
		t.Helper()
		tx, err := db.Write.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := SaveState(ctx, tx, states...); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	read := func() (got []domain.RuleState) {
		t.Helper()
		rows, err := db.Read.Query(`SELECT rule_id, symbol, active, held, last_step FROM rule_state ORDER BY symbol`)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var s domain.RuleState
			var h sql.NullString
			if err := rows.Scan(&s.RuleID, &s.Symbol, &s.Active, &h, &s.LastStep); err != nil {
				t.Fatal(err)
			}
			if h.Valid {
				if err := json.Unmarshal([]byte(h.String), &s.Held); err != nil {
					t.Fatal(err)
				}
			}
			got = append(got, s)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return got
	}

	plain := domain.RuleState{RuleID: "r1", Symbol: "B"}
	save(held, plain, domain.RuleState{RuleID: "deleted", Symbol: "A", Active: true})
	if got, want := read(), []domain.RuleState{held, plain}; !reflect.DeepEqual(got, want) {
		t.Errorf("after insert = %+v, want %+v", got, want)
	}

	cleared := domain.RuleState{RuleID: "r1", Symbol: "A", LastStep: "s2"}
	save(cleared)
	if got, want := read(), []domain.RuleState{cleared, plain}; !reflect.DeepEqual(got, want) {
		t.Errorf("after update = %+v, want %+v", got, want)
	}
}
