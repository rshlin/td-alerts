package main

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"td-alerts/internal/app"
)

// The shell may be set up for the live feed, whose key is not for the flood.
func TestFloodGetsNoSecretsOfTheLiveFeed(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"Ticks":1,"Symbols":1,"Parts":1}`))
	}))
	defer server.Close()
	key := app.NewSecret("s3cret")
	s := app.Settings{Feed: "ws", FeedURL: key, FeedHeader: key, FeedSubscribe: key, FeedHeartbeat: key}
	if _, err := connectTo(server.URL, "ws", &s); err != nil {
		t.Fatal(err)
	}
	got := []string{s.FeedURL.Reveal(), s.FeedHeader.Reveal(), s.FeedSubscribe.Reveal(), s.FeedHeartbeat.Reveal()}
	if want := []string{"ws" + server.URL[len("http"):] + "/ws", "", "", ""}; !slices.Equal(got, want) {
		t.Errorf("url, header, subscribe, heartbeat: %q, want %q", got, want)
	}
}
