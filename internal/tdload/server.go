package tdload

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	_ "net/http/pprof" // the profiled server: /debug/pprof on PprofAddrEnv only
	"os"
	"os/exec"
	"syscall"
	"time"

	"td-alerts/app/cli"
)

// PprofAddrEnv is where the profiled server serves /debug/pprof.
const PprofAddrEnv = "TDLOAD_PPROF_ADDR"

// Serve runs `td-alerts serve` in this process, with net/http/pprof on its own listener. The load
// test starts it as a child (`tdload serve`), so the measured process is the real server.
func Serve() int {
	addr := os.Getenv(PprofAddrEnv)
	if addr == "" {
		fmt.Fprintln(os.Stderr, "tdload serve: "+PprofAddrEnv+" is not set")
		return 2
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "tdload serve:", err)
		return 1
	}
	go func() {
		hs := &http.Server{Handler: http.DefaultServeMux, ReadHeaderTimeout: 10 * time.Second}
		_ = hs.Serve(ln)
	}()
	os.Args = []string{"td-alerts", "serve"}
	return cli.Execute()
}

// process is the server under test.
type process struct {
	cmd  *exec.Cmd
	done chan error
}

// startServer starts `tdload serve` with env added to this process's environment; its output goes
// to logPath.
func startServer(env []string, logPath string) (*process, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	logf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(self, "serve")
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout, cmd.Stderr = logf, logf
	if err := cmd.Start(); err != nil {
		_ = logf.Close()
		return nil, err
	}
	p := &process{cmd: cmd, done: make(chan error, 1)}
	go func() {
		p.done <- cmd.Wait()
		_ = logf.Close()
	}()
	return p, nil
}

// PID is the server's process id.
func (p *process) PID() int { return p.cmd.Process.Pid }

// stop sends SIGTERM to the server's PID and waits for it; after timeout it is killed.
func (p *process) stop(timeout time.Duration) error {
	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	select {
	case err := <-p.done:
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return fmt.Errorf("server exited: %w", err)
		}
		return err
	case <-time.After(timeout):
		_ = p.cmd.Process.Kill()
		killed := <-p.done
		return fmt.Errorf("server did not stop within %s; killed: %v", timeout, killed)
	}
}

// waitHTTP polls url until it answers 200 or ctx ends; it returns how long that took.
func waitHTTP(ctx context.Context, c *http.Client, url string, p *process) (time.Duration, error) {
	start := time.Now()
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
		if err != nil {
			return 0, err
		}
		if resp, err := c.Do(req); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return time.Since(start), nil
			}
		}
		select {
		case err := <-p.done:
			p.done <- err
			return 0, fmt.Errorf("server exited while waiting for %s: %v", url, err)
		case <-ctx.Done():
			return 0, fmt.Errorf("waiting for %s: %w", url, ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
}
