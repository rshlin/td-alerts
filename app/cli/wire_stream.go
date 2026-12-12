package cli

import (
	"context"

	"td-alerts/app/platform/apperr"
	stream "td-alerts/app/stream/controller"
	"td-alerts/app/stream/domain"
)

// streamConfig holds the stream module settings, read from STREAM_* variables.
type streamConfig struct{}

func wireStream(w *wiring) error {
	// HOOK(5a): replace pendingIngest with the durable Apply+Commit service from task 5a
	// (it must satisfy stream.Ingest) when merging; nothing else here changes.
	w.controllers.StreamController = stream.New(pendingIngest{}, nil)
	return nil
}

// pendingIngest stands in until 5a lands: POST /eval/ticks validates its input and then answers 503.
type pendingIngest struct{}

func (pendingIngest) Ingest(context.Context, []domain.Tick) (int, error) {
	return 0, apperr.New(apperr.Unavailable, "tick ingestion is not wired yet")
}
