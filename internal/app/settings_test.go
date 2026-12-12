package app

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func setFeed(t *testing.T, feed, url, header string) {
	t.Setenv("FEED", feed)
	t.Setenv("FEED_URL", url)
	t.Setenv("FEED_HEADER", header)
}

func TestPrintedSettingsHideTheKey(t *testing.T) {
	setFeed(t, "ws", "wss://feed.example/v1/price?apikey=s3cret", "X-Api-Key: s3cret")
	t.Setenv("FEED_SUBSCRIBE", "s3cret")
	t.Setenv("FEED_HEARTBEAT", "s3cret")
	s, err := LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	asJSON, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	slog.New(slog.NewTextHandler(&log, nil)).Info("", "settings", s, "url", s.FeedURL)
	slog.New(slog.NewJSONHandler(&log, nil)).Info("", "settings", s, "url", s.FeedURL)
	printed := fmt.Sprintf("%v %+v %#v %s %q %x", s, &s, s, s.FeedURL, s.FeedHeader, s.FeedSubscribe)
	for _, text := range []string{string(asJSON), log.String(), printed} {
		if strings.Contains(text, "s3cret") || strings.Contains(text, fmt.Sprintf("%x", "s3cret")) {
			t.Errorf("the key is in %s", text)
		}
	}
}

// Opening the feed again cannot repair these, so the start must fail.
func TestFeedMistakesFailAtStart(t *testing.T) {
	for _, tt := range []struct{ feed, url, header, variable string }{
		{"ws", "https://feed.example/?apikey=s3cret", "", "FEED_URL"},
		{"http", "wss://feed.example/?apikey=s3cret", "", "FEED_URL"},
		{"ws", "feed.example/?apikey=s3cret", "", "FEED_URL"},
		{"ws", "wss:///price?apikey=s3cret", "", "FEED_URL"},
		{"ws", "wss://feed.example:port/?apikey=s3cret", "", "FEED_URL"},
		{"ws", "wss://feed.example:70000/?apikey=s3cret", "", "FEED_URL"},
		{"ws", "wss://user:s3cret@feed.example/", "", "FEED_URL"},
		{"ws", "", "", "FEED_URL"},
		{"wss", "wss://feed.example/?apikey=s3cret", "", "FEED"},
		{"ws", "wss://feed.example/", "X Api Key: s3cret", "FEED_HEADER"},
		{"ws", "wss://feed.example/", "s3cret", "FEED_HEADER"},
		{"ws", "wss://feed.example/", "X-Api-Key: s3cret\nHost: x", "FEED_HEADER"},
	} {
		setFeed(t, tt.feed, tt.url, tt.header)
		_, err := LoadSettings()
		if err == nil || !strings.HasPrefix(err.Error(), tt.variable+": ") || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("FEED=%s FEED_URL=%s FEED_HEADER=%q: %v", tt.feed, tt.url, tt.header, err)
		}
	}
}
