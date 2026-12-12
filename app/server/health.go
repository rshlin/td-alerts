package server

import (
	"context"
	"log/slog"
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

// failure is a check that did not pass.
type failure struct {
	name string
	err  error
}

// failing runs every check concurrently, each with its own timeout, and returns the ones that fail
// in registration order.
func (r *Readiness) failing(ctx context.Context) []failure {
	r.mu.RLock()
	checks := append([]Check(nil), r.checks...)
	r.mu.RUnlock()

	errs := make([]error, len(checks))
	var wg sync.WaitGroup
	for i, c := range checks {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, checkTimeout)
			defer cancel()
			errs[i] = c.Func(ctx)
		})
	}
	wg.Wait()
	var failed []failure
	for i, err := range errs {
		if err != nil {
			failed = append(failed, failure{checks[i].Name, err})
		}
	}
	return failed
}

// Health serves /healthz and /readyz. A Health without Readiness is always ready.
type Health struct {
	Readiness *Readiness
	// Logger receives the reason a check failed; the response names the check only.
	Logger *slog.Logger
}

// GetHealthz reports that the process is alive.
func (Health) GetHealthz(context.Context, api.GetHealthzRequestObject) (api.GetHealthzResponseObject, error) {
	return api.GetHealthz200JSONResponse{Status: "ok"}, nil
}

// GetReadyz reports 200 when every registered check passes and 503 naming the failing ones otherwise.
func (h Health) GetReadyz(ctx context.Context, _ api.GetReadyzRequestObject) (api.GetReadyzResponseObject, error) {
	if h.Readiness != nil {
		if failed := h.Readiness.failing(ctx); len(failed) > 0 {
			names := make([]string, len(failed))
			for i, f := range failed {
				names[i] = f.name
				if h.Logger != nil {
					h.Logger.WarnContext(ctx, "readiness check failed", "check", f.name, "err", f.err)
				}
			}
			msg := "not ready: " + strings.Join(names, ", ")
			return api.GetReadyz503JSONResponse{UnavailableJSONResponse: api.UnavailableJSONResponse{Error: msg}}, nil
		}
	}
	return api.GetReadyz200JSONResponse{Status: "ready"}, nil
}
