package server

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"td-alerts/app/api"
)

const checkTimeout = 2 * time.Second

// Check is one readiness condition, for example "sqlite" or "feed". Func returns nil when the
// dependency is ready.
type Check struct {
	Name string
	Func func(ctx context.Context) error
}

// Readiness is the set of checks behind /readyz. Modules register theirs while wiring.
type Readiness struct {
	mu     sync.RWMutex
	checks []Check
}

// Register adds a check.
func (r *Readiness) Register(c Check) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.checks = append(r.checks, c)
}

// failing runs every check and describes the ones that fail as "name: error".
func (r *Readiness) failing(ctx context.Context) []string {
	r.mu.RLock()
	checks := append([]Check(nil), r.checks...)
	r.mu.RUnlock()

	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	var failed []string
	for _, c := range checks {
		if err := c.Func(ctx); err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", c.Name, err))
		}
	}
	return failed
}

// Health serves /healthz and /readyz. A Health without Readiness is always ready.
type Health struct{ Readiness *Readiness }

// GetHealthz reports that the process is alive.
func (Health) GetHealthz(context.Context, api.GetHealthzRequestObject) (api.GetHealthzResponseObject, error) {
	return api.GetHealthz200JSONResponse{Status: "ok"}, nil
}

// GetReadyz reports 200 when every registered check passes and 503 naming the failing ones otherwise.
func (h Health) GetReadyz(ctx context.Context, _ api.GetReadyzRequestObject) (api.GetReadyzResponseObject, error) {
	if h.Readiness != nil {
		if failed := h.Readiness.failing(ctx); len(failed) > 0 {
			msg := "not ready: " + strings.Join(failed, "; ")
			return api.GetReadyz503JSONResponse{UnavailableJSONResponse: api.UnavailableJSONResponse{Error: msg}}, nil
		}
	}
	return api.GetReadyz200JSONResponse{Status: "ready"}, nil
}
