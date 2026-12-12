// Package controller serves the alerts operation of the API.
package controller

import (
	"context"
	"net/http"

	"td-alerts/app/api"
)

// Controller implements the alerts part of api.StrictServerInterface.
type Controller struct{}

// New returns the alerts controller.
func New() *Controller { return &Controller{} }

// ListAlerts handles GET /users/{user_id}/alerts.
func (c *Controller) ListAlerts(context.Context, api.ListAlertsRequestObject) (api.ListAlertsResponseObject, error) {
	return api.ListAlertsdefaultJSONResponse{StatusCode: http.StatusNotImplemented, Body: api.Error{Error: "listAlerts is not implemented yet"}}, nil
}
