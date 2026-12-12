package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"td-alerts/internal/app"
	"td-alerts/internal/flood"
)

// external is a feed served by cmd/flood in another process.
type external struct {
	url    string
	config flood.Config
}

// connectTo asks the flood for its parameters and points the settings at it. format is
// ws, ndjson or sse.
func connectTo(url, format string, s *app.Settings) (*external, error) {
	x := &external{url: strings.TrimSuffix(url, "/")}
	resp, err := http.Get(x.url + "/params")
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("parameters of the flood: %s", resp.Status)
	}
	if err := json.NewDecoder(resp.Body).Decode(&x.config); err != nil {
		return nil, fmt.Errorf("parameters of the flood: %w", err)
	}
	s.FeedConnections = x.config.Parts
	switch format {
	case "ws":
		s.Feed, s.FeedURL, s.Framing = "ws", "ws"+strings.TrimPrefix(x.url, "http")+"/ws", "websocket"
	case "ndjson":
		s.Feed, s.FeedURL, s.Framing = "http", x.url+"/stream", format
	case "sse":
		s.Feed, s.FeedURL, s.Framing = "http", x.url+"/sse", format
	default:
		return nil, errors.New("-feed: must be ws, ndjson or sse")
	}
	return x, nil
}

// run requests a run of the flood and returns when the engine has evaluated it. The
// schedule follows the ticks in /stats.
func (x *external) run(ctx context.Context, a *api, s *schedule) error {
	before, err := a.stats(ctx)
	if err != nil {
		return err
	}
	if before.Ticks > 0 {
		return errors.New("the flood began before the rules were there: start it with -runs 0")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, x.url+"/run", http.NoBody)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		return fmt.Errorf("request a run of the flood: %s", resp.Status)
	}

	ticks, progress := uint64(0), time.Now()
	for {
		now, err := a.stats(ctx)
		if err != nil {
			return err
		}
		done := now.Ticks >= uint64(x.config.Ticks)
		s.reached(int(now.Ticks), done)
		if done {
			return nil
		}
		if now.Ticks > ticks {
			ticks, progress = now.Ticks, time.Now()
		}
		if time.Since(progress) > stall {
			return fmt.Errorf("the feed stopped at %d of %d ticks, %d malformed", ticks, x.config.Ticks, now.Malformed)
		}
		time.Sleep(time.Millisecond)
	}
}
