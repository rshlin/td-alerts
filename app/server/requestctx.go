package server

import (
	"context"

	"github.com/gin-gonic/gin"

	"td-alerts/app/api"
)

// requestContext hands every operation the request's own context instead of the *gin.Context
// the generated strict server passes. gin pools its Context and rewrites it for the next
// request, but database/sql and others keep watching the context they were given after the
// handler returns, which is a data race on the pooled value. The request context carries the
// request id and ends with the request, as handlers expect.
//
// The strict middleware hook cannot do this: it sees only *gin.Context, and the generated
// wrapper passes that very value on to the operation.
type requestContext struct{ next api.StrictServerInterface }

// Not embedded on purpose: a new spec operation fails to compile here until it gets its method.
var _ api.StrictServerInterface = requestContext{}

func detach(ctx context.Context) context.Context {
	if c, ok := ctx.(*gin.Context); ok {
		return c.Request.Context()
	}
	return ctx
}

func (s requestContext) EvalTicks(ctx context.Context, r api.EvalTicksRequestObject) (api.EvalTicksResponseObject, error) {
	return s.next.EvalTicks(detach(ctx), r)
}

func (s requestContext) GetHealthz(ctx context.Context, r api.GetHealthzRequestObject) (api.GetHealthzResponseObject, error) {
	return s.next.GetHealthz(detach(ctx), r)
}

func (s requestContext) GetReadyz(ctx context.Context, r api.GetReadyzRequestObject) (api.GetReadyzResponseObject, error) {
	return s.next.GetReadyz(detach(ctx), r)
}

func (s requestContext) ListAlerts(ctx context.Context, r api.ListAlertsRequestObject) (api.ListAlertsResponseObject, error) {
	return s.next.ListAlerts(detach(ctx), r)
}

func (s requestContext) ListRules(ctx context.Context, r api.ListRulesRequestObject) (api.ListRulesResponseObject, error) {
	return s.next.ListRules(detach(ctx), r)
}

func (s requestContext) CreateRule(ctx context.Context, r api.CreateRuleRequestObject) (api.CreateRuleResponseObject, error) {
	return s.next.CreateRule(detach(ctx), r)
}

func (s requestContext) DeleteRule(ctx context.Context, r api.DeleteRuleRequestObject) (api.DeleteRuleResponseObject, error) {
	return s.next.DeleteRule(detach(ctx), r)
}

func (s requestContext) BacktestRule(ctx context.Context, r api.BacktestRuleRequestObject) (api.BacktestRuleResponseObject, error) {
	return s.next.BacktestRule(detach(ctx), r)
}
