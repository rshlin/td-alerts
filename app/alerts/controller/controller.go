// Package controller serves the alerts operation of the API.
package controller

import (
	"context"

	"td-alerts/app/alerts/domain"
	"td-alerts/app/api"
	"td-alerts/app/platform/timefmt"
)

// Service lists a user's alerts; since is the raw query value, empty when absent.
type Service interface {
	List(ctx context.Context, userID, since string) ([]domain.Alert, error)
}

// Controller implements the alerts part of api.StrictServerInterface.
type Controller struct{ svc Service }

// New returns the alerts controller.
func New(svc Service) *Controller { return &Controller{svc: svc} }

// ListAlerts handles GET /users/{user_id}/alerts.
func (c *Controller) ListAlerts(ctx context.Context, req api.ListAlertsRequestObject) (api.ListAlertsResponseObject, error) {
	var since string
	if req.Params.Since != nil {
		since = *req.Params.Since
	}
	alerts, err := c.svc.List(ctx, req.UserId, since)
	if err != nil {
		return nil, err
	}
	out := make([]api.Alert, len(alerts))
	for i, a := range alerts {
		values := make(api.Values, len(a.Values)+len(a.Text))
		for k, v := range a.Values {
			values[string(k)] = v
		}
		for k, v := range a.Text {
			values[k] = v
		}
		out[i] = api.Alert{
			AlertId:     a.ID,
			RuleId:      a.RuleID,
			Symbol:      a.Symbol,
			TriggeredAt: timefmt.Milli(a.TriggeredAt),
			DetectedAt:  timefmt.Micro(a.DetectedAt),
			Values:      values,
		}
	}
	return api.ListAlerts200JSONResponse{Alerts: out}, nil
}
