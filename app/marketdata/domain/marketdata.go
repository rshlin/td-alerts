// Package domain holds the vocabulary of the market data module: what is asked of Twelve Data, how
// urgent it is, what comes back, and the kinds of failure. It does no I/O.
package domain

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"td-alerts/app/platform/apperr"
)

// Priority orders requests that wait for credits. A smaller value goes first.
type Priority int

// The priorities, highest first: backtest > warm-up > daily > news.
const (
	Backtest Priority = iota
	Warmup
	Daily
	News
)

// String names the priority for logs.
func (p Priority) String() string {
	switch p {
	case Backtest:
		return "backtest"
	case Warmup:
		return "warmup"
	case Daily:
		return "daily"
	case News:
		return "news"
	}
	return fmt.Sprintf("priority(%d)", int(p))
}

// Background reports whether the priority leaves a reserve of credits to the foreground
// (backtest and warm-up): the daily and news workers can wait, a user request cannot.
func (p Priority) Background() bool { return p >= Daily }

// Request is one call of a Twelve Data endpoint. Params are the query parameters without the key.
type Request struct {
	Endpoint string
	Params   map[string]string
	Priority Priority
}

// Key identifies the call for coalescing and for the "no data" cache. The priority is not part of it:
// two callers asking the same thing share one call.
func (r Request) Key() string {
	names := make([]string, 0, len(r.Params))
	for k := range r.Params {
		names = append(names, k)
	}
	sort.Strings(names)
	var b strings.Builder
	b.WriteString(r.Endpoint)
	for _, k := range names {
		b.WriteByte('\x00')
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(r.Params[k])
	}
	return b.String()
}

// Credits are the budget headers of a response. A negative value means the header was absent.
type Credits struct {
	Used int // api-credits-used: credits spent in the current minute
	Left int // api-credits-left: credits that remain in the current minute
}

// NoCredits is Credits without any header.
var NoCredits = Credits{Used: -1, Left: -1}

// Response is a successful answer. The body is the JSON as the API sent it.
type Response struct {
	Body    []byte
	Credits Credits
	// Sent is when the request that got this answer went out, after any wait for credits; callers
	// that joined an identical call in flight get the time of that call.
	Sent time.Time
}

// Reason says why a call failed, finer than an apperr kind: callers branch on it (cache, retry, pause).
// AppKind maps it to the kind the web layer understands.
type Reason uint8

// The kinds of failure.
const (
	// ReasonNoData: the API says there is nothing here (unknown symbol, a plan without the endpoint).
	// The answer is cached for a day.
	ReasonNoData Reason = iota + 1
	// ReasonUnauthorized: the key is missing or wrong (401). Never cached.
	ReasonUnauthorized
	// ReasonInvalid: the request itself is wrong (400 and the other 4xx).
	ReasonInvalid
	// ReasonRateLimited: the minute is out of credits (429).
	ReasonRateLimited
	// ReasonUnavailable: network error or 5xx; worth a retry.
	ReasonUnavailable
)

// AppKind is the apperr kind of the reason. An unknown symbol is not found; a bad request is invalid;
// everything else (our key, the API's limits, the network) is a dependency that is unavailable.
func (r Reason) AppKind() apperr.Kind {
	switch r {
	case ReasonNoData:
		return apperr.NotFound
	case ReasonInvalid:
		return apperr.Invalid
	}
	return apperr.Unavailable
}

// Error is a failure of a call. Test for a reason with errors.Is(err, domain.ErrNoData) and for a kind
// with errors.Is(err, apperr.NotFound); apperr.KindOf finds the kind through Unwrap, so a controller
// can return the error as it is. A rejected key (401) is deliberately Unavailable, not a client error:
// the caller did nothing wrong, our configuration did.
type Error struct {
	Reason  Reason
	Status  int // HTTP status or the code in an error body; 0 for a network error
	Message string
	Credits Credits // the budget headers that came with the failure, NoCredits if none
	Err     error   // the cause of a network failure
}

// Sentinels for errors.Is.
var (
	ErrNoData       = &Error{Reason: ReasonNoData}
	ErrUnauthorized = &Error{Reason: ReasonUnauthorized}
	ErrInvalid      = &Error{Reason: ReasonInvalid}
	ErrRateLimited  = &Error{Reason: ReasonRateLimited}
	ErrUnavailable  = &Error{Reason: ReasonUnavailable}
)

// Error implements error.
func (e *Error) Error() string {
	names := map[Reason]string{
		ReasonNoData:       "no data",
		ReasonUnauthorized: "unauthorized",
		ReasonInvalid:      "invalid request",
		ReasonRateLimited:  "rate limited",
		ReasonUnavailable:  "unavailable",
	}
	s := "twelvedata: " + names[e.Reason]
	if e.Status != 0 {
		s += fmt.Sprintf(" (%d)", e.Status)
	}
	if e.Message != "" {
		s += ": " + e.Message
	}
	if e.Err != nil {
		s += ": " + e.Err.Error()
	}
	return s
}

// Unwrap exposes the cause of a network failure and an apperr error of the reason's kind, so
// apperr.KindOf and errors.As see the kind without the caller wrapping anything.
func (e *Error) Unwrap() []error {
	kind := apperr.New(e.Reason.AppKind(), e.Error())
	if e.Err == nil {
		return []error{kind}
	}
	return []error{e.Err, kind}
}

// Is matches the sentinels by reason and apperr kinds by AppKind.
func (e *Error) Is(target error) bool {
	if k, ok := target.(apperr.Kind); ok {
		return k == e.Reason.AppKind()
	}
	t, ok := target.(*Error)
	return ok && t.Reason == e.Reason && t.Status == 0 && t.Message == "" && t.Err == nil
}

// ReasonOf returns the reason of err, or 0 when err is not an *Error.
func ReasonOf(err error) Reason {
	var e *Error
	if errors.As(err, &e) {
		return e.Reason
	}
	return 0
}
