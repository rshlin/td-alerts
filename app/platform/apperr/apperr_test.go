package apperr_test

import (
	"errors"
	"fmt"
	"testing"

	"td-alerts/app/platform/apperr"
)

func TestKinds(t *testing.T) {
	cause := errors.New("connection refused")
	errRuleNotFound := apperr.New(apperr.NotFound, "rule r1 not found")
	tests := []struct {
		name string
		err  error
		kind apperr.Kind
		msg  string
	}{
		{"new", apperr.New(apperr.Invalid, "condition.all[1].right: missing"), apperr.Invalid, "condition.all[1].right: missing"},
		{"wrapped by fmt", fmt.Errorf("delete: %w", errRuleNotFound), apperr.NotFound, "delete: rule r1 not found"},
		{"errorf with cause", apperr.Errorf(apperr.Unavailable, "load AAPL: %w", cause), apperr.Unavailable, "load AAPL: connection refused"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !errors.Is(tt.err, tt.kind) {
				t.Errorf("errors.Is(err, %q) = false", tt.kind)
			}
			for _, other := range []apperr.Kind{apperr.Invalid, apperr.NotFound, apperr.Unavailable} {
				if other != tt.kind && errors.Is(tt.err, other) {
					t.Errorf("errors.Is(err, %q) = true, want only %q", other, tt.kind)
				}
			}
			if kind, ok := apperr.KindOf(tt.err); !ok || kind != tt.kind {
				t.Errorf("KindOf = %q, %v; want %q", kind, ok, tt.kind)
			}
			if got := tt.err.Error(); got != tt.msg {
				t.Errorf("Error() = %q, want %q", got, tt.msg)
			}
		})
	}

	if !errors.Is(apperr.Errorf(apperr.Unavailable, "load: %w", cause), cause) {
		t.Error("Errorf does not keep the cause")
	}
	if _, ok := apperr.KindOf(cause); ok {
		t.Error("KindOf on a plain error reports a kind")
	}
}
