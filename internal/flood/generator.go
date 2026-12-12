// Package flood is the load side of the bench: it generates a market feed and
// collects the alerts that come back.
package flood

import (
	"fmt"
	"iter"
	"math/rand/v2"
	"strconv"
	"time"

	"td-alerts/internal/domain"
	"td-alerts/internal/oracle"
)

const (
	// Steps is the number of different prices a symbol can have.
	Steps = 1000
	// MaxMessage is an upper bound for the length of one message.
	MaxMessage = 256

	unitsPerStep = 5
	firstSecond  = 1592249566
	firstVolume  = 27_000_000
)

// Config describes a flood. Equal configs give equal floods.
type Config struct {
	Seed    uint64
	Symbols int     // at least 1
	Ticks   int     // in total, at most math.MaxUint32 if Places or Replay is used
	Rate    int     // messages per second, 0 = as fast as Fill is called
	Skew    float64 // share of ticks that go to the first symbol, 0 = an equal share
	GapProb float64 // chance that a tick jumps by tens of price steps
	// TSStep is the event time between two messages. It is sent in whole seconds, which
	// must fit into 32 bits if Replay is used.
	TSStep time.Duration

	// Late and Duplicate are shares of the ticks, together at most 1. A late tick has a
	// timestamp one or two seconds too low. A duplicate is the previous message of its
	// symbol with the next n; a symbol that has none yet gets an ordinary tick.
	Late, Duplicate float64

	// With Parts > 1 Fill writes only every Parts-th symbol, from the one with index
	// Part on: the feed of one of several connections. Ticks and Rate still count the
	// messages of all parts.
	Part, Parts int
}

// Symbol is one instrument of the flood.
type Symbol struct {
	Name     string
	prefix   []byte // the message up to the timestamp
	base     uint64 // the lowest price in units of 10^-decimals
	scale    uint64 // 10^decimals
	decimals int
}

// Price returns the price at a step. Ticks take the steps 0 to Steps-1; higher
// steps are valid levels that no tick reaches.
func (s *Symbol) Price(step int) float64 {
	// Both operands are exact, so this is the float64 nearest to the decimal
	// text: the same one that ParseFloat returns.
	return float64(s.units(step)) / float64(s.scale)
}

func (s *Symbol) units(step int) uint64 { return s.base + uint64(step)*unitsPerStep }

// appendPrice writes the price with all its decimals.
func (s *Symbol) appendPrice(dst []byte, step int) []byte {
	units := s.units(step)
	dst = strconv.AppendUint(dst, units/s.scale, 10)
	dst = append(dst, ".00000"[:1+s.decimals]...)
	fraction := units % s.scale
	for i := range s.decimals {
		dst[len(dst)-1-i] = byte('0' + fraction%10)
		fraction /= 10
	}
	return dst
}

// Generator writes the flood as newline-delimited JSON. Fill has one caller at a
// time; the other methods may be used concurrently with it.
type Generator struct {
	cfg     Config
	symbols []Symbol
	walk    walk
	sent    int       // including the messages of other parts
	start   time.Time // when message 0 is due; without a monotonic reading, see StartAt
	maxLag  time.Duration

	second     int64 // in secondText
	secondText []byte
}

func New(cfg Config) *Generator {
	g := &Generator{cfg: cfg, symbols: make([]Symbol, cfg.Symbols), walk: newWalk(cfg)}
	for i := range g.symbols {
		name := fmt.Sprintf("S%04d", i)
		decimals := 2 + i%4
		scale := uint64(1)
		for range decimals {
			scale *= 10
		}
		g.symbols[i] = Symbol{
			Name:     name,
			prefix:   fmt.Appendf(nil, `{"event":"price","symbol":%q,"currency":"USD","exchange":"NASDAQ","type":"Common Stock","timestamp":`, name),
			base:     10_000 + uint64(i)*7_919%90_000,
			scale:    scale,
			decimals: decimals,
		}
	}
	return g
}

// Symbols returns the instruments of the flood, the most active first if it is skewed.
func (g *Generator) Symbols() []Symbol { return g.symbols }

// Sent returns how far Fill has come in the messages of all parts. It belongs to the
// caller of Fill.
func (g *Generator) Sent() int { return g.sent }

// Fill writes as many whole messages as fit into dst, which must have room for
// MaxMessage bytes, and reports whether they were the last ones. With a Rate it
// first waits until a message is due, and it catches up after a late call.
func (g *Generator) Fill(dst []byte) (n int, done bool) {
	// The messages that are due may all belong to other parts.
	for n == 0 && g.sent < g.cfg.Ticks && len(dst) >= MaxMessage {
		end := g.cfg.Ticks
		if g.cfg.Rate > 0 {
			end = min(end, g.waitDue())
		}
		n = g.write(dst, end)
	}
	return n, g.sent >= g.cfg.Ticks
}

// write goes on to message end or until dst is full.
func (g *Generator) write(dst []byte, end int) int {
	out := dst[:0]
	for g.sent < end && len(dst)-len(out) >= MaxMessage {
		i, _ := g.walk.next(g.sent)
		if g.cfg.Parts > 1 && i%g.cfg.Parts != g.cfg.Part {
			g.sent++
			continue
		}
		s, at := &g.symbols[i], &g.walk.at[i]
		if at.second != g.second {
			g.second = at.second
			g.secondText = strconv.AppendInt(g.secondText[:0], at.second, 10)
		}
		out = append(out, s.prefix...)
		out = append(out, g.secondText...)
		out = append(out, `,"price":`...)
		out = s.appendPrice(out, at.step)
		out = append(out, `,"day_volume":`...)
		out = strconv.AppendUint(out, at.volume, 10)
		out = append(out, `,"n":`...)
		out = strconv.AppendUint(out, at.n, 10)
		out = append(out, '}', '\n')
		g.sent++
	}
	return len(out)
}

// StartAt sets when the first message is due, so that the parts of a flood share one
// schedule. Without it that is at the first Fill.
//
// The schedule follows the wall clock, because receipts are compared with it and may be
// taken in another process. The monotonic clock drifts from it while NTP adjusts it.
func (g *Generator) StartAt(t time.Time) { g.start = t.Round(0) }

// DueAfter returns how long after the start a message is due. It needs a Rate.
func (g *Generator) DueAfter(message int) time.Duration {
	return time.Duration(float64(message) / float64(g.cfg.Rate) * float64(time.Second))
}

// MaxLag returns how late a message was written at most so far, 0 without a Rate. It
// belongs to the caller of Fill.
func (g *Generator) MaxLag() time.Duration { return g.maxLag }

// waitDue blocks until a message is due and returns how many are due since the start.
func (g *Generator) waitDue() int {
	if g.start.IsZero() {
		g.StartAt(time.Now())
	}
	next := g.DueAfter(g.sent)
	for {
		elapsed := time.Since(g.start)
		if due := int(elapsed.Seconds()*float64(g.cfg.Rate)) + 1; due > g.sent {
			g.maxLag = max(g.maxLag, elapsed-next)
			return due
		}
		time.Sleep(max(next-elapsed, 1))
	}
}

// Places returns for every symbol the index in the whole flood of its messages 1, 2, ...
func (g *Generator) Places() map[string][]uint32 {
	bySymbol := make([][]uint32, len(g.symbols))
	w := newWalk(g.cfg)
	for message := range g.cfg.Ticks {
		i, _ := w.next(message)
		bySymbol[i] = append(bySymbol[i], uint32(message))
	}
	places := make(map[string][]uint32, len(g.symbols))
	for i := range g.symbols {
		places[g.symbols[i].Name] = bySymbol[i]
	}
	return places
}

// Replay yields the ticks of each symbol that a full run of Fill sends, however
// much of it was sent. A yielded slice is not used again.
func (g *Generator) Replay() iter.Seq2[string, []oracle.Tick] {
	return func(yield func(string, []oracle.Tick) bool) {
		type sent struct {
			second uint32
			step   uint16
			volume uint16 // added by this tick
			place  uint32
		}
		bySymbol := make([][]sent, len(g.symbols))
		w := newWalk(g.cfg)
		for message := range g.cfg.Ticks {
			i, added := w.next(message)
			at := &w.at[i]
			bySymbol[i] = append(bySymbol[i], sent{uint32(at.second), uint16(at.step), uint16(added), uint32(message)})
		}
		for i := range g.symbols {
			s := &g.symbols[i]
			ticks := make([]oracle.Tick, len(bySymbol[i]))
			volume := uint64(firstVolume)
			for k, m := range bySymbol[i] {
				volume += uint64(m.volume)
				ticks[k] = oracle.Tick{
					TS:        int64(m.second) * int64(time.Second),
					Price:     s.Price(int(m.step)),
					DayVolume: float64(volume),
					Recv:      int64(m.place),
					N:         uint64(k + 1),
					Flags:     domain.FlagVolume,
				}
			}
			bySymbol[i] = nil
			if !yield(s.Name, ticks) {
				return
			}
		}
	}
}

// walk is the random path of all symbols. Fill and Replay each run their own copy.
type walk struct {
	rng        rand.PCG
	firstShare uint64 // of 2^32
	gapShare   uint64 // of 2^32
	// A draw below duplicates makes a duplicate, any other one below disordered a late
	// tick; both are parts of 2^32.
	duplicates, disordered uint64
	tsStep                 int64
	at                     []position
}

type position struct {
	step      int
	volume, n uint64
	second    int64 // the timestamp sent
}

func newWalk(cfg Config) walk {
	skew := cfg.Skew
	if skew == 0 || cfg.Symbols == 1 {
		skew = 1 / float64(cfg.Symbols)
	}
	w := walk{
		rng:        *rand.NewPCG(cfg.Seed, 0),
		firstShare: uint64(skew * (1 << 32)),
		gapShare:   uint64(cfg.GapProb * (1 << 32)),
		duplicates: uint64(cfg.Duplicate * (1 << 32)),
		disordered: uint64((cfg.Duplicate + cfg.Late) * (1 << 32)),
		tsStep:     int64(cfg.TSStep),
		at:         make([]position, cfg.Symbols),
	}
	for i := range w.at {
		w.at[i] = position{step: Steps / 2, volume: firstVolume}
	}
	return w
}

var smallMoves = [8]int{-2, -1, -1, 0, 0, 1, 1, 2}

// next moves one symbol by one tick, the given message of the flood, and returns its
// index and the traded volume.
func (w *walk) next(message int) (symbol int, added uint64) {
	r := w.rng.Uint64()
	if r>>32 >= w.firstShare {
		symbol = 1 + int((r&(1<<32-1))*uint64(len(w.at)-1)>>32)
	}
	at := &w.at[symbol]
	at.n++
	second := firstSecond + int64(message)*w.tsStep/int64(time.Second)
	if w.disordered > 0 {
		r = w.rng.Uint64()
		switch draw := r >> 32; {
		case draw < w.duplicates && at.n > 1:
			return symbol, 0
		case draw >= w.duplicates && draw < w.disordered:
			second -= 1 + int64(r&1)
		}
	}
	at.second = second
	r = w.rng.Uint64()
	move := smallMoves[r&7]
	if r>>32 < w.gapShare {
		move = 20 + int(r>>4&63)
		if r&8 != 0 {
			move = -move
		}
	}
	step := at.step + move
	if step < 0 {
		step = -step
	} else if step >= Steps {
		step = 2*(Steps-1) - step
	}
	added = 1 + r>>10&1023
	at.step = step
	at.volume += added
	return symbol, added
}
