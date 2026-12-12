// Package controller serves the stream operations of the API: eval ticks.
package controller

import (
	"context"
	"net/http"

	"td-alerts/app/api"
)

// Controller implements the stream part of api.StrictServerInterface.
type Controller struct{}

// New returns the stream controller.
func New() *Controller { return &Controller{} }

// EvalTicks handles POST /eval/ticks.
func (c *Controller) EvalTicks(context.Context, api.EvalTicksRequestObject) (api.EvalTicksResponseObject, error) {
	return api.EvalTicksdefaultJSONResponse{StatusCode: http.StatusNotImplemented, Body: api.Error{Error: "evalTicks is not implemented yet"}}, nil
}
