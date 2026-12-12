package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"strconv"
	"time"

	"td-alerts/app/indicator"
	"td-alerts/app/marketdata/domain"
)

// table is a parsed daily answer of /time_series or of an indicator endpoint: one row per date, oldest
// first, a column per numeric output.
type table struct {
	meta  tableMeta
	dates []time.Time // UTC midnight of each row's date
	cols  map[string][]float64
	// first is the first output key of the newest row, in the answer's document order ("" when
	// there are no rows): the line an indicator without `output` reads.
	first string
}

type tableMeta struct {
	Type             string `json:"type"`
	ExchangeTimezone string `json:"exchange_timezone"`
}

// col returns the value of column name in row i; false when the API gave no number there.
func (t table) col(name string, i int) (float64, bool) {
	c, ok := t.cols[name]
	if !ok || math.IsNaN(c[i]) {
		return 0, false
	}
	return c[i], true
}

// parseTable reads a daily answer; its rows come newest first.
func parseTable(body []byte) (table, error) {
	var doc struct {
		Meta   tableMeta        `json:"meta"`
		Values []map[string]any `json:"values"`
	}
	if err := decodeJSON(body, &doc); err != nil {
		return table{}, fmt.Errorf("daily answer: %w", err)
	}
	n := len(doc.Values)
	t := table{meta: doc.Meta, dates: make([]time.Time, n), cols: map[string][]float64{}}
	if n > 0 {
		first, err := firstOutput(body)
		if err != nil {
			return table{}, fmt.Errorf("daily answer: %w", err)
		}
		t.first = first
	}
	for k, row := range doc.Values {
		i := n - 1 - k
		raw, _ := row["datetime"].(string)
		if len(raw) < len(time.DateOnly) {
			return table{}, fmt.Errorf("daily answer: bad datetime %q", raw)
		}
		date, err := time.Parse(time.DateOnly, raw[:len(time.DateOnly)])
		if err != nil {
			return table{}, fmt.Errorf("daily answer: %w", err)
		}
		t.dates[i] = date
		for name, v := range row {
			if name == "datetime" {
				continue
			}
			c, ok := t.cols[name]
			if !ok {
				c = make([]float64, n)
				for j := range c {
					c[j] = math.NaN()
				}
				t.cols[name] = c
			}
			if f, ok := number(v); ok {
				c[i] = f
			}
		}
	}
	return t, nil
}

// tableEntry is a cached daily answer.
type tableEntry struct {
	t       table
	size    int       // the outputsize it was fetched with
	expires time.Time // refetch from then on
	target  time.Time // the bar date expected when it was fetched
	tries   int       // short-cache refetches spent on target
}

// maxOutputsize is the most rows the API returns in one call.
const maxOutputsize = indicator.MaxBars

// dailyTable returns the daily answer of endpoint for symbol with at least size rows (or every row the
// API has), from the cache when it is still good. A cached answer whose newest date is before newest (a
// later series has a candle it lacks) is not good. A symbol the API has no data for gives an empty table.
func (d *Daily) dailyTable(ctx context.Context, prio domain.Priority, symbol, endpoint string, params map[string]string, size int, newest time.Time) (table, error) {
	p := make(map[string]string, len(params)+3)
	maps.Copy(p, params)
	p["symbol"], p["interval"] = symbol, dailyInterval
	key := domain.Request{Endpoint: endpoint, Params: p}.Key()

	d.mu.Lock()
	prev, cached := d.tables[key]
	d.mu.Unlock()
	if cached && prev.size >= size && d.now().Before(prev.expires) && !prev.t.olderThan(newest) {
		return prev.t, nil
	}

	p["outputsize"] = strconv.Itoa(size)
	resp, err := d.md.Get(ctx, domain.Request{Endpoint: endpoint, Params: p, Priority: prio})
	if errors.Is(err, domain.ErrNoData) {
		return table{}, nil // 2c remembers "no data" for a day
	}
	if err != nil {
		return table{}, err
	}
	t, err := parseTable(resp.Body)
	if err != nil {
		return table{}, fmt.Errorf("%s %s: %w", endpoint, symbol, err)
	}

	e := tableEntry{t: t, size: size}
	d.expire(&e, prev, cached, sessionOf(symbol, t.meta.ExchangeTimezone), d.now())
	d.mu.Lock()
	d.tables[key] = e
	sweep(d.tables, &d.sweepTables, d.now(), func(e tableEntry) time.Time { return e.expires })
	d.mu.Unlock()
	return t, nil
}

// expire sets how long a fresh answer is good for. An answer with the expected latest closed bar, fetched
// after the bar settled, lasts until the next close. Otherwise (bar missing, or just closed and still
// liable to change) it lasts the short cache, at most ShortRetries times for the same expected bar, and
// then Recheck: on an exchange holiday the expected bar never comes.
func (d *Daily) expire(e *tableEntry, prev tableEntry, cached bool, s session, now time.Time) {
	e.target = s.expected(now)
	next := s.nextClose(e.target)
	latest, ok := latestClosed(e.t, s, now)
	if ok && !latest.Before(e.target) && now.Sub(s.closeOf(e.target)) >= d.cfg.Settle {
		e.expires = next
		return
	}
	if cached && prev.target.Equal(e.target) {
		e.tries = prev.tries
	}
	if e.tries < d.cfg.ShortRetries {
		e.tries++
		e.expires = minTime(now.Add(d.cfg.ShortCache), next)
		return
	}
	e.expires = minTime(now.Add(d.cfg.Recheck), next)
}

// latestClosed is the date of the newest closed row.
func latestClosed(t table, s session, now time.Time) (time.Time, bool) {
	for i := len(t.dates) - 1; i >= 0; i-- {
		if s.closed(t.dates[i], now) {
			return t.dates[i], true
		}
	}
	return time.Time{}, false
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// sweepFloor is the cache size below which expired entries are not swept.
const sweepFloor = 1024

// sweep drops expired entries once the map has doubled since the last sweep, so a cache keyed by
// user-given symbols stays bounded by what is live.
func sweep[E any](m map[string]E, next *int, now time.Time, expires func(E) time.Time) {
	if len(m) < max(*next, sweepFloor) {
		return
	}
	for k, e := range m {
		if !now.Before(expires(e)) {
			delete(m, k)
		}
	}
	*next = 2 * len(m)
}

// firstOutput returns the first key of the first row of "values" other than datetime, in document
// order; a Go map would lose it.
func firstOutput(body []byte) (string, error) {
	var doc struct {
		Values []json.RawMessage `json:"values"`
	}
	if err := json.Unmarshal(body, &doc); err != nil || len(doc.Values) == 0 {
		return "", err
	}
	dec := json.NewDecoder(bytes.NewReader(doc.Values[0]))
	if _, err := dec.Token(); err != nil { // {
		return "", err
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return "", err
		}
		key, _ := tok.(string)
		if key != "datetime" {
			return key, nil
		}
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return "", err
		}
	}
	return "", nil
}

// olderThan reports whether the table's newest date is before date. An empty table (the answer has no
// rows; its expiry governs the refetch) is never older, nor is any table than the zero date.
func (t table) olderThan(date time.Time) bool {
	return len(t.dates) > 0 && t.dates[len(t.dates)-1].Before(date)
}
