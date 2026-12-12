// Package controller serves the daily operations of the API: backtest.
package controller

import (
	"context"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"td-alerts/app/api"
	"td-alerts/app/daily/domain"
)

// Service runs backtests.
type Service interface {
	Backtest(ctx context.Context, userID, ruleID string, days int) ([]domain.Alert, error)
}

// Controller implements the daily part of api.StrictServerInterface.
type Controller struct{ svc Service }

// New returns the daily controller.
func New(svc Service) *Controller { return &Controller{svc: svc} }

// BacktestRule handles GET /users/{user_id}/rules/{rule_id}/backtest.
func (c *Controller) BacktestRule(ctx context.Context, req api.BacktestRuleRequestObject) (api.BacktestRuleResponseObject, error) {
	days := domain.DefaultDays
	if req.Params.Days != nil {
		days = *req.Params.Days
	}
	alerts, err := c.svc.Backtest(ctx, req.UserId, req.RuleId, days)
	if err != nil {
		return nil, err
	}
	out := make([]api.BacktestAlert, len(alerts))
	for i, a := range alerts {
		values := make(api.Values, len(a.Values))
		for k, v := range a.Values {
			values[string(k)] = v
		}
		out[i] = api.BacktestAlert{Symbol: a.Symbol, TriggeredAt: openapi_types.Date{Time: a.Date}, Values: values}
	}
	return api.BacktestRule200JSONResponse{Alerts: out}, nil
}
