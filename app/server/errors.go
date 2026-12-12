package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"runtime/debug"

	"github.com/gin-gonic/gin"

	"td-alerts/app/api"
	"td-alerts/app/platform/apperr"
)

const internalError = "internal error"

func abort(c *gin.Context, status int, msg string) {
	c.AbortWithStatusJSON(status, api.Error{Error: msg})
}

// recovery turns a panic into a logged 500 with a JSON body.
func recovery(logger *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if v == http.ErrAbortHandler {
				panic(v)
			}
			logger.ErrorContext(c, "panic serving request",
				"method", c.Request.Method, "path", c.Request.URL.Path,
				"panic", fmt.Sprint(v), "stack", string(debug.Stack()))
			if c.Writer.Written() {
				c.Abort()
				return
			}
			abort(c, http.StatusInternalServerError, internalError)
		}()
		c.Next()
	}
}

// unescapePathParams decodes path parameters once, as a path: %2F becomes /, + stays +. gin
// matched on the raw path only when the URL has one; otherwise the parameters are decoded already.
func unescapePathParams(c *gin.Context) {
	if c.Request.URL.RawPath == "" {
		c.Next()
		return
	}
	for i, p := range c.Params {
		v, err := url.PathUnescape(p.Value)
		if err != nil {
			abort(c, http.StatusBadRequest, fmt.Sprintf("path parameter %s: %v", p.Key, err))
			return
		}
		c.Params[i].Value = v
	}
	c.Next()
}

// limitBody caps the request body; reading past the limit fails with *http.MaxBytesError.
func limitBody(limit int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
		c.Next()
	}
}

func noRoute(c *gin.Context) {
	abort(c, http.StatusNotFound, fmt.Sprintf("no route for %s %s", c.Request.Method, c.Request.URL.Path))
}

func noMethod(c *gin.Context) {
	abort(c, http.StatusMethodNotAllowed, fmt.Sprintf("method %s is not allowed on %s", c.Request.Method, c.Request.URL.Path))
}

// paramError handles path and query parameters that fail to bind.
func paramError(c *gin.Context, err error, status int) {
	abort(c, status, err.Error())
}

// requestError handles a body that cannot be read or decoded.
func requestError(c *gin.Context, err error) {
	var tooLarge *http.MaxBytesError
	var syntax *json.SyntaxError
	var typ *json.UnmarshalTypeError
	switch {
	case errors.As(err, &tooLarge):
		abort(c, http.StatusRequestEntityTooLarge, fmt.Sprintf("request body is larger than %d bytes", tooLarge.Limit))
	case errors.As(err, &syntax):
		abort(c, http.StatusBadRequest, fmt.Sprintf("body is not valid JSON: %s at byte %d", syntax, syntax.Offset))
	case errors.As(err, &typ) && typ.Field != "":
		abort(c, http.StatusBadRequest, fmt.Sprintf("%s: must be %s, got JSON %s", typ.Field, jsonType(typ.Type.Kind()), typ.Value))
	default:
		abort(c, http.StatusBadRequest, "body is not valid JSON: "+err.Error())
	}
}

// jsonType names a Go kind the way a JSON client thinks of it.
func jsonType(k reflect.Kind) string {
	switch k {
	case reflect.String:
		return "a string"
	case reflect.Bool:
		return "a boolean"
	case reflect.Slice, reflect.Array:
		return "an array"
	case reflect.Map, reflect.Struct:
		return "an object"
	default:
		return "a number"
	}
}

// handlerError maps an error returned by a controller to a status by its kind only.
func handlerError(logger *slog.Logger) func(*gin.Context, error) {
	return func(c *gin.Context, err error) {
		switch kind, _ := apperr.KindOf(err); kind {
		case apperr.Invalid:
			abort(c, http.StatusBadRequest, err.Error())
		case apperr.NotFound:
			abort(c, http.StatusNotFound, err.Error())
		case apperr.Unavailable:
			logger.WarnContext(c, "dependency unavailable", "path", c.Request.URL.Path, "err", err)
			abort(c, http.StatusServiceUnavailable, err.Error())
		default:
			logger.ErrorContext(c, "request failed", "path", c.Request.URL.Path, "err", err)
			abort(c, http.StatusInternalServerError, internalError)
		}
	}
}

// responseError handles a response that cannot be written.
func responseError(logger *slog.Logger) func(*gin.Context, error) {
	return func(c *gin.Context, err error) {
		logger.ErrorContext(c, "writing response failed", "path", c.Request.URL.Path, "err", err)
		if !c.Writer.Written() {
			abort(c, http.StatusInternalServerError, internalError)
		}
	}
}
