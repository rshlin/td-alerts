package tdstub

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// WSBar is one recorded 1min bar; Time is the start of the minute (UTC).
type WSBar struct {
	Time                   time.Time
	Open, High, Low, Close float64
}

// WSSeries is a recorded 1min series in ascending time order.
type WSSeries struct {
	Bars     []WSBar
	Decimals int // price precision, taken from the recorded values
}

// WSInstrument describes a symbol the stream accepts.
type WSInstrument struct {
	Symbol        string
	Exchange      string // as in subscribe-status, e.g. "PHYSICAL CURRENCY"
	Type          string // API form, e.g. "DIGITAL_CURRENCY"
	CurrencyBase  string // empty: derived from the symbol
	CurrencyQuote string
}

// WSSource is everything the stream needs: the symbols it knows and the recorded
// series (keyed by symbol) that prices come from. A symbol without a series gets
// prices synthesised from the nearest recorded series.
type WSSource struct {
	Instruments []WSInstrument
	Series      map[string]*WSSeries
}

func typeDisplay(apiType string) string {
	words := strings.Fields(strings.ReplaceAll(strings.ToLower(apiType), "_", " "))
	for i, w := range words {
		words[i] = strings.ToUpper(w[:1]) + w[1:]
	}
	return strings.Join(words, " ")
}

func typeAPI(display string) string {
	return strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(display), " ", "_"))
}

// LoadWSSource reads the recorded samples under dir: the 1min series of every
// intraday/<symbol>/1min and the symbol catalogue from the stream recordings.
func LoadWSSource(dir string) (*WSSource, error) {
	src := &WSSource{Series: map[string]*WSSeries{}}
	index := map[string]int{}
	upsert := func(in WSInstrument) {
		i, ok := index[in.Symbol]
		if !ok {
			index[in.Symbol] = len(src.Instruments)
			src.Instruments = append(src.Instruments, in)
			return
		}
		cur := &src.Instruments[i]
		if cur.Exchange == "" {
			cur.Exchange = in.Exchange
		}
		if cur.Type == "" {
			cur.Type = in.Type
		}
		if cur.CurrencyBase == "" {
			cur.CurrencyBase = in.CurrencyBase
		}
		if cur.CurrencyQuote == "" {
			cur.CurrencyQuote = in.CurrencyQuote
		}
	}

	paths, err := filepath.Glob(filepath.Join(dir, "intraday", "*", "1min", "time_series.json"))
	if err != nil {
		return nil, err
	}
	for _, p := range paths {
		meta, series, err := readWSSeries(p)
		if err != nil {
			return nil, err
		}
		src.Series[meta.Symbol] = series
		upsert(meta)
	}

	for _, name := range []string{"ticks.ndjson", "large_subscription.ndjson"} {
		if err := readWSCatalog(filepath.Join(dir, "stream", name), upsert); err != nil {
			return nil, err
		}
	}
	if len(src.Series) == 0 {
		return nil, fmt.Errorf("tdstub: no 1min series under %s", dir)
	}
	return src, nil
}

func readWSSeries(path string) (WSInstrument, *WSSeries, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return WSInstrument{}, nil, err
	}
	var doc struct {
		Meta struct {
			Symbol        string `json:"symbol"`
			CurrencyBase  string `json:"currency_base"`
			CurrencyQuote string `json:"currency_quote"`
			Exchange      string `json:"exchange"`
			Type          string `json:"type"`
		} `json:"meta"`
		Values []struct {
			Datetime string `json:"datetime"`
			Open     string `json:"open"`
			High     string `json:"high"`
			Low      string `json:"low"`
			Close    string `json:"close"`
		} `json:"values"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return WSInstrument{}, nil, fmt.Errorf("tdstub: %s: %w", path, err)
	}
	series := &WSSeries{Bars: make([]WSBar, 0, len(doc.Values))}
	// The file is newest first; the series is ascending.
	for i := len(doc.Values) - 1; i >= 0; i-- {
		v := doc.Values[i]
		t, err := time.ParseInLocation("2006-01-02 15:04:05", v.Datetime, time.UTC)
		if err != nil {
			return WSInstrument{}, nil, fmt.Errorf("tdstub: %s: %w", path, err)
		}
		var nums [4]float64
		for j, s := range []string{v.Open, v.High, v.Low, v.Close} {
			if nums[j], err = strconv.ParseFloat(s, 64); err != nil {
				return WSInstrument{}, nil, fmt.Errorf("tdstub: %s: %w", path, err)
			}
			if dot := strings.IndexByte(s, '.'); dot >= 0 && len(s)-dot-1 > series.Decimals {
				series.Decimals = len(s) - dot - 1
			}
		}
		series.Bars = append(series.Bars, WSBar{Time: t, Open: nums[0], High: nums[1], Low: nums[2], Close: nums[3]})
	}
	return WSInstrument{
		Symbol: doc.Meta.Symbol, Exchange: doc.Meta.Exchange, Type: typeAPI(doc.Meta.Type),
		CurrencyBase: doc.Meta.CurrencyBase, CurrencyQuote: doc.Meta.CurrencyQuote,
	}, series, nil
}

// readWSCatalog collects symbols (with exchange and type) from the recorded
// subscribe-status and price messages.
func readWSCatalog(path string, upsert func(WSInstrument)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var line struct {
			Message struct {
				Event         string `json:"event"`
				Symbol        string `json:"symbol"`
				CurrencyBase  string `json:"currency_base"`
				CurrencyQuote string `json:"currency_quote"`
				Exchange      string `json:"exchange"`
				Type          string `json:"type"`
				Success       []struct {
					Symbol, Exchange, Type string
				} `json:"success"`
				Fails []struct {
					Symbol, Exchange, Type string
				} `json:"fails"`
			} `json:"message"`
		}
		if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
			return fmt.Errorf("tdstub: %s: %w", path, err)
		}
		m := line.Message
		switch m.Event {
		case "subscribe-status":
			for _, e := range append(m.Success, m.Fails...) {
				if e.Exchange != "" && e.Type != "" { // the unknown symbol carries neither
					upsert(WSInstrument{Symbol: e.Symbol, Exchange: e.Exchange, Type: e.Type})
				}
			}
		case "price":
			upsert(WSInstrument{
				Symbol: m.Symbol, CurrencyBase: m.CurrencyBase, CurrencyQuote: m.CurrencyQuote,
				Exchange: m.Exchange, Type: typeAPI(m.Type),
			})
		}
	}
	return sc.Err()
}
