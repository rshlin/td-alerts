package server

import (
	"context"
	"net/http"

	"td-alerts/app/api"
)

// Health serves /healthz and /readyz.
type Health struct{}

// GetHealthz reports that the process is alive.
func (Health) GetHealthz(context.Context, api.GetHealthzRequestObject) (api.GetHealthzResponseObject, error) {
	return api.GetHealthz200JSONResponse{Status: "ok"}, nil
}

// GetReadyz reports whether the database and the feed are ready.
func (Health) GetReadyz(context.Context, api.GetReadyzRequestObject) (api.GetReadyzResponseObject, error) {
	return api.GetReadyzdefaultJSONResponse{StatusCode: http.StatusNotImplemented, Body: api.Error{Error: "getReadyz is not implemented yet"}}, nil
}
