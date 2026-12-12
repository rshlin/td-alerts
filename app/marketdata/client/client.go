// Package client is the HTTP adapter for the Twelve Data REST API. It makes one call per Fetch: no
// retries, no waiting for credits; the service above it owns both.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"td-alerts/app/indicator"
	"td-alerts/app/marketdata/domain"
	"td-alerts/app/platform/secret"
)

// maxBody caps a response. The biggest answer, a 5000-row daily series, is about a megabyte.
const maxBody = 32 << 20

// DefaultBaseURL is the real Twelve Data API.
const DefaultBaseURL = "https://api.twelvedata.com"

// Config configures a Client. The env tags are read under the TWELVEDATA_ prefix.
type Config struct {
	// BaseURL is TWELVEDATA_REST_URL; point it at the stub in development.
	BaseURL string `env:"REST_URL" envDefault:"https://api.twelvedata.com"`
	// APIKey is TWELVEDATA_API_KEY, sent as "Authorization: apikey <key>".
	APIKey secret.Secret `env:"API_KEY,required"`
	// Timeout bounds one call.
	Timeout time.Duration `env:"HTTP_TIMEOUT" envDefault:"20s"`
}

// Validate returns every problem of the configuration.
func (c Config) Validate() error {
	var errs []error
	u, err := url.Parse(c.BaseURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		errs = append(errs, fmt.Errorf("TWELVEDATA_REST_URL %q is not an absolute URL", c.BaseURL))
	}
	if strings.TrimSpace(c.APIKey.Reveal()) == "" {
		errs = append(errs, errors.New("TWELVEDATA_API_KEY is empty"))
	}
	if c.Timeout <= 0 {
		errs = append(errs, errors.New("TWELVEDATA_HTTP_TIMEOUT must be positive"))
	}
	return errors.Join(errs...)
}

// Client calls Twelve Data over HTTP.
type Client struct {
	base    string
	key     secret.Secret
	http    *http.Client
	utcOnly func(endpoint string) bool
}

// New builds a Client. A nil httpClient means a client with the configured timeout.
func New(cfg Config, httpClient *http.Client) (*Client, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	cat, err := indicator.LoadCatalog()
	if err != nil {
		return nil, fmt.Errorf("load indicator catalog: %w", err)
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: cfg.Timeout}
	}
	return &Client{
		base: strings.TrimRight(cfg.BaseURL, "/"),
		key:  cfg.APIKey,
		http: httpClient,
		utcOnly: func(endpoint string) bool {
			if endpoint == "time_series" || endpoint == "press_releases" {
				return true
			}
			_, ok := cat.Lookup(endpoint)
			return ok
		},
	}, nil
}

// Fetch makes one call. Every time series, indicator and press release request goes out with
// timezone=UTC, whatever the caller put there: without it the API answers in the exchange time.
//
// A failure is a *domain.Error. It carries the credit headers of the answer when there were any,
// so the caller can account for a 429 as well.
func (c *Client) Fetch(ctx context.Context, req domain.Request) (domain.Response, error) {
	q := url.Values{}
	for k, v := range req.Params {
		q.Set(k, v)
	}
	endpoint := strings.Trim(req.Endpoint, "/")
	if c.utcOnly(endpoint) {
		q.Set("timezone", "UTC")
	}
	u := c.base + "/" + endpoint + "?" + q.Encode()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return domain.Response{}, &domain.Error{Reason: domain.ReasonInvalid, Credits: domain.NoCredits, Err: err}
	}
	httpReq.Header.Set("Authorization", "apikey "+c.key.Reveal())
	httpReq.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(httpReq)
	if err != nil {
		return domain.Response{}, &domain.Error{Reason: domain.ReasonUnavailable, Credits: domain.NoCredits, Err: stripURL(err)}
	}
	defer func() { _ = resp.Body.Close() }()
	credits := domain.Credits{Used: header(resp, "api-credits-used"), Left: header(resp, "api-credits-left")}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return domain.Response{}, &domain.Error{Reason: domain.ReasonUnavailable, Status: resp.StatusCode, Credits: credits, Err: stripURL(err)}
	}

	if len(body) > maxBody {
		return domain.Response{}, &domain.Error{Reason: domain.ReasonUnavailable, Status: resp.StatusCode, Message: "response is larger than the limit", Credits: credits}
	}
	code, msg := resp.StatusCode, ""
	if apiErr, ok := errorBody(body); ok {
		// The API answers HTTP 200 with an error body; the code inside is the real status.
		code, msg = apiErr.Code, apiErr.Message
	} else if code >= 400 {
		msg = strings.TrimSpace(string(body[:min(len(body), 200)]))
	}
	if code < 400 {
		return domain.Response{Body: body, Credits: credits}, nil
	}
	return domain.Response{}, &domain.Error{Reason: reasonOf(code), Status: code, Message: msg, Credits: credits}
}

// reasonOf maps a status code, or the code of an error body, to a kind.
func reasonOf(code int) domain.Reason {
	switch {
	case code == http.StatusUnauthorized:
		return domain.ReasonUnauthorized
	case code == http.StatusForbidden, code == http.StatusNotFound:
		return domain.ReasonNoData
	case code == http.StatusTooManyRequests:
		return domain.ReasonRateLimited
	case code >= 500:
		return domain.ReasonUnavailable
	default:
		return domain.ReasonInvalid
	}
}

type apiError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Status  string `json:"status"`
}

// errorBody reports whether body is the API's error shape: {"code":..,"message":..,"status":"error"}.
func errorBody(body []byte) (apiError, bool) {
	body = bytes.TrimLeft(body, " \t\r\n")
	if len(body) == 0 || body[0] != '{' {
		return apiError{}, false
	}
	var e apiError
	if err := json.Unmarshal(body, &e); err != nil || e.Status != "error" {
		return apiError{}, false
	}
	if e.Code < 400 {
		e.Code = http.StatusBadRequest // an error body with a missing or odd code is still an error
	}
	return e, true
}

// header parses a numeric header, -1 when it is absent or not a number.
func header(resp *http.Response, name string) int {
	n, err := strconv.Atoi(resp.Header.Get(name))
	if err != nil || n < 0 {
		return -1
	}
	return n
}

// stripURL drops the request URL from a transport error, so that logs carry only the cause.
func stripURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}
