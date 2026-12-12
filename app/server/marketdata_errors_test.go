package server

import (
	"context"
	"net/http"
	"testing"

	"td-alerts/app/api"
	"td-alerts/app/marketdata/domain"
)

// mdProbe returns market data errors unwrapped, as a controller that forwards a service error would.
type mdProbe struct{ Controllers }

func (mdProbe) DeleteRule(_ context.Context, req api.DeleteRuleRequestObject) (api.DeleteRuleResponseObject, error) {
	switch req.RuleId {
	case "nodata":
		return nil, &domain.Error{Reason: domain.ReasonNoData, Status: 404, Message: "symbol", Credits: domain.NoCredits}
	case "invalid":
		return nil, &domain.Error{Reason: domain.ReasonInvalid, Status: 400, Credits: domain.NoCredits}
	default:
		return nil, &domain.Error{Reason: domain.ReasonUnauthorized, Status: 401, Credits: domain.NoCredits}
	}
}

func TestMarketDataErrorsMapToStatusByKind(t *testing.T) {
	h := newTestRouter(t, mdProbe{stubs()})
	for id, want := range map[string]int{"nodata": 404, "invalid": 400, "key": http.StatusServiceUnavailable} {
		if status, _ := do(t, h, http.MethodDelete, "/users/u1/rules/"+id, ""); status != want {
			t.Errorf("%s: status %d, want %d", id, status, want)
		}
	}
}
