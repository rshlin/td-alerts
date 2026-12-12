// Package worker brings rule changes made on other instances into this one: it
// LISTENs on the Postgres channel the rules repository notifies on, and resyncs
// all rules periodically and after every (re)connect, so a notification lost
// while disconnected is caught up.
package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Options configure the listener. Zero durations take their defaults.
type Options struct {
	// URL is the DATABASE_URL. The listener opens its own connection to it, so
	// it must reach Postgres directly, not through a transaction pool.
	URL string
	// Channel is the NOTIFY channel; default "rules_changed".
	Channel string
	// Resync is how often all rules are resynced; default 30s.
	Resync time.Duration
	// MinBackoff and MaxBackoff bound the wait before a reconnect, which doubles
	// after each failure; defaults 1s and 15s.
	MinBackoff time.Duration
	MaxBackoff time.Duration
	// Logger gets the failures; default slog.Default().
	Logger *slog.Logger
}

// Defaults of Options.
const (
	DefaultChannel    = "rules_changed"
	DefaultResync     = 30 * time.Second
	DefaultMinBackoff = time.Second
	DefaultMaxBackoff = 15 * time.Second
)

// Handlers are called by the listener, one at a time, from its goroutine.
type Handlers struct {
	// Changed is called with the payload (the rule id) of each notification.
	Changed func(ctx context.Context, ruleID string) error
	// Resync makes this instance's rules equal to the stored ones.
	Resync func(ctx context.Context) error
}

// Listener is the LISTEN loop.
type Listener struct {
	opts Options
	h    Handlers
}

// New returns the listener; Run starts it.
func New(opts Options, h Handlers) *Listener {
	if opts.Channel == "" {
		opts.Channel = DefaultChannel
	}
	if opts.Resync <= 0 {
		opts.Resync = DefaultResync
	}
	if opts.MinBackoff <= 0 {
		opts.MinBackoff = DefaultMinBackoff
	}
	if opts.MaxBackoff < opts.MinBackoff {
		opts.MaxBackoff = max(DefaultMaxBackoff, opts.MinBackoff)
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &Listener{opts: opts, h: h}
}

// Run listens until ctx is done, then returns nil. A lost connection is opened
// again after a backoff and followed by a resync. Only an invalid URL is an error.
func (l *Listener) Run(ctx context.Context) error {
	cfg, err := pgx.ParseConfig(l.opts.URL)
	if err != nil {
		// pgx quotes the URL in a parse error.
		return errors.New("rules listener: invalid database url")
	}
	backoff := l.opts.MinBackoff
	for {
		connected, err := l.session(ctx, cfg)
		if ctx.Err() != nil {
			return nil
		}
		if connected {
			backoff = l.opts.MinBackoff
		}
		l.opts.Logger.WarnContext(ctx, "rules listener: reconnecting",
			"err", redact(err, cfg.Password), "after", backoff)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		if !connected {
			backoff = min(2*backoff, l.opts.MaxBackoff)
		}
	}
}

// session connects, LISTENs, resyncs and handles notifications until the
// connection fails; connected reports whether LISTEN succeeded.
func (l *Listener) session(ctx context.Context, cfg *pgx.ConnConfig) (connected bool, err error) {
	conn, err := pgx.ConnectConfig(ctx, cfg.Copy())
	if err != nil {
		return false, fmt.Errorf("connect: %w", err)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_ = conn.Close(closeCtx)
	}()
	if _, err := conn.Exec(ctx, "LISTEN "+pgx.Identifier{l.opts.Channel}.Sanitize()); err != nil {
		return false, fmt.Errorf("listen: %w", err)
	}
	// LISTEN is in place first, so a change committed during the resync is
	// either in it or notified after it.
	l.resync(ctx)
	next := time.Now().Add(l.opts.Resync)
	for {
		waitCtx, cancel := context.WithDeadline(ctx, next)
		n, err := conn.WaitForNotification(waitCtx)
		cancel()
		switch {
		case ctx.Err() != nil:
			return true, ctx.Err()
		case err != nil && errors.Is(err, context.DeadlineExceeded):
			// A timeout leaves the connection usable.
			l.resync(ctx)
			next = time.Now().Add(l.opts.Resync)
		case err != nil:
			return true, fmt.Errorf("wait: %w", err)
		default:
			if err := l.h.Changed(ctx, n.Payload); err != nil {
				l.opts.Logger.WarnContext(ctx, "rules listener: change not applied; the next resync retries",
					"rule", n.Payload, "err", err)
			}
		}
	}
}

func (l *Listener) resync(ctx context.Context) {
	if err := l.h.Resync(ctx); err != nil && ctx.Err() == nil {
		l.opts.Logger.WarnContext(ctx, "rules listener: resync failed", "err", err)
	}
}

// redact keeps the password out of a logged error, whatever the driver put in it.
func redact(err error, password string) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if password != "" {
		msg = strings.ReplaceAll(msg, password, "***")
	}
	return msg
}
