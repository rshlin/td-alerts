package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"td-alerts/internal/app"
)

// The shell may be set up for the live feed, whose key is not for the flood.
func TestFloodGetsNoSecretsOfTheLiveFeed(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"Ticks":1,"Symbols":1,"Parts":1}`))
	}))
	defer server.Close()
	s := app.Settings{
		Feed: "ws", FeedURL: "wss://feed.example/?apikey=s3cret", FeedHeader: "X-Api-Key: s3cret",
		FeedSubscribe: "s3cret", FeedHeartbeat: "s3cret",
	}
	if _, err := connectTo(server.URL, "ws", &s); err != nil {
		t.Fatal(err)
	}
	if want := "ws" + server.URL[len("http"):] + "/ws"; string(s.FeedURL) != want ||
		s.FeedHeader != "" || s.FeedSubscribe != "" || s.FeedHeartbeat != "" {
		t.Errorf("url %q, header %q, subscribe %q, heartbeat %q",
			string(s.FeedURL), string(s.FeedHeader), string(s.FeedSubscribe), string(s.FeedHeartbeat))
	}
}
