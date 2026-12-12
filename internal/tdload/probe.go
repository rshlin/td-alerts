package tdload

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/coder/websocket"
)

// probePrices subscribes to symbols on the stub's WebSocket under its own API key (the symbol limit is
// per key, so the server's feed is not affected) and returns the first price of each, within wait.
func probePrices(ctx context.Context, wsURL string, symbols []string, wait time.Duration) (map[string]float64, error) {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL+"?apikey=tdload-probe", nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(1 << 20)
	sub, err := json.Marshal(map[string]any{"action": "subscribe", "params": map[string]string{"symbols": strings.Join(symbols, ",")}})
	if err != nil {
		return nil, err
	}
	if err := conn.Write(ctx, websocket.MessageText, sub); err != nil {
		return nil, err
	}
	prices := make(map[string]float64, len(symbols))
	for len(prices) < len(symbols) {
		_, msg, err := conn.Read(ctx)
		if err != nil {
			break // the wait is over: use what arrived
		}
		var ev struct {
			Event  string  `json:"event"`
			Symbol string  `json:"symbol"`
			Price  float64 `json:"price"`
		}
		if json.Unmarshal(msg, &ev) == nil && ev.Event == "price" && ev.Price > 0 {
			if _, ok := prices[ev.Symbol]; !ok {
				prices[ev.Symbol] = ev.Price
			}
		}
	}
	return prices, nil
}
