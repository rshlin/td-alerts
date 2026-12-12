package tdload

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// evalDriver posts batches of EVAL: ticks: one tick per symbol per batch, the event time advancing by
// step per batch, so 1min candles close every minute/step batches.
type evalDriver struct {
	client  *http.Client
	url     string
	symbols []string
	every   time.Duration // between batches
	step    time.Duration // event time per batch

	mu       sync.Mutex
	latency  []time.Duration // POST to 200 (validated, evaluated, committed)
	ticks    int
	failures int
	lastErr  string
}

func (d *evalDriver) run(ctx context.Context) {
	rng := rand.New(rand.NewPCG(11, 13))
	prices := make([]float64, len(d.symbols))
	for i := range prices {
		prices[i] = 50 + float64(i)
	}
	ts := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	tick := time.NewTicker(d.every)
	defer tick.Stop()
	var buf bytes.Buffer
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		ts = ts.Add(d.step)
		buf.Reset()
		buf.WriteString(`{"ticks":[`)
		stamp := ts.Format(time.RFC3339Nano)
		for i, sym := range d.symbols {
			prices[i] *= 1 + rng.NormFloat64()*0.003
			if i > 0 {
				buf.WriteByte(',')
			}
			fmt.Fprintf(&buf, `{"symbol":%q,"price":%s,"timestamp":%q}`, sym, strconv.FormatFloat(prices[i], 'f', 4, 64), stamp)
		}
		buf.WriteString(`]}`)
		start := time.Now()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.url, bytes.NewReader(buf.Bytes()))
		if err != nil {
			d.fail(err.Error())
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := d.client.Do(req)
		if err != nil {
			if ctx.Err() == nil {
				d.fail(err.Error())
			}
			continue
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		took := time.Since(start)
		if resp.StatusCode != http.StatusOK {
			d.fail(fmt.Sprintf("%s: %s", resp.Status, body))
			continue
		}
		d.mu.Lock()
		d.latency = append(d.latency, took)
		d.ticks += len(d.symbols)
		d.mu.Unlock()
	}
}

func (d *evalDriver) fail(msg string) {
	d.mu.Lock()
	d.failures++
	d.lastErr = msg
	d.mu.Unlock()
}

// snapshot returns the ticks accepted so far.
func (d *evalDriver) accepted() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.ticks
}
