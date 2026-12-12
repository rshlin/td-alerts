// Command flood serves a generated market feed to load the engine with: as WebSocket
// frames on /ws, as newline-delimited JSON on /stream and as server-sent events on /sse.
//
// A run starts when it has been requested and -connections clients are connected. -runs
// runs are requested from the beginning, and POST /run requests one more. A client that
// is early waits. GET /params gives the flood.Config, whose Replay repeats the ticks, and
// GET /run the start and the lag of the latest run.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"

	"td-alerts/internal/flood"
)

// writeBuffer holds several chunks, so that a short stall of the client does not stall
// the generator.
const writeBuffer = 4 << 20

func main() {
	if err := serve(); err != nil {
		slog.Error("stopped", "err", err)
		os.Exit(1)
	}
}

func serve() error {
	var p flood.Config
	addr := flag.String("addr", "127.0.0.1:9100", "listen `address`")
	runs := flag.Int("runs", 1, "runs that need no POST /run")
	flag.Uint64Var(&p.Seed, "seed", 1, "equal seeds give equal floods")
	flag.IntVar(&p.Symbols, "symbols", 1000, "number of symbols")
	flag.IntVar(&p.Ticks, "ticks", 10_000_000, "messages of a run on all connections together")
	flag.IntVar(&p.Rate, "rate", 0, "messages per second on all connections together, 0 = no limit")
	flag.Float64Var(&p.Skew, "skew", 0, "share of the ticks that go to the first symbol, 0 = an equal share")
	flag.Float64Var(&p.Late, "late", 0, "share of the ticks with a timestamp one or two seconds too low")
	flag.Float64Var(&p.Duplicate, "duplicates", 0, "share of the ticks that repeat the previous one of their symbol")
	flag.Float64Var(&p.GapProb, "gap-prob", 0.001, "chance that a tick jumps over many prices")
	flag.DurationVar(&p.TSStep, "ts-step", time.Millisecond, "event time between two messages")
	flag.IntVar(&p.Parts, "connections", 1, "connections of a run; each symbol is sent on one of them")
	flag.Parse()
	switch {
	case p.Symbols < 1 || p.Ticks < 1 || p.Parts < 1:
		return errors.New("-symbols, -ticks and -connections must be at least 1")
	case p.Rate < 0 || p.TSStep < 0 || *runs < 0:
		return errors.New("-rate, -ts-step and -runs must not be negative")
	case !(p.Skew >= 0 && p.Skew <= 1 && p.GapProb >= 0 && p.GapProb <= 1):
		return errors.New("-skew and -gap-prob must be between 0 and 1")
	case !(p.Late >= 0 && p.Duplicate >= 0 && p.Late+p.Duplicate <= 1):
		return errors.New("-late and -duplicates must not be negative or exceed 1 together")
	}

	results := json.NewEncoder(os.Stdout)
	srv := &http.Server{
		Addr:              *addr,
		Handler:           newServer(p, *runs, func(r result) { _ = results.Encode(r) }).handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			_ = c.(*net.TCPConn).SetWriteBuffer(writeBuffer) // a smaller buffer is only slower
			return ctx
		},
	}
	slog.Info("serving", "addr", *addr, "connections", p.Parts)
	return srv.ListenAndServe()
}
