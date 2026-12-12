// Package controller serves the rules operations of the API: create, list and delete.
package controller

import (
	"context"
	"encoding/json"

	"td-alerts/app/api"
	"td-alerts/app/rules/domain"
)

// Service is what the controller needs from the rules scenarios.
type Service interface {
	Create(ctx context.Context, userID, name string, symbols []string, cond json.RawMessage) (string, error)
	List(ctx context.Context, userID string) ([]domain.Rule, error)
	Delete(ctx context.Context, userID, ruleID string) error
}

// Controller implements the rules part of api.StrictServerInterface.
type Controller struct{ svc Service }

// New returns the rules controller.
func New(svc Service) *Controller { return &Controller{svc: svc} }

// CreateRule handles POST /users/{user_id}/rules.
func (c *Controller) CreateRule(ctx context.Context, req api.CreateRuleRequestObject) (api.CreateRuleResponseObject, error) {
	var name string
	if req.Body.Name != nil {
		name = *req.Body.Name
	}
	id, err := c.svc.Create(ctx, req.UserId, name, req.Body.Symbols, req.Body.Condition)
	if err != nil {
		return nil, err
	}
	return api.CreateRule201JSONResponse{RuleId: id}, nil
}

// ListRules handles GET /users/{user_id}/rules.
func (c *Controller) ListRules(ctx context.Context, req api.ListRulesRequestObject) (api.ListRulesResponseObject, error) {
	rules, err := c.svc.List(ctx, req.UserId)
	if err != nil {
		return nil, err
	}
	out := make([]api.Rule, len(rules))
	for i, r := range rules {
		out[i] = api.Rule{RuleId: r.ID, Name: r.Name, Symbols: r.Symbols, Condition: r.Condition}
	}
	return api.ListRules200JSONResponse{Rules: out}, nil
}

// DeleteRule handles DELETE /users/{user_id}/rules/{rule_id}.
func (c *Controller) DeleteRule(ctx context.Context, req api.DeleteRuleRequestObject) (api.DeleteRuleResponseObject, error) {
	if err := c.svc.Delete(ctx, req.UserId, req.RuleId); err != nil {
		return nil, err
	}
	return api.DeleteRule204Response{}, nil
}
