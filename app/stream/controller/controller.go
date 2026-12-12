// Package controller serves the stream operations of the API: eval ticks.
package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"td-alerts/app/api"
	"td-alerts/app/platform/apperr"
	"td-alerts/app/stream/domain"
)

// evalPrefix marks the symbols that exist only for this endpoint.
const evalPrefix = "EVAL:"

const priceMsg = "price must be a positive finite number"

// Ingest applies a batch of ticks all or nothing and saves its alerts before it returns. It reports
// out-of-order ticks as an apperr.Invalid error that names the tick index.
type Ingest interface {
	Ingest(ctx context.Context, ticks []domain.Tick) (accepted int, err error)
}

// Controller implements the stream part of api.StrictServerInterface.
type Controller struct {
	ingest Ingest
	now    func() time.Time
}

// New returns the stream controller; now stamps ReceivedAt (nil: time.Now).
func New(ingest Ingest, now func() time.Time) *Controller {
	if now == nil {
		now = time.Now
	}
	return &Controller{ingest: ingest, now: now}
}

// wireTick is one tick as it arrives; pointers tell a missing field from a zero one.
type wireTick struct {
	Symbol    *string  `json:"symbol"`
	Price     *float64 `json:"price"`
	Timestamp *string  `json:"timestamp"`
}

// EvalTicks handles POST /eval/ticks.
func (c *Controller) EvalTicks(ctx context.Context, req api.EvalTicksRequestObject) (api.EvalTicksResponseObject, error) {
	if req.Body == nil || len(req.Body.Ticks) == 0 {
		return nil, apperr.New(apperr.Invalid, "ticks is required and must not be empty")
	}
	received := c.now()
	ticks := make([]domain.Tick, len(req.Body.Ticks))
	for i, raw := range req.Body.Ticks {
		t, err := parseTick(raw)
		if err != nil {
			return nil, apperr.Errorf(apperr.Invalid, "ticks[%d]: %s", i, err)
		}
		t.ReceivedAt = received
		ticks[i] = t
	}
	n, err := c.ingest.Ingest(ctx, ticks)
	if err != nil {
		return nil, err
	}
	return api.EvalTicks200JSONResponse{Accepted: n}, nil
}

func parseTick(raw json.RawMessage) (domain.Tick, error) {
	var w wireTick
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&w); err != nil {
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) && typeErr.Field != "" {
			switch {
			case typeErr.Field == "price" && strings.HasPrefix(typeErr.Value, "number"):
				// A number that float64 cannot hold, such as 1e999.
				return domain.Tick{}, errors.New(priceMsg)
			case typeErr.Field == "price":
				return domain.Tick{}, errors.New("price must be a number")
			default:
				return domain.Tick{}, fmt.Errorf("%s must be a string", typeErr.Field)
			}
		}
		return domain.Tick{}, fmt.Errorf("must be an object with symbol, price and timestamp: %w", err)
	}
	switch {
	case w.Symbol == nil || *w.Symbol == "":
		return domain.Tick{}, fmt.Errorf("symbol is required")
	case !strings.HasPrefix(*w.Symbol, evalPrefix) || len(*w.Symbol) == len(evalPrefix):
		return domain.Tick{}, fmt.Errorf("symbol %q must start with %s and name a series", *w.Symbol, evalPrefix)
	case w.Price == nil:
		return domain.Tick{}, fmt.Errorf("price is required")
	case math.IsNaN(*w.Price) || math.IsInf(*w.Price, 0) || *w.Price <= 0:
		return domain.Tick{}, errors.New(priceMsg)
	case w.Timestamp == nil || *w.Timestamp == "":
		return domain.Tick{}, fmt.Errorf("timestamp is required")
	}
	ts, err := time.Parse(time.RFC3339Nano, *w.Timestamp)
	if err != nil {
		return domain.Tick{}, fmt.Errorf("timestamp %q is not RFC 3339", *w.Timestamp)
	}
	return domain.Tick{Symbol: *w.Symbol, Price: *w.Price, TS: ts.UTC()}, nil
}
