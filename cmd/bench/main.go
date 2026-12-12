// Command bench floods the alert engine and checks that every alert arrives exactly
// once. The engine runs in this process and reads the feed from memory, but its rules
// and its alerts go over HTTP on the loopback interface. The environment variables of
// cmd/td-alerts apply, except for those of the feed, the address and the rule store.
// With -flood-url the feed comes from a cmd/flood process instead, which must have been
// started with -runs 0 and decides about the ticks.
// The exit code is 1 if anything is wrong.
package main

import (
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"time"
)

const (
	tsStep  = time.Millisecond // event time between two ticks
	gapProb = 0.001
	// changers is how many rule changes are made at the same time.
	changers = 8
	// stallAfter is how long nothing may move before the run is given up.
	stallAfter = 30 * time.Second
)

type options struct {
	ticks, symbols, rate, connections int
	skew, late, duplicates            float64
	dropStale, dropDuplicates         bool

	rules, wildcard, pairs, churn int
	reachable                     float64
	storm                         bool

	clients, reconnects                                int
	slowClient, stuckClient, silentClient, lossyClient bool

	logBytes             int
	grace, writeDeadline time.Duration

	seed           uint64
	floodURL, feed string

	profile string
	json    bool
}

func parseOptions() (options, error) {
	var o options
	flag.IntVar(&o.ticks, "ticks", 1_000_000, "ticks in total")
	flag.IntVar(&o.symbols, "symbols", 100, "symbols in the feed")
	flag.IntVar(&o.rate, "rate", 0, "ticks per second, 0 = unlimited")
	flag.IntVar(&o.connections, "connections", 1, "feed connections; each symbol stays on one")
	flag.Float64Var(&o.skew, "skew", 0, "share of the ticks and of the rules on the first symbol, 0 = an equal share")
	flag.Float64Var(&o.late, "late", 0, "share of the ticks with a timestamp one or two seconds too low")
	flag.Float64Var(&o.duplicates, "duplicates", 0, "share of the ticks that repeat the previous one of their symbol")
	flag.BoolVar(&o.dropStale, "drop-stale", false, "run with DROP_STALE=true")
	flag.BoolVar(&o.dropDuplicates, "drop-duplicates", false, "run with DROP_DUPLICATES=true")
	flag.IntVar(&o.rules, "rules", 10_000, "rules created before the flood")
	flag.IntVar(&o.wildcard, "wildcard", 0, "wildcard rules; with -churn half are added and half are deleted during the flood")
	flag.IntVar(&o.pairs, "pairs", 0, "rules over two series, a quarter of them of one symbol, a third with a condition; with -churn half are deleted during the flood; needs one connection")
	flag.IntVar(&o.churn, "churn", 500, "rules added and rules deleted during the flood")
	flag.Float64Var(&o.reachable, "reachable", 1, "share of the rules whose level the prices can reach")
	flag.BoolVar(&o.storm, "storm", false, "all rules fire on every crossing: each tick gives about rules/symbols/1000 alerts")
	flag.IntVar(&o.clients, "clients", 4, "alert streams; the rules are divided between their owners")
	flag.IntVar(&o.reconnects, "reconnects", 0, "connections of clients to cut during the flood")
	flag.BoolVar(&o.slowClient, "slow-client", false, "one more client, which reads at 4 MiB/s")
	flag.BoolVar(&o.stuckClient, "stuck-client", false,
		"a second stream of the first owner, which reads nothing until three quarters of the flood are over")
	flag.BoolVar(&o.silentClient, "silent-client", false, "one more client, whose rules never fire")
	flag.BoolVar(&o.lossyClient, "lossy-client", false, "a stream with ?lossy=1 that soon stops reading")
	flag.IntVar(&o.logBytes, "log-bytes", 0, "run with this LOG_BYTES")
	flag.DurationVar(&o.grace, "grace", 0, "run with this GRACE")
	flag.DurationVar(&o.writeDeadline, "write-deadline", 0, "run with this WRITE_DEADLINE")
	flag.Uint64Var(&o.seed, "seed", 1, "seed of the flood, the rules and the cuts")
	flag.StringVar(&o.floodURL, "flood-url", "", "read the feed of the cmd/flood at this http:// URL; its flags replace -ticks, -symbols, -rate, -connections, -skew, -late and -duplicates")
	flag.StringVar(&o.feed, "feed", "ws", "format of the feed from -flood-url: ws, ndjson or sse")
	flag.StringVar(&o.profile, "profile", "", "write a profile of the flood, given as `kind=file`, where kind is cpu, mutex, block, allocs or trace")
	flag.BoolVar(&o.json, "json", false, "print the report as JSON")
	flag.Parse()
	switch {
	case flag.NArg() > 0:
		return o, fmt.Errorf("unexpected argument %q", flag.Arg(0))
	case o.ticks < 1 || o.ticks > math.MaxUint32:
		return o, errors.New("-ticks: must be between 1 and 4294967295")
	case o.symbols < 1 || o.connections < 1 || o.clients < 1:
		return o, errors.New("-symbols, -connections and -clients must be positive")
	case o.logBytes < 0 || o.grace < 0 || o.writeDeadline < 0:
		return o, errors.New("-log-bytes, -grace and -write-deadline must not be negative")
	case o.rate < 0 || o.rules < 0 || o.wildcard < 0 || o.pairs < 0 || o.churn < 0 || o.reconnects < 0:
		return o, errors.New("a count must not be negative")
	case o.skew < 0 || o.skew > 1 || o.reachable < 0 || o.reachable > 1:
		return o, errors.New("-skew and -reachable must be between 0 and 1")
	case o.late < 0 || o.duplicates < 0 || o.late+o.duplicates > 1:
		return o, errors.New("-late and -duplicates must not be negative or exceed 1 together")
	}
	return o, nil
}

func main() {
	o, err := parseOptions()
	if err != nil {
		fmt.Fprintln(os.Stderr, "bench:", err)
		os.Exit(2)
	}
	r, err := run(o)
	if err != nil {
		fmt.Fprintln(os.Stderr, "bench:", err)
		os.Exit(1)
	}
	if err := r.print(os.Stdout, o.json); err != nil || len(r.Problems) > 0 {
		os.Exit(1)
	}
}
