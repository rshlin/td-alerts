package repotest

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"td-alerts/app/rules/domain"
)

// testSaveStateRacesDelete: a rule deleted while another transaction writes its
// state does not fail that transaction, and no state of the rule remains.
func testSaveStateRacesDelete(t *testing.T, open Opener, a Adapter) {
	ctx := context.Background()
	write, read, _ := open(t)
	rule := domain.Rule{ID: "r1", UserID: "u1", Name: "n", Symbols: []string{"A"},
		Condition: json.RawMessage(`{}`), Class: domain.ClassStream, CreatedAt: time.Unix(0, 0).UTC()}
	if err := a.NewStore(write, read).Insert(ctx, rule); err != nil {
		t.Fatal(err)
	}

	// (1) B deletes the rule and keeps its transaction open.
	txB, err := write.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = txB.Rollback() }()
	if _, err := txB.ExecContext(ctx, a.Rebind(`DELETE FROM rules WHERE id = ?`), rule.ID); err != nil {
		t.Fatal(err)
	}

	// (2) A writes the rule's state and commits.
	done := make(chan error, 1)
	go func() {
		txA, err := write.BeginTx(ctx, nil)
		if err != nil {
			done <- err
			return
		}
		if err := a.SaveState(ctx, txA, domain.RuleState{RuleID: rule.ID, Symbol: "A", Active: true}); err != nil {
			_ = txA.Rollback()
			done <- err
			return
		}
		done <- txA.Commit()
	}()

	// (3) Once A waits on B, B commits.
	deadline := time.Now().Add(10 * time.Second)
	for !a.Blocked(write) {
		select {
		case err := <-done:
			t.Fatalf("the state writer finished before the delete committed: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the state writer never waited on the delete")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := txB.Commit(); err != nil {
		t.Fatal(err)
	}

	// (4) A committed and left nothing behind.
	if err := <-done; err != nil {
		t.Fatalf("SaveState during a delete = %v, want nil", err)
	}
	var n int
	if err := read.QueryRowContext(ctx, a.Rebind(`SELECT count(*) FROM rule_state WHERE rule_id = ?`), rule.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("rule_state rows of the deleted rule = %d, want 0", n)
	}
}
