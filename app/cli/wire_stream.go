package cli

import stream "td-alerts/app/stream/controller"

// streamConfig holds the stream module settings, read from STREAM_* variables.
type streamConfig struct{}

func wireStream(w *wiring) error {
	w.controllers.StreamController = stream.New()
	return nil
}
