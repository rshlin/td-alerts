package main

import (
	"bufio"
	"io/fs"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"td-alerts/internal/app"
	"td-alerts/internal/flood"
)

// readSources opens whatever the binary may be built from. go test reuses a cached result
// only while the files that the test has opened are the same, and it does not see those
// of a go build.
func readSources(t *testing.T) {
	t.Helper()
	for _, root := range []string{"../../go.mod", "../../go.sum", "../../cmd", "../../internal"} {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			_, err = os.ReadFile(path)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// TestBinaryMatchesOracle runs the real td-alerts, from its environment to its exit code.
func TestBinaryMatchesOracle(t *testing.T) {
	cfg := flood.Config{Seed: 5, Symbols: 50, Ticks: 100_000, GapProb: 0.05, TSStep: 40 * time.Millisecond, Parts: 1}
	source := httptest.NewServer(newServer(cfg, 0, func(result) {}).handler())
	defer source.Close()

	readSources(t)
	dir := t.TempDir()
	binary := filepath.Join(dir, "td-alerts")
	if out, err := exec.Command("go", "build", "-o", binary, "td-alerts/cmd/td-alerts").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	cmd := exec.CommandContext(t.Context(), binary)
	// Nothing else, above all not the FEED_* variables of the shell.
	cmd.Env = []string{
		"HTTP_ADDR=127.0.0.1:0", "RULES_DB=" + filepath.Join(dir, "rules.db"),
		"FEED=ws", "FEED_URL=ws" + strings.TrimPrefix(source.URL, "http") + "/ws",
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	cmd.Stderr = writer
	err = cmd.Start()
	_ = writer.Close()
	if err != nil {
		t.Fatal(err)
	}

	lines := bufio.NewScanner(reader)
	api := ""
	for api == "" && lines.Scan() {
		if _, rest, ok := strings.Cut(lines.Text(), "msg=started http="); ok {
			addr, _, _ := strings.Cut(rest, " ")
			api = "http://" + addr
		}
	}
	if api == "" {
		t.Fatalf("it did not start: %v", cmd.Wait())
	}
	go func() {
		for lines.Scan() { // so that the pipe never fills up
		}
	}()

	g := flood.New(cfg)
	rules := createRules(t, api, g)
	alerts := collect(t, api)
	post(t, source.URL+"/run", nil)
	eventually(t, "all ticks evaluated", func() bool {
		var stats app.Stats
		get(t, api+"/stats", &stats)
		return stats.Ticks >= uint64(cfg.Ticks)
	})
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	checkAlerts(t, rules, g, alerts())
	if err := cmd.Wait(); err != nil {
		t.Errorf("after SIGTERM: %v", err)
	}
}
