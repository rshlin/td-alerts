// Package server is the HTTP shell: a gin engine with an explicit middleware chain, the generated
// routes bound to the module controllers, JSON errors everywhere and graceful shutdown.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"td-alerts/app/api"
)

const readHeaderTimeout = 10 * time.Second

// Server serves the API.
type Server struct {
	cfg    Config
	logger *slog.Logger
	http   *http.Server
}

// Option customizes the server.
type Option func(*options)

type options struct {
	metrics   http.Handler
	evalOwner EvalOwner
	instance  string
}

// WithMetrics serves h on GET /metrics.
func WithMetrics(h http.Handler) Option { return func(o *options) { o.metrics = h } }

// New builds the server; it does not listen yet.
func New(cfg Config, logger *slog.Logger, controllers Controllers, opts ...Option) (*Server, error) {
	logger = slog.New(WithRequestID(logger.Handler()))
	router, err := newRouter(cfg, logger, controllers, opts...)
	if err != nil {
		return nil, err
	}
	return &Server{
		cfg:    cfg,
		logger: logger,
		http: &http.Server{
			Handler:           router,
			ReadHeaderTimeout: readHeaderTimeout,
			ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
		},
	}, nil
}

// Run listens on the configured address and serves until ctx is done, then shuts down gracefully.
func (s *Server) Run(ctx context.Context) error {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", s.cfg.Addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", s.cfg.Addr, err)
	}
	return s.Serve(ctx, ln)
}

// Serve serves on ln until ctx is done, then stops accepting requests and waits for the ones in
// flight for at most the shutdown timeout.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	served := make(chan error, 1)
	go func() { served <- s.http.Serve(ln) }()
	s.logger.InfoContext(ctx, "listening", "addr", ln.Addr().String())

	select {
	case err := <-served:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}

	s.logger.InfoContext(ctx, "shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.cfg.ShutdownTimeout)
	defer cancel()
	shutdownErr := s.http.Shutdown(shutdownCtx)
	if shutdownErr != nil {
		// Handlers are still running: cut their connections so that nothing uses the database
		// once Serve returns.
		s.logger.WarnContext(ctx, "graceful shutdown timed out, closing connections", "err", shutdownErr)
		if err := s.http.Close(); err != nil {
			s.logger.ErrorContext(ctx, "closing the server failed", "err", err)
		}
	}
	if err := <-served; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}
	if shutdownErr != nil {
		return fmt.Errorf("shutdown: %w", shutdownErr)
	}
	return nil
}

func newRouter(cfg Config, logger *slog.Logger, ssi api.StrictServerInterface, opts ...Option) (*gin.Engine, error) {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	spec, err := specJSON()
	if err != nil {
		return nil, err
	}

	r := gin.New()
	// Route on the escaped path so a user_id with %2F stays one segment. gin would unescape the
	// parameters as a query string (+ becomes a space), so unescapePathParams does it instead.
	r.UseRawPath = true
	r.UnescapePathValues = false
	r.HandleMethodNotAllowed = true
	// A trailing slash or a different case is a different, unknown path: answer with the JSON 404,
	// not a bare redirect.
	r.RedirectTrailingSlash = false
	r.RedirectFixedPath = false
	// The access log and recovery log with *gin.Context; let it see the request context.
	r.ContextWithFallback = true

	r.Use(requestID, accessLog(logger), recovery(logger), unescapePathParams, limitBody(cfg.MaxBodyBytes), rejectUnknownRuleFields)
	r.NoRoute(noRoute)
	r.NoMethod(noMethod)

	r.GET("/openapi.json", func(c *gin.Context) {
		c.Data(http.StatusOK, "application/json", spec)
	})

	if o.metrics != nil {
		r.GET("/metrics", gin.WrapH(o.metrics))
	}

	handler := api.NewStrictHandlerWithOptions(requestContext{next: ssi}, nil, api.StrictGinServerOptions{
		RequestErrorHandlerFunc:  requestError,
		HandlerErrorFunc:         handlerError(logger),
		ResponseErrorHandlerFunc: responseError(logger),
	})
	var router gin.IRouter = r
	if o.evalOwner != nil {
		router = evalRouter{IRouter: r, forward: newEvalForwarder(o.evalOwner, o.instance, cfg.ForwardTimeout, logger).handle}
	}
	api.RegisterHandlersWithOptions(router, handler, api.GinServerOptions{ErrorHandler: paramError})
	return r, nil
}

// specJSON renders the embedded OpenAPI spec as JSON.
func specJSON() ([]byte, error) {
	spec, err := api.GetSwagger()
	if err != nil {
		return nil, fmt.Errorf("load embedded spec: %w", err)
	}
	b, err := json.Marshal(spec)
	if err != nil {
		return nil, fmt.Errorf("encode embedded spec: %w", err)
	}
	return b, nil
}
