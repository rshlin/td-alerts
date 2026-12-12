package tdstub

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"
)

// DefaultSamplesDir is used when neither -data nor TDALERTS_SAMPLES is given.
const DefaultSamplesDir = "testdata/twelvedata"

// Mount joins the two halves on one handler: the stream (WSPath) and its fault control (WSFaultPath)
// go to ws, everything else to rest.
func Mount(rest *Server, ws *WSServer) http.Handler {
	mux := http.NewServeMux()
	mux.Handle(WSPath, ws.Handler())
	mux.Handle(WSFaultPath, ws.Handler())
	mux.Handle("/", rest.Handler())
	return mux
}

// Run is the body of cmd/tdstub: it parses args, loads the samples, listens and serves until ctx ends.
// One log line (addr, shift, REST and WebSocket URLs) goes to logOut.
func Run(ctx context.Context, args []string, logOut io.Writer) error {
	fs := flag.NewFlagSet("tdstub", flag.ContinueOnError)
	fs.SetOutput(logOut)
	dataDefault := os.Getenv("TDALERTS_SAMPLES")
	if dataDefault == "" {
		dataDefault = DefaultSamplesDir
	}
	data := fs.String("data", dataDefault, "directory with the recorded Twelve Data samples")
	addr := fs.String("addr", "127.0.0.1:8099", "listen address (port 0 picks a free port)")
	shift := fs.Duration("shift", 0, "whole hours to move the recorded intraday series forward; 0 (the default) means compute it from the clock; the result is printed")
	releaseDelay := fs.Duration("ws-release-delay", 10*time.Second, "how long a dropped WebSocket connection keeps its symbols")
	if err := fs.Parse(args); err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(logOut, nil))

	sm, err := LoadSamples(*data)
	if err != nil {
		return err
	}
	if *shift < 0 || *shift%time.Hour != 0 {
		return fmt.Errorf("-shift %s must be a non-negative whole number of hours", *shift)
	}
	sh := *shift
	if sh == 0 {
		sh = ComputeShift(time.Now(), sm.RecordingEnd())
	}
	srv, err := New(Config{Samples: sm, Shift: sh, Logger: log})
	if err != nil {
		return err
	}
	wsSrc, err := LoadWSSource(*data)
	if err != nil {
		return err
	}
	ws, err := NewWSServer(WSConfig{Source: wsSrc, Shift: sh, ReleaseDelay: *releaseDelay})
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	bound := ln.Addr().String()
	log.Info("tdstub listening", "addr", bound, "shift", sh.String(), "rest", "http://"+bound,
		"ws", "ws://"+bound+WSPath, "data", *data, "recording_end", sm.RecordingEnd().Format(time.RFC3339))

	hs := &http.Server{Handler: Mount(srv, ws), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = hs.Shutdown(shutdownCtx)
	}()
	if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
