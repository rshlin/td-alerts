package indicator

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func samplesDir(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("TDALERTS_SAMPLES")
	if dir == "" {
		dir = filepath.Join("..", "..", "testdata", "twelvedata")
	}
	if _, err := os.Stat(dir); err != nil {
		t.Skipf("samples directory %s is absent; set TDALERTS_SAMPLES", dir)
	}
	return dir
}

type sampleRow map[string]string

func readValues(t *testing.T, path string) []sampleRow {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Values []sampleRow `json:"values"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Values
}

// ascBars reads a time_series sample and returns its bars oldest first with their dates.
func ascBars(t *testing.T, path string) ([]Bar, []string) {
	t.Helper()
	rows := readValues(t, path)
	desc := len(rows) > 1 && rows[0]["datetime"] > rows[1]["datetime"]
	var bars []Bar
	var dates []string
	for i := range rows {
		r := rows[i]
		if desc {
			r = rows[len(rows)-1-i]
		}
		f := func(k string) float64 {
			v, err := strconv.ParseFloat(r[k], 64)
			if err != nil {
				t.Fatal(err)
			}
			return v
		}
		bars = append(bars, Bar{Start: time.Now(), Open: f("open"), High: f("high"), Low: f("low"), Close: f("close")})
		dates = append(dates, r["datetime"])
	}
	return bars, dates
}

// close4 accepts 1e-4 relative error or an absolute error within floor. The API
// computes in single precision, so a value that is the difference of two close
// numbers (macd, a lower band, roc of a flat stretch) carries an absolute error of
// about 1e-7 of the price scale; floor is 1e-5, and 1e-4 for roc, which is in percent.
func close4(got, want, floor float64) bool {
	d := math.Abs(got - want)
	return d <= floor || d <= 1e-4*math.Abs(want)
}

func floorFor(name string) float64 {
	if name == "roc" {
		return 1e-4
	}
	return 1e-5
}

type goldenCase struct {
	file    string
	name    string
	params  map[string]any
	outputs []string
}

var goldenCases = []goldenCase{
	{"sma", "sma", map[string]any{"time_period": 20.0}, []string{"sma"}},
	{"ema", "ema", map[string]any{"time_period": 9.0}, []string{"ema"}},
	{"rsi", "rsi", map[string]any{"time_period": 14.0}, []string{"rsi"}},
	{"roc", "roc", map[string]any{"time_period": 9.0}, []string{"roc"}},
	{"macd", "macd", nil, []string{"macd", "macd_signal", "macd_hist"}},
	{"bbands", "bbands", nil, []string{"upper_band", "middle_band", "lower_band"}},
}

func TestGoldenFirstBars(t *testing.T) {
	dir := filepath.Join(samplesDir(t), "first_bars")
	bars, dates := ascBars(t, filepath.Join(dir, "time_series.json"))
	for _, gc := range goldenCases {
		t.Run(gc.file, func(t *testing.T) {
			// The sample parameters are the catalog defaults except where the case says so.
			params := gc.params
			if gc.name == "ema" { // the first_bars sample uses period 20, the daily one 9
				params = map[string]any{"time_period": 20.0}
			}
			ind, err := New(gc.name, params)
			if err != nil {
				t.Fatal(err)
			}
			want := readValues(t, filepath.Join(dir, gc.file+".json"))
			if len(want) != len(bars) {
				t.Fatalf("%d indicator rows for %d bars", len(want), len(bars))
			}
			for i, bar := range bars {
				ind.Update(bar)
				for _, out := range gc.outputs {
					if want[i]["datetime"] != dates[i] {
						t.Fatalf("row %d: date %s, bar %s", i, want[i]["datetime"], dates[i])
					}
					w, err := strconv.ParseFloat(want[i][out], 64)
					if err != nil {
						t.Fatal(err)
					}
					got, ok := ind.Value(out)
					// The API prints 0 before the first value and for macd_hist on the
					// first macd bar; both are absent here.
					if !ok {
						if w != 0 {
							t.Fatalf("%s bar %d (%s): absent, want %v", out, i+1, dates[i], w)
						}
						continue
					}
					if !close4(got, w, floorFor(gc.name)) {
						t.Fatalf("%s bar %d (%s): got %v, want %v", out, i+1, dates[i], got, w)
					}
				}
			}
			if _, ok := ind.Value(DefaultOutput(gc.name)); !ok {
				t.Error("no value at the end")
			}
		})
	}
}

// firstBar returns the 1-based bar of the first value of out.
func firstBar(t *testing.T, ind Indicator, bars []Bar, out string) int {
	t.Helper()
	for i, b := range bars {
		ind.Update(b)
		if _, ok := ind.Value(out); ok {
			return i + 1
		}
	}
	return 0
}

func TestFirstValueBars(t *testing.T) {
	bars := randomBars(rand.New(rand.NewSource(1)), 100)
	for _, tc := range []struct {
		name   string
		params map[string]any
		out    string
		want   int
	}{
		{"sma", nil, "sma", 9},
		{"ema", map[string]any{"time_period": 5.0}, "ema", 5},
		{"rsi", map[string]any{"time_period": 14.0}, "rsi", 15},
		{"roc", map[string]any{"time_period": 9.0}, "roc", 10},
		{"bbands", nil, "upper_band", 20},
		{"macd", nil, "macd", 33},
		{"macd", nil, "macd_signal", 33},
		{"macd", nil, "macd_hist", 34},
		{"macd", map[string]any{"fast_period": 3.0, "slow_period": 5.0, "signal_period": 1.0}, "macd", 5},
		{"macd", map[string]any{"fast_period": 3.0, "slow_period": 5.0, "signal_period": 1.0}, "macd_hist", 6},
	} {
		ind, err := New(tc.name, tc.params)
		if err != nil {
			t.Fatal(err)
		}
		if got := firstBar(t, ind, bars, tc.out); got != tc.want {
			t.Errorf("%s %s %v: first value on bar %d, want %d", tc.name, tc.out, tc.params, got, tc.want)
		}
	}
}

func TestGoldenDaily(t *testing.T) {
	dir := filepath.Join(samplesDir(t), "daily", "AAPL")
	bars, dates := ascBars(t, filepath.Join(dir, "time_series.json"))
	index := map[string]int{}
	for i, d := range dates {
		index[d] = i
	}
	for _, gc := range goldenCases {
		t.Run(gc.file, func(t *testing.T) {
			ind, err := New(gc.name, gc.params)
			if err != nil {
				t.Fatal(err)
			}
			series := make([]map[string]float64, len(bars))
			for i, b := range bars {
				ind.Update(b)
				series[i] = map[string]float64{}
				for _, out := range gc.outputs {
					if v, ok := ind.Value(out); ok {
						series[i][out] = v
					}
				}
			}
			for _, row := range readValues(t, filepath.Join(dir, gc.file+".json")) {
				i, ok := index[row["datetime"]]
				if !ok {
					continue // before the time series window
				}
				for _, out := range gc.outputs {
					w, _ := strconv.ParseFloat(row[out], 64)
					got, ok := series[i][out]
					if !ok || !close4(got, w, floorFor(gc.name)) {
						t.Fatalf("%s on %s: got %v (present %v), want %v", out, row["datetime"], got, ok, w)
					}
				}
			}
		})
	}
}

func TestNotLocal(t *testing.T) {
	for _, tc := range []struct {
		name   string
		params map[string]any
	}{
		{"adx", nil},
		{"nope", nil},
		{"bbands", map[string]any{"ma_type": "EMA"}},
		{"sma", map[string]any{"time_period": 0.0}},
		{"sma", map[string]any{"time_period": 2.5}},
		{"sma", map[string]any{"series_type": "hl2"}},
		{"sma", map[string]any{"bogus": 1.0}},
	} {
		if _, err := New(tc.name, tc.params); err == nil {
			t.Errorf("New(%s, %v) succeeded", tc.name, tc.params)
		}
	}
}

func TestSeriesTypeAndDefaults(t *testing.T) {
	ind, err := New("sma", map[string]any{"time_period": 2, "series_type": "high"})
	if err != nil {
		t.Fatal(err)
	}
	ind.Update(Bar{High: 4, Close: 100})
	ind.Update(Bar{High: 6, Close: 100})
	if v, ok := ind.Value(""); !ok || v != 5 {
		t.Errorf("sma of highs = %v, %v; want 5", v, ok)
	}
	if _, ok := ind.Value("other"); ok {
		t.Error("unknown output has a value")
	}
	for name, want := range map[string]string{"macd": "macd", "bbands": "upper_band", "rsi": "rsi"} {
		if got := DefaultOutput(name); got != want {
			t.Errorf("DefaultOutput(%s) = %s, want %s", name, got, want)
		}
	}
}

func randomBars(r *rand.Rand, n int) []Bar {
	bars := make([]Bar, n)
	p := 100.0
	for i := range bars {
		p = math.Max(1, p+r.NormFloat64()*3)
		bars[i] = Bar{Open: p + r.Float64(), High: p + 2, Low: p - 2, Close: p}
	}
	return bars
}

// Reference implementations recompute each output from the whole prefix.

func refSMA(x []float64, n int) float64 {
	s := 0.0
	for _, v := range x[len(x)-n:] {
		s += v
	}
	return s / float64(n)
}

func refEMA(x []float64, n int) float64 {
	v := refSMA(x[:n], n)
	for _, c := range x[n:] {
		v += (c - v) * 2 / float64(n+1)
	}
	return v
}

func refRSI(x []float64, n int) float64 {
	var g, l float64
	for i := 1; i <= n; i++ {
		d := x[i] - x[i-1]
		g += math.Max(d, 0)
		l += math.Max(-d, 0)
	}
	g, l = g/float64(n), l/float64(n)
	for i := n + 1; i < len(x); i++ {
		d := x[i] - x[i-1]
		g = (g*float64(n-1) + math.Max(d, 0)) / float64(n)
		l = (l*float64(n-1) + math.Max(-d, 0)) / float64(n)
	}
	return 100 * g / (g + l)
}

func refMACD(x []float64, f, s, sg int) (m, sig float64) {
	line := func(k int) float64 { return refEMA(x[:k], f) - refEMA(x[:k], s) }
	start := max(s, s+sg-2)
	for k := start; k <= len(x); k++ {
		m = line(k)
		if k == start {
			sig = m * 2 / float64(sg+1)
		} else {
			sig += (m - sig) * 2 / float64(sg+1)
		}
	}
	return m, sig
}

func refBands(x []float64, n int, sd float64) (up, mid, lo float64) {
	w := x[len(x)-n:]
	mid = refSMA(x, n)
	v := 0.0
	for _, c := range w {
		v += (c - mid) * (c - mid)
	}
	dev := math.Sqrt(v / float64(n))
	return mid + sd*dev, mid, mid - sd*dev
}

func TestIncrementalEqualsRecomputation(t *testing.T) {
	r := rand.New(rand.NewSource(42))
	for round := range 20 {
		closes := make([]float64, 0, 400)
		bars := randomBars(r, 60+r.Intn(340))
		n := 2 + r.Intn(20)
		sdev := 0.5 + r.Float64()*3
		fast, slow, sig := 2+r.Intn(8), 10+r.Intn(20), 1+r.Intn(12)
		mk := func(name string, p map[string]any) Indicator {
			i, err := New(name, p)
			if err != nil {
				t.Fatal(err)
			}
			return i
		}
		sm := mk("sma", map[string]any{"time_period": n})
		em := mk("ema", map[string]any{"time_period": n})
		rs := mk("rsi", map[string]any{"time_period": n})
		rc := mk("roc", map[string]any{"time_period": n})
		bb := mk("bbands", map[string]any{"time_period": n, "sd": sdev})
		mc := mk("macd", map[string]any{"fast_period": fast, "slow_period": slow, "signal_period": sig})
		for _, b := range bars {
			closes = append(closes, b.Close)
			for _, i := range []Indicator{sm, em, rs, rc, bb, mc} {
				i.Update(b)
			}
			k := len(closes)
			check := func(what string, ind Indicator, out string, want float64, minBars int) {
				got, ok := ind.Value(out)
				if k < minBars {
					if ok {
						t.Fatalf("round %d %s: value on bar %d, before %d", round, what, k, minBars)
					}
					return
				}
				if !ok || math.Abs(got-want) > 1e-7*math.Max(1, math.Abs(want)) {
					t.Fatalf("round %d %s bar %d: got %v (%v), want %v", round, what, k, got, ok, want)
				}
			}
			if k >= n {
				check("sma", sm, "sma", refSMA(closes, n), n)
				u, m, l := refBands(closes, n, sdev)
				check("upper", bb, "upper_band", u, n)
				check("middle", bb, "middle_band", m, n)
				check("lower", bb, "lower_band", l, n)
				check("ema", em, "ema", refEMA(closes, n), n)
			}
			if k >= n+1 {
				check("rsi", rs, "rsi", refRSI(closes, n), n+1)
				check("roc", rc, "roc", (closes[k-1]/closes[k-1-n]-1)*100, n+1)
			}
			if start := max(slow, slow+sig-2); k >= start {
				m, s := refMACD(closes, fast, slow, sig)
				check("macd", mc, "macd", m, start)
				check("signal", mc, "macd_signal", s, start)
				if k > start {
					check("hist", mc, "macd_hist", m-s, start+1)
				}
			}
		}
	}
}

func TestBbandsDefaultIsUpperBand(t *testing.T) {
	ind, err := New("bbands", nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 40 {
		ind.Update(Bar{Close: 100 + float64(i%7)})
	}
	def, ok := ind.Value("")
	up, _ := ind.Value("upper_band")
	mid, _ := ind.Value("middle_band")
	if !ok || def != up || def == mid {
		t.Errorf("default = %v, upper = %v, middle = %v; want the default to be upper_band", def, up, mid)
	}
}

func TestBoundedMemory(t *testing.T) {
	ind, _ := New("bbands", nil)
	b := ind.(*bbands)
	for range 100000 {
		ind.Update(Bar{Close: 100})
	}
	if len(b.win.buf) != 20 {
		t.Errorf("window grew to %d", len(b.win.buf))
	}
	if v, _ := ind.Value("upper_band"); v != 100 {
		t.Errorf("flat series upper band = %v (%s)", v, fmt.Sprint(v))
	}
}

// firstKey is the first key of the first row of an answer's values, other than datetime, in document order.
func firstKey(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Values []json.RawMessage `json:"values"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || len(doc.Values) == 0 {
		t.Fatalf("%s: %v", path, err)
	}
	dec := json.NewDecoder(bytes.NewReader(doc.Values[0]))
	_, _ = dec.Token()
	for dec.More() {
		tok, _ := dec.Token()
		if k := tok.(string); k != "datetime" {
			return k
		}
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			t.Fatal(err)
		}
	}
	t.Fatalf("%s: no output key", path)
	return ""
}

// The default line of the local multi-line indicators is the first key the API answers with.
func TestDefaultOutputIsTheAPIsFirstKey(t *testing.T) {
	dir := samplesDir(t)
	for _, name := range []string{"macd", "bbands"} {
		for _, p := range []string{
			filepath.Join(dir, "daily", "AAPL", name+".json"),
			filepath.Join(dir, "first_bars", name+".json"),
		} {
			if _, err := os.Stat(p); err != nil {
				continue
			}
			if got, want := DefaultOutput(name), firstKey(t, p); got != want {
				t.Errorf("DefaultOutput(%s) = %s, first key of %s is %s", name, got, p, want)
			}
		}
	}
}
