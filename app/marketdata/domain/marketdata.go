// Package domain holds the vocabulary of the market data module: what is asked of Twelve Data, how
// urgent it is, what comes back, and the kinds of failure. It does no I/O.
package domain

import (
	"errors"
	"fmt"
	"sort"
	"strings"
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
}

// Kind classifies a failure.
type Kind uint8

// The kinds of failure.
const (
	// KindNoData: the API says there is nothing here (unknown symbol, a plan without the endpoint).
	// The answer is cached for a day.
	KindNoData Kind = iota + 1
	// KindUnauthorized: the key is missing or wrong (401). Never cached.
	KindUnauthorized
	// KindInvalid: the request itself is wrong (400 and the other 4xx).
	KindInvalid
	// KindRateLimited: the minute is out of credits (429).
	KindRateLimited
	// KindUnavailable: network error or 5xx; worth a retry.
	KindUnavailable
)

// Error is a failure of a call. Test for a kind with errors.Is(err, domain.ErrNoData).
type Error struct {
	Kind    Kind
	Status  int // HTTP status or the code in an error body; 0 for a network error
	Message string
	Credits Credits // the budget headers that came with the failure, NoCredits if none
	Err     error   // the cause of a network failure
}

// Sentinels for errors.Is.
var (
	ErrNoData       = &Error{Kind: KindNoData}
	ErrUnauthorized = &Error{Kind: KindUnauthorized}
	ErrInvalid      = &Error{Kind: KindInvalid}
	ErrRateLimited  = &Error{Kind: KindRateLimited}
	ErrUnavailable  = &Error{Kind: KindUnavailable}
)

// Error implements error.
func (e *Error) Error() string {
	names := map[Kind]string{
		KindNoData:       "no data",
		KindUnauthorized: "unauthorized",
		KindInvalid:      "invalid request",
		KindRateLimited:  "rate limited",
		KindUnavailable:  "unavailable",
	}
	s := "twelvedata: " + names[e.Kind]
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

// Unwrap exposes the cause of a network failure.
func (e *Error) Unwrap() error { return e.Err }

// Is matches the sentinels by kind.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Kind == e.Kind && t.Status == 0 && t.Message == "" && t.Err == nil
}

// KindOf returns the kind of err, or 0 when err is not an *Error.
func KindOf(err error) Kind {
	var e *Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return 0
}
