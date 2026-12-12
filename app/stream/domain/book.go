package domain

import "time"

// Book holds the symbols of the stream. Symbols with rules are pinned and never
// evicted; the others are bounded, and the one touched longest ago goes first.
// Order is a counter, not a clock.
type Book struct {
	maxIdle int
	seq     uint64
	items   map[string]*entry
}

type entry struct {
	sym     *Symbol
	pins    int
	touched uint64
}

// NewBook returns a book that keeps at most maxIdle symbols without rules.
func NewBook(maxIdle int) *Book {
	return &Book{maxIdle: max(maxIdle, 0), items: map[string]*entry{}}
}

// Get returns the symbol, creating it from last (the stored last tick, may be
// zero) when it is new, and marks it as touched. Creating may evict symbols
// without rules; their names are returned.
func (b *Book) Get(name string, last time.Time) (*Symbol, []string) {
	return b.get(name, last, 0)
}

// Pin marks one more rule on the symbol, creating the symbol when needed. A new
// symbol is pinned before the bound is checked, so it never counts as idle.
// Creating may evict symbols without rules; their names are returned.
func (b *Book) Pin(name string, last time.Time) (*Symbol, []string) {
	return b.get(name, last, 1)
}

func (b *Book) get(name string, last time.Time, pins int) (*Symbol, []string) {
	b.seq++
	if e, ok := b.items[name]; ok {
		e.touched = b.seq
		e.pins += pins
		return e.sym, nil
	}
	e := &entry{sym: NewSymbol(name, last), pins: pins, touched: b.seq}
	b.items[name] = e
	return e.sym, b.evict(name)
}

// Unpin removes one rule from the symbol. The symbol may be evicted at once when
// the bound is exceeded; the evicted names are returned.
func (b *Book) Unpin(name string) []string {
	e, ok := b.items[name]
	if !ok || e.pins == 0 {
		return nil
	}
	e.pins--
	return b.evict("")
}

// Drop removes the symbol whatever its rules, for example when another
// instance takes it over. It evicts nothing else.
func (b *Book) Drop(name string) { delete(b.items, name) }

// evict removes unpinned symbols, oldest touched first, until at most maxIdle
// remain. keep is never removed.
func (b *Book) evict(keep string) []string {
	idle := 0
	for _, e := range b.items {
		if e.pins == 0 {
			idle++
		}
	}
	var out []string
	for ; idle > b.maxIdle; idle-- {
		var oldest string
		var at uint64
		for name, e := range b.items {
			if e.pins == 0 && name != keep && (oldest == "" || e.touched < at) {
				oldest, at = name, e.touched
			}
		}
		if oldest == "" {
			break
		}
		delete(b.items, oldest)
		out = append(out, oldest)
	}
	return out
}
