// Package controller serves the daily operations of the API: backtest.
package controller

import (
	"context"
	"net/http"

	"td-alerts/app/api"
)

// Controller implements the daily part of api.StrictServerInterface.
type Controller struct{}

// New returns the daily controller.
func New() *Controller { return &Controller{} }

// BacktestRule handles GET /users/{user_id}/rules/{rule_id}/backtest.
func (c *Controller) BacktestRule(context.Context, api.BacktestRuleRequestObject) (api.BacktestRuleResponseObject, error) {
	return api.BacktestRuledefaultJSONResponse{StatusCode: http.StatusNotImplemented, Body: api.Error{Error: "backtestRule is not implemented yet"}}, nil
}
