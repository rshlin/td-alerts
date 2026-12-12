package server

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	// evalTicksPath is the only route that forwards.
	evalTicksPath = "/eval/ticks"
	// evalShard is the ownership key shared by every EVAL:* symbol.
	evalShard = "EVAL"
	// forwardedByHeader marks a forwarded request with the instance that sent it; it allows one hop.
	forwardedByHeader = "X-Forwarded-By"
	// retryAfter tells the client when a 503 from forwarding is worth retrying, in seconds.
	retryAfter = "1"
)

// EvalOwner tells where the EVAL shard lives: the base URL of the instance that holds its lease,
// or self when that is this instance. An error means nobody holds it right now.
type EvalOwner interface {
	OwnerURL(symbol string) (url string, self bool, err error)
}

// WithEvalForwarding makes POST /eval/ticks forward to the owner of the EVAL shard when that is
// another instance; instance names this one in X-Forwarded-By (the hostname when empty). Without
// this option every request is applied locally.
func WithEvalForwarding(owner EvalOwner, instance string) Option {
	return func(o *options) {
		o.evalOwner = owner
		o.instance = instance
	}
}

// hopHeaders apply to one connection only and are never copied across the proxy.
var hopHeaders = []string{
	"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization",
	"Proxy-Connection", "Te", "Trailer", "Transfer-Encoding", "Upgrade",
}

// evalForwarder proxies /eval/ticks to the owner of the EVAL shard. The owner validates and
// applies the request, so its status and body, 400s included, reach the client unchanged.
type evalForwarder struct {
	owner    EvalOwner
	instance string
	client   *http.Client
	logger   *slog.Logger
}

func newEvalForwarder(owner EvalOwner, instance string, timeout time.Duration, logger *slog.Logger) *evalForwarder {
	if instance == "" {
		instance, _ = os.Hostname()
	}
	return &evalForwarder{
		owner:    owner,
		instance: instance,
		logger:   logger,
		client: &http.Client{
			Timeout:   timeout,
			Transport: directTransport(),
			// The owner answers itself; a redirect would be a misconfigured advertise URL.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// handle applies the request locally when this instance owns EVAL and forwards it otherwise.
// It reads the body only when it forwards; locally the handler reads it.
func (f *evalForwarder) handle(c *gin.Context) {
	url, self, err := f.owner.OwnerURL(evalShard)
	switch {
	case err != nil:
		f.unavailable(c, "eval shard has no owner right now", err)
		return
	case self:
		return
	case c.GetHeader(forwardedByHeader) != "":
		// One hop only: the sender thought we own EVAL, we think someone else does. Ownership is
		// moving; applying here would split the shard.
		f.unavailable(c, "eval shard is moving between instances",
			fmt.Errorf("forwarded by %s, owner is %s", c.GetHeader(forwardedByHeader), url))
		return
	}

	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			abort(c, http.StatusRequestEntityTooLarge, fmt.Sprintf("request body is larger than %d bytes", tooLarge.Limit))
			return
		}
		abort(c, http.StatusBadRequest, "reading the body failed: "+err.Error())
		return
	}

	status, header, respBody, err := f.forward(c, url, body)
	if err != nil {
		f.unavailable(c, "eval shard owner is unavailable", err)
		return
	}
	dst := c.Writer.Header()
	for k, v := range header {
		dst[k] = v
	}
	c.Status(status)
	_, _ = c.Writer.Write(respBody)
	c.Abort()
}

// forward sends body to the owner and reads its whole response, so a failure part way never
// reaches the client as a partial answer.
func (f *evalForwarder) forward(c *gin.Context, base string, body []byte) (int, http.Header, []byte, error) {
	target := strings.TrimRight(base, "/") + c.Request.URL.RequestURI()
	req, err := http.NewRequestWithContext(c.Request.Context(), c.Request.Method, target, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, fmt.Errorf("build request to %s: %w", target, err)
	}
	req.Header = c.Request.Header.Clone()
	removeHopHeaders(req.Header)
	// The owner logs under the same id this instance answers with.
	req.Header.Set(requestIDHeader, RequestID(c.Request.Context()))
	req.Header.Set(forwardedByHeader, f.instance)

	resp, err := f.client.Do(req)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("forward to %s: %w", target, err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("read response from %s: %w", target, err)
	}
	header := resp.Header.Clone()
	removeHopHeaders(header)
	header.Del("Content-Length")
	return resp.StatusCode, header, respBody, nil
}

func (f *evalForwarder) unavailable(c *gin.Context, msg string, err error) {
	f.logger.WarnContext(c, "eval forwarding failed", "err", err)
	c.Header("Retry-After", retryAfter)
	abort(c, http.StatusServiceUnavailable, msg)
}

func removeHopHeaders(h http.Header) {
	for _, k := range h["Connection"] {
		for name := range strings.SplitSeq(k, ",") {
			h.Del(strings.TrimSpace(name))
		}
	}
	for _, k := range hopHeaders {
		h.Del(k)
	}
}

// evalRouter registers the generated routes and puts the forwarder in front of POST /eval/ticks
// only, after the global middleware (so the body limit and request id apply).
type evalRouter struct {
	gin.IRouter
	forward gin.HandlerFunc
}

func (r evalRouter) POST(path string, handlers ...gin.HandlerFunc) gin.IRoutes {
	if path == evalTicksPath {
		handlers = append([]gin.HandlerFunc{r.forward}, handlers...)
	}
	return r.IRouter.POST(path, handlers...)
}

// directTransport is the default transport without an HTTP proxy: the owner is another pod on the
// cluster network, and an HTTP(S)_PROXY from the environment must not carry engine-to-engine traffic.
func directTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	return t
}
