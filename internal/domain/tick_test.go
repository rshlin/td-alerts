package domain

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
	"unsafe"

	"td-alerts/internal/race"
)

func TestTickIsPointerFree(t *testing.T) {
	var walk func(path string, typ reflect.Type)
	walk = func(path string, typ reflect.Type) {
		switch typ.Kind() {
		case reflect.Struct:
			for f := range typ.Fields() {
				walk(path+"."+f.Name, f.Type)
			}
		case reflect.Array:
			walk(path+"[]", typ.Elem())
		case reflect.Pointer, reflect.UnsafePointer, reflect.String, reflect.Slice,
			reflect.Map, reflect.Chan, reflect.Func, reflect.Interface:
			t.Errorf("%s holds a pointer (%s): the GC would scan every batch", path, typ)
		}
	}
	walk("Tick", reflect.TypeFor[Tick]())

	if size := unsafe.Sizeof(Tick{}); size != 88 {
		t.Errorf("Tick is %d bytes, want 88", size)
	}
}

func TestLongSymbolSurvivesScatter(t *testing.T) {
	const prefix = "SIXTEEN/BYTES/AB"
	first := prefix + strings.Repeat("x", 23) + "1"
	second := prefix + strings.Repeat("x", 23) + "2"
	names := []string{first, "aapl", second, prefix}

	var src Batch
	for _, name := range names {
		src.Ticks = append(src.Ticks, Tick{Price: float64(len(src.Ticks))})
		src.SetSymbol(&src.Ticks[len(src.Ticks)-1], []byte(name))
	}

	dst := Batch{Long: []byte("BYTES OF AN EARLIER SYMBOL")}
	for i := range src.Ticks {
		dst.CopyTick(&src, i)
	}
	src.Reset()
	src.Long = append(src.Long, bytes.Repeat([]byte{'#'}, 80)...)

	hashes := map[uint64]string{}
	for i, name := range names {
		got, want := &dst.Ticks[i], strings.ToUpper(name)
		if sym := string(dst.Symbol(got)); sym != want {
			t.Errorf("tick %d: symbol %q, want %q", i, sym, want)
		}
		if got.SymHash != HashSymbol([]byte(want)) {
			t.Errorf("tick %d: hash is not the hash of the full upper-case name", i)
		}
		if got.Price != float64(i) {
			t.Errorf("tick %d: price %v", i, got.Price)
		}
		if other, dup := hashes[got.SymHash]; dup {
			t.Errorf("%q and %q share a hash", other, want)
		}
		hashes[got.SymHash] = want
	}
}

func TestScatterDoesNotAllocate(t *testing.T) {
	if race.Enabled {
		t.Skip("the race detector allocates")
	}
	pool := NewBatchPool(2, 4)
	short, long := []byte("eur/usd"), []byte(strings.Repeat("long", 10))
	cycle := func() {
		in, out := pool.Get(), pool.Get()
		in.Ticks = in.Ticks[:2]
		in.SetSymbol(&in.Ticks[0], short)
		in.SetSymbol(&in.Ticks[1], long)
		out.CopyTick(in, 0)
		out.CopyTick(in, 1)
		pool.Put(in)
		pool.Put(out)
	}
	cycle() // both batches grow Long once
	if n := testing.AllocsPerRun(1000, cycle); n != 0 {
		t.Errorf("%v allocations per cycle, want 0", n)
	}
}
