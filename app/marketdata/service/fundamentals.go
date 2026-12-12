package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"td-alerts/app/condition"
	"td-alerts/app/marketdata/domain"
)

// fundamentalsEntry is a cached fundamentals answer, decoded.
type fundamentalsEntry struct {
	doc     any
	expires time.Time
}

// field returns the value of a field for symbol. instrumentType is meta.type of the symbol's daily series
// ("" if unknown): the README says an ETF has no earnings, so earnings of an ETF are absent whatever the
// API returns. A path that is missing or not a number, 403 and 404 are absent; another failure is an error.
func (d *Daily) field(ctx context.Context, prio domain.Priority, symbol, field, instrumentType string) (condition.Value, error) {
	endpoint, path, ok := fieldPath(field)
	if !ok || endpoint == "earnings" && strings.EqualFold(instrumentType, "ETF") {
		return condition.None(), nil
	}
	doc, err := d.fundamentals(ctx, prio, symbol, endpoint)
	if errors.Is(err, domain.ErrNoData) {
		return condition.None(), nil
	}
	if err != nil {
		return condition.Value{}, err
	}
	if v, ok := resolveField(doc, endpoint, path); ok {
		return condition.Of(v), nil
	}
	return condition.None(), nil
}

// fundamentals returns the decoded answer of endpoint for symbol, cached for FundamentalsTTL. "No data"
// is not cached here: 2c's service remembers it for a day and answers it without a call.
func (d *Daily) fundamentals(ctx context.Context, prio domain.Priority, symbol, endpoint string) (any, error) {
	req := domain.Request{Endpoint: endpoint, Params: map[string]string{"symbol": symbol}, Priority: prio}
	key := req.Key()
	d.mu.Lock()
	e, ok := d.funds[key]
	d.mu.Unlock()
	if ok && d.now().Before(e.expires) {
		return e.doc, nil
	}
	resp, err := d.md.Get(ctx, req)
	if err != nil {
		return nil, err
	}
	var doc any
	if err := decodeJSON(resp.Body, &doc); err != nil {
		return nil, fmt.Errorf("%s %s: %w", endpoint, symbol, err)
	}
	d.mu.Lock()
	d.funds[key] = fundamentalsEntry{doc: doc, expires: d.now().Add(d.cfg.FundamentalsTTL)}
	sweep(d.funds, &d.sweepFunds, d.now(), func(e fundamentalsEntry) time.Time { return e.expires })
	d.mu.Unlock()
	return doc, nil
}
