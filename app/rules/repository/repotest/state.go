package repotest

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"testing"

	"td-alerts/app/condition"
	"td-alerts/app/rules/domain"
)

func testSaveStateRoundTrip(t *testing.T, open Opener, a Adapter) {
	ctx := context.Background()
	write, read, _ := open(t)
	if _, err := write.Exec(a.Rebind(`INSERT INTO rules (id, user_id, name, symbols, condition, class, created_at)
		VALUES ('r1', 'u1', 'n', '["A"]', '{}', 'stream', 0)`)); err != nil {
		t.Fatal(err)
	}
	held := domain.RuleState{RuleID: "r1", Symbol: "A", Active: true,
		Held: condition.Frame{"price": condition.Of(1.5), "rsi": {}}}
	save := func(states ...domain.RuleState) {
		t.Helper()
		tx, err := write.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.SaveState(ctx, tx, states...); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	readStates := func() (got []domain.RuleState) {
		t.Helper()
		rows, err := read.Query(a.Rebind(`SELECT rule_id, symbol, active, held FROM rule_state ORDER BY symbol`))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var s domain.RuleState
			var h sql.NullString
			if err := rows.Scan(&s.RuleID, &s.Symbol, &s.Active, &h); err != nil {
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
	if got, want := readStates(), []domain.RuleState{held, plain}; !reflect.DeepEqual(got, want) {
		t.Errorf("after insert = %+v, want %+v", got, want)
	}

	cleared := domain.RuleState{RuleID: "r1", Symbol: "A"}
	save(cleared)
	if got, want := readStates(), []domain.RuleState{cleared, plain}; !reflect.DeepEqual(got, want) {
		t.Errorf("after update = %+v, want %+v", got, want)
	}
}
