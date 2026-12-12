package service_test

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	alerts "td-alerts/app/alerts/domain"
	"td-alerts/app/platform/sqlite"
	rules "td-alerts/app/rules/domain"
	"td-alerts/app/stream/domain"
	streamlite "td-alerts/app/stream/repository/sqlite"
	"td-alerts/app/stream/service"
)

var _ interface {
	Change(context.Context, rules.Change, func(context.Context) error) error
} = (*service.Stream)(nil)

// durable is one process lifetime over a database file: an engine restored from
// it and a stream that commits into it. The rules and alerts tables are written
// and read with plain SQL: their repositories are not for this package.
type durable struct {
	db     *sqlite.DB
	engine *service.Engine
	stream *service.Stream
}

// openDurable restores an engine from the file at path as a start would. gen
// prefixes alert ids, which must stay unique across restarts.
func openDurable(t testing.TB, path string, cfg service.Config, gen int) *durable {
	t.Helper()
	ctx := context.Background()
	db, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	store := streamlite.NewStore(db.Write)
	snap, err := store.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	e := service.New(cfg, newParser(t), service.Deps{
		Now:   func() time.Time { return detected },
		NewID: func() string { n++; return fmt.Sprintf("g%d-a%d", gen, n) },
	})
	if skipped := e.Restore(snap); len(skipped) != 0 {
		t.Fatal(skipped)
	}
	s := service.NewStream(cfg, e, store, func(err error) { panic(err) })
	return &durable{db: db, engine: e, stream: s}
}

func (d *durable) create(t testing.TB, r rules.Rule) {
	t.Helper()
	err := d.stream.Change(context.Background(), rules.Change{Kind: rules.ChangeCreate, Rule: r},
		func(ctx context.Context) error {
			symbols, err := json.Marshal(r.Symbols)
			if err != nil {
				return err
			}
			_, err = d.db.Write.ExecContext(ctx, `INSERT INTO rules VALUES (?, ?, ?, ?, ?, ?, ?)`,
				r.ID, r.UserID, r.Name, string(symbols), string(r.Condition), string(r.Class), r.CreatedAt.UnixNano())
			return err
		})
	if err != nil {
		t.Fatalf("create %s: %v", r.ID, err)
	}
}

func (d *durable) remove(t testing.TB, id string) {
	t.Helper()
	err := d.stream.Change(context.Background(), rules.Change{Kind: rules.ChangeDelete, Rule: rules.Rule{ID: id, UserID: "u1"}},
		func(ctx context.Context) error {
			_, err := d.db.Write.ExecContext(ctx, `DELETE FROM rules WHERE id = ?`, id)
			return err
		})
	if err != nil {
		t.Fatalf("delete %s: %v", id, err)
	}
}

// storedAlerts reads every alert from the file, as lines sorted.
func storedAlerts(t testing.TB, path string) []string {
	t.Helper()
	db, err := sqlite.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.Read.Query(`SELECT rule_id, symbol, triggered_at, "values" FROM alerts`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var list []alerts.Alert
	for rows.Next() {
		var a alerts.Alert
		var triggered int64
		var values string
		if err := rows.Scan(&a.RuleID, &a.Symbol, &triggered, &values); err != nil {
			t.Fatal(err)
		}
		a.TriggeredAt = time.Unix(0, triggered).UTC()
		if err := json.Unmarshal([]byte(values), &a.Values); err != nil {
			t.Fatal(err)
		}
		list = append(list, a)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	lines := engineLines(domain.Step{Alerts: list})
	sort.Strings(lines)
	return lines
}

// event is a batch of eval ticks, a forgotten symbol, or a rule change before
// the batch.
type event struct {
	ticks  []domain.Tick
	forget string
	create *rules.Rule
	remove string
}

// randomEvents builds a stream over the rule symbols EVAL:A and EVAL:B and the
// idle EVAL:I1..I3, with a rule created and one deleted mid-stream.
func randomEvents(rnd *rand.Rand, g gen, defs []rules.Rule, n int) []event {
	all := []string{"EVAL:A", "EVAL:B", "EVAL:I1", "EVAL:I2", "EVAL:I3"}
	late := streamRule("late", g.condition(2), "EVAL:I1", "EVAL:A")
	var events []event
	ts, px := t0, 100.0
	for i := range n {
		var ev event
		switch {
		case i == n/2:
			ev.create = &late
		case i == 2*n/3:
			ev.remove = defs[0].ID
		case rnd.IntN(60) == 0:
			events = append(events, event{forget: all[rnd.IntN(2)]})
			continue
		}
		for range 1 + rnd.IntN(4) {
			ts = ts.Add(time.Duration(rnd.IntN(40)) * time.Second)
			px = math.Round((px+rnd.NormFloat64()*0.3)*100) / 100
			ev.ticks = append(ev.ticks, domain.Tick{Symbol: all[rnd.IntN(len(all))], Price: px, TS: ts, ReceivedAt: ts.Add(time.Second)})
		}
		events = append(events, ev)
	}
	return events
}

// TestRestartsKeepAlertsExactlyOnce runs random eval streams with random rules
// into a database file and abandons the engine at random points after a
// committed step, restarting from the same file each time. The stored alerts
// must equal those of an engine that never stopped: none lost, none repeated.
func TestRestartsKeepAlertsExactlyOnce(t *testing.T) {
	seeds := 4
	if testing.Short() {
		seeds = 2
	}
	cfg := service.DefaultConfig()
	cfg.MaxIdleSymbols = 2
	total := 0
	for seed := range uint64(seeds) {
		rnd := rand.New(rand.NewPCG(seed, 23))
		g := gen{rnd}
		var defs []rules.Rule
		for i := range 8 {
			defs = append(defs, streamRule(fmt.Sprintf("r%d", i), g.condition(2), "EVAL:A", "EVAL:B"))
		}
		events := randomEvents(rnd, g, defs, 900)

		ref := newEngine(t, cfg)
		for _, r := range defs {
			create(t, ref, r)
		}
		var want []string
		for _, ev := range events {
			switch {
			case ev.create != nil:
				create(t, ref, *ev.create)
			case ev.remove != "":
				remove(t, ref, ev.remove)
			}
			if ev.forget != "" {
				ref.Forget([]string{ev.forget})
				continue
			}
			want = append(want, engineLines(apply(t, ref, ev.ticks...))...)
		}
		sort.Strings(want)

		path := filepath.Join(t.TempDir(), "db")
		var stops []int
		for range 4 {
			stops = append(stops, 1+rnd.IntN(len(events)-1))
		}
		slices.Sort(stops)
		stops = append(slices.Compact(stops), len(events))
		from := 0
		for gen, stop := range stops {
			d := openDurable(t, path, cfg, gen)
			if gen == 0 {
				for _, r := range defs {
					d.create(t, r)
				}
			}
			for _, ev := range events[from:stop] {
				switch {
				case ev.create != nil:
					d.create(t, *ev.create)
				case ev.remove != "":
					d.remove(t, ev.remove)
				}
				var err error
				if ev.forget != "" {
					err = d.stream.Forget(context.Background(), []string{ev.forget})
				} else {
					_, err = d.stream.Ingest(context.Background(), ev.ticks)
				}
				if err != nil {
					t.Fatalf("seed %d: %v", seed, err)
				}
			}
			// Abandon the engine: no flush, no graceful stop.
			_ = d.db.Close()
			from = stop
		}

		got := storedAlerts(t, path)
		if !slices.Equal(got, want) {
			t.Fatalf("seed %d (stops %v): stored alerts differ from a run without restarts: %s", seed, stops, firstDiff(got, want))
		}
		total += len(want)
	}
	if total < 30 {
		t.Fatalf("only %d alerts over all seeds: the test checks too little", total)
	}
}

// TestHeldSurvivesRestart holds a live rule's last complete step while its
// indicator is unknown, restarts from the file, and requires the held step to
// make the crossing fire on the first complete tick after warm-up.
func TestHeldSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db")
	cfg := service.DefaultConfig()
	d := openDurable(t, path, cfg, 0)
	cond := `{"all":[` + cmp(price, "gt", val(100)) + `,` + cmp(price, "crosses_above", sma("1min", 2)) + `]}`
	d.create(t, streamRule("r1", cond, live))
	d.engine.SetWarming(live, "1min", false)
	onTick := func(d *durable, sec, px float64) {
		t.Helper()
		if err := d.stream.OnTick(ctx, tk(live, sec, px)); err != nil {
			t.Fatal(err)
		}
	}
	// sma(1min,2) = 200 from 120 s; at 130 s the price is below it.
	for _, tick := range [][2]float64{{0, 200}, {60, 200}, {120, 200}, {130, 190}} {
		onTick(d, tick[0], tick[1])
	}
	d.engine.SetWarming(live, "1min", true)
	onTick(d, 140, 250) // sma unknown: the step at 130 s is held

	// Held is on disk at once, without a flush.
	held := func() (sql.NullString, int) {
		var h sql.NullString
		var active int
		if err := d.db.Read.QueryRow(`SELECT held, active FROM rule_state WHERE rule_id = 'r1'`).Scan(&h, &active); err != nil {
			t.Fatal(err)
		}
		return h, active
	}
	h, _ := held()
	smaKey := `sma(1min,series_type=close,time_period=2)`
	if !h.Valid || !strings.Contains(h.String, smaKey) || !strings.Contains(h.String, `"number":190`) {
		t.Fatalf("held on disk = %v, want the step at 130 s", h)
	}
	_ = d.db.Close()

	// Restart: live pairs warm by default, so the indicator is unknown again.
	d = openDurable(t, path, cfg, 1)
	defer func() { _ = d.db.Close() }()
	onTick(d, 150, 260)
	if got := storedAlerts(t, path); len(got) != 0 {
		t.Fatalf("alerts while warming: %v", got)
	}
	d.engine.SetWarming(live, "1min", false)
	onTick(d, 160, 260)
	got := storedAlerts(t, path)
	// A live alert's time is the arrival of the tick where the result became known.
	if len(got) != 1 || !strings.HasPrefix(got[0], "r1@"+live+" "+tk(live, 160, 0).ReceivedAt.Format(time.RFC3339Nano)) {
		t.Fatalf("alerts after warm-up %v, want one received at 161 s (crossing from the held step)", got)
	}
	if h, active := held(); h.Valid || active != 1 {
		t.Fatalf("after firing: held %v active %d, want cleared and active", h, active)
	}
}

// kill9Env names the variables of the child process in TestKill9.
const (
	kill9DB   = "TDALERTS_KILL9_DB"
	kill9Seed = "TDALERTS_KILL9_SEED"
)

// kill9Stream is the stream of TestKill9: batches with strictly increasing
// timestamps over two rule symbols and the rules on them, so the newest stored
// last tick tells the last committed batch.
func kill9Stream(seed uint64) ([]rules.Rule, [][]domain.Tick) {
	rnd := rand.New(rand.NewPCG(seed, 31))
	g := gen{rnd}
	var defs []rules.Rule
	for i := range 8 {
		defs = append(defs, streamRule(fmt.Sprintf("r%d", i), g.condition(2), "EVAL:A", "EVAL:B"))
	}
	var batches [][]domain.Tick
	ts, px := t0, 100.0
	for range 1500 {
		var b []domain.Tick
		for range 1 + rnd.IntN(4) {
			ts = ts.Add(time.Duration(1+rnd.IntN(40)) * time.Second)
			px = math.Round((px+rnd.NormFloat64()*0.3)*100) / 100
			b = append(b, domain.Tick{Symbol: []string{"EVAL:A", "EVAL:B"}[rnd.IntN(2)], Price: px, TS: ts, ReceivedAt: ts})
		}
		batches = append(batches, b)
	}
	return defs, batches
}

// TestKill9Child is the process TestKill9 kills: it restores from the file,
// resumes after the last committed batch and prints "ok <i>" after committing
// batch i. It does nothing outside TestKill9.
func TestKill9Child(t *testing.T) {
	path := os.Getenv(kill9DB)
	if path == "" {
		t.Skip("runs only as the child of TestKill9")
	}
	seed, err := strconv.ParseUint(os.Getenv(kill9Seed), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	_, batches := kill9Stream(seed)
	d := openDurable(t, path, service.DefaultConfig(), os.Getpid())
	var last sql.NullInt64
	if err := d.db.Read.QueryRow(`SELECT max(last_tick_ts) FROM symbol_state`).Scan(&last); err != nil {
		t.Fatal(err)
	}
	from := 0
	if last.Valid {
		from = slices.IndexFunc(batches, func(b []domain.Tick) bool { return b[len(b)-1].TS.UnixNano() == last.Int64 }) + 1
		if from == 0 {
			t.Fatalf("stored last tick %d is no batch end", last.Int64)
		}
	}
	for i := from; i < len(batches); i++ {
		if _, err := d.stream.Ingest(context.Background(), batches[i]); err != nil {
			t.Fatal(err)
		}
		fmt.Printf("ok %d\n", i)
	}
}

// TestKill9 sends SIGKILL to a process that commits eval batches, at random
// points, restarts it on the same file each time, and requires the stored
// alerts to equal a run without kills.
func TestKill9(t *testing.T) {
	if testing.Short() {
		t.Skip("starts processes")
	}
	const seed = 5
	defs, batches := kill9Stream(seed)
	ref := newEngine(t, service.DefaultConfig())
	for _, r := range defs {
		create(t, ref, r)
	}
	var want []string
	for _, b := range batches {
		want = append(want, engineLines(apply(t, ref, b...))...)
	}
	sort.Strings(want)
	if len(want) < 10 {
		t.Fatalf("only %d alerts: the stream checks too little", len(want))
	}

	path := filepath.Join(t.TempDir(), "db")
	d := openDurable(t, path, service.DefaultConfig(), 0)
	for _, r := range defs {
		d.create(t, r)
	}
	_ = d.db.Close()

	rnd := rand.New(rand.NewPCG(seed, 1))
	killed := 0
	for run := 0; ; run++ {
		cmd := exec.Command(os.Args[0], "-test.run=^TestKill9Child$", "-test.count=1")
		cmd.Env = append(os.Environ(), kill9DB+"="+path, fmt.Sprintf("%s=%d", kill9Seed, seed))
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		// Kill after a random number of acknowledged batches, while the child
		// keeps committing; the last run goes to the end.
		acks := -1
		if run < 4 {
			acks = 50 + rnd.IntN(200)
		}
		sc := bufio.NewScanner(out)
		seen, lastAck := 0, -1
		for sc.Scan() {
			if n, ok := strings.CutPrefix(sc.Text(), "ok "); ok {
				seen++
				lastAck, _ = strconv.Atoi(n)
				if seen == acks {
					if err := cmd.Process.Kill(); err != nil {
						t.Fatal(err)
					}
					killed++
					break
				}
			}
		}
		_, _ = io.Copy(io.Discard, out)
		err = cmd.Wait()
		if acks < 0 || seen < acks {
			if err != nil {
				t.Fatalf("child run %d failed: %v", run, err)
			}
			if lastAck != len(batches)-1 {
				t.Fatalf("child run %d ended at batch %d of %d", run, lastAck, len(batches))
			}
			break
		}
	}
	if killed == 0 {
		t.Fatal("no child was killed")
	}
	t.Logf("%d kills, %d alerts", killed, len(want))
	if got := storedAlerts(t, path); !slices.Equal(got, want) {
		t.Fatalf("after %d kills, stored alerts differ from a run without kills: %s", killed, firstDiff(got, want))
	}
}
