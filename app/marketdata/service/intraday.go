package service

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"td-alerts/app/indicator"
	"td-alerts/app/marketdata/domain"
)

// IntradayBars is a /time_series answer for the stream's warm-up.
type IntradayBars struct {
	// Bars are oldest first, as the API has them, including the bar still open.
	Bars []indicator.Bar
	// Sent is when the request went out (after its wait for credits).
	Sent time.Time
}

// Intraday fetches the newest size bars of symbol at interval (1min, 5min or 1h) from /time_series at
// warm-up priority, in UTC (the client adds timezone=UTC). size is capped at what the API returns in one
// call. A symbol the API has no data for gives no bars and a successful answer: its history is empty.
func (s *Service) Intraday(ctx context.Context, symbol, interval string, size int) (IntradayBars, error) {
	size = min(max(size, 1), maxOutputsize)
	req := domain.Request{Endpoint: "time_series", Priority: domain.Warmup, Params: map[string]string{
		"symbol": symbol, "interval": interval, "outputsize": strconv.Itoa(size),
	}}
	resp, err := s.Get(ctx, req)
	if errors.Is(err, domain.ErrNoData) {
		return IntradayBars{Sent: s.now()}, nil
	}
	if err != nil {
		return IntradayBars{}, err
	}
	bars, err := parseIntraday(resp.Body)
	if err != nil {
		return IntradayBars{}, fmt.Errorf("time_series %s %s: %w", symbol, interval, err)
	}
	return IntradayBars{Bars: bars, Sent: resp.Sent}, nil
}

// intradayLayout is the datetime of an intraday row.
const intradayLayout = time.DateTime

// parseIntraday reads the rows of an intraday answer, which come newest first.
func parseIntraday(body []byte) ([]indicator.Bar, error) {
	var doc struct {
		Values []struct {
			Datetime string `json:"datetime"`
			Open     string `json:"open"`
			High     string `json:"high"`
			Low      string `json:"low"`
			Close    string `json:"close"`
		} `json:"values"`
	}
	if err := decodeJSON(body, &doc); err != nil {
		return nil, err
	}
	bars := make([]indicator.Bar, len(doc.Values))
	for k, row := range doc.Values {
		start, err := time.Parse(intradayLayout, row.Datetime)
		if err != nil {
			return nil, fmt.Errorf("bad datetime %q", row.Datetime)
		}
		var ohlc [4]float64
		for i, raw := range []string{row.Open, row.High, row.Low, row.Close} {
			if ohlc[i], err = strconv.ParseFloat(raw, 64); err != nil {
				return nil, fmt.Errorf("bad price %q at %s", raw, row.Datetime)
			}
		}
		bars[len(bars)-1-k] = indicator.Bar{Start: start.UTC(), Open: ohlc[0], High: ohlc[1], Low: ohlc[2], Close: ohlc[3]}
	}
	for i := 1; i < len(bars); i++ {
		if !bars[i].Start.After(bars[i-1].Start) {
			return nil, fmt.Errorf("rows out of order at %s", bars[i].Start.Format(intradayLayout))
		}
	}
	return bars, nil
}
