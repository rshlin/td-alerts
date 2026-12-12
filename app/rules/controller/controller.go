// Package controller serves the rules operations of the API: create, list and delete.
package controller

import (
	"context"
	"net/http"

	"td-alerts/app/api"
)

// Controller implements the rules part of api.StrictServerInterface.
type Controller struct{}

// New returns the rules controller.
func New() *Controller { return &Controller{} }

// CreateRule handles POST /users/{user_id}/rules.
func (c *Controller) CreateRule(context.Context, api.CreateRuleRequestObject) (api.CreateRuleResponseObject, error) {
	return api.CreateRuledefaultJSONResponse{StatusCode: http.StatusNotImplemented, Body: api.Error{Error: "createRule is not implemented yet"}}, nil
}

// ListRules handles GET /users/{user_id}/rules.
func (c *Controller) ListRules(context.Context, api.ListRulesRequestObject) (api.ListRulesResponseObject, error) {
	return api.ListRulesdefaultJSONResponse{StatusCode: http.StatusNotImplemented, Body: api.Error{Error: "listRules is not implemented yet"}}, nil
}

// DeleteRule handles DELETE /users/{user_id}/rules/{rule_id}.
func (c *Controller) DeleteRule(context.Context, api.DeleteRuleRequestObject) (api.DeleteRuleResponseObject, error) {
	return api.DeleteRuledefaultJSONResponse{StatusCode: http.StatusNotImplemented, Body: api.Error{Error: "deleteRule is not implemented yet"}}, nil
}
