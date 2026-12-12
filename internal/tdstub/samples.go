package tdstub

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	dateTimeLayout = "2006-01-02 15:04:05"
	dateLayout     = "2006-01-02"
	rowPrefix      = `{"datetime":"`
)

// Row is one recorded value of a series. Raw is the compact JSON object with "datetime" as its first key.
type Row struct {
	T   time.Time // the datetime of the row on the recorded axis, read as UTC
	Raw string
}

// withDatetime returns the row JSON with its datetime replaced.
func (r Row) withDatetime(dt string) string {
	end := strings.IndexByte(r.Raw[len(rowPrefix):], '"') + len(rowPrefix)
	return rowPrefix + dt + r.Raw[end:]
}

type seriesKey struct{ endpoint, symbol, interval, maType string }

type series struct {
	key      seriesKey
	meta     json.RawMessage
	rows     []Row // newest first
	forex    bool
	intraday bool
	step     time.Duration
	byTime   map[time.Time]int // index into rows, only for 1min time series
	params   map[string]string // meta.indicator without its name: what the recording was computed with
}

type rawKey struct{ endpoint, symbol string }

type rawDoc struct {
	body        []byte
	contentType string
}

// PressRelease is one recorded or injected press release; Raw is its JSON object.
type PressRelease struct {
	ID  string
	T   time.Time
	Raw string
}

type errorBodies struct {
	badKey, badInterval, badParameter, unknownSymbol, unknownSymbolOther []byte
	unknownEndpoint                                                      rawDoc
}

// Samples is the recorded API, loaded once from the samples directory and immutable afterwards.
type Samples struct {
	series  map[seriesKey]*series
	raw     map[rawKey]rawDoc
	news    map[string][]PressRelease
	symbols map[string]bool
	errs    errorBodies
	recEnd  time.Time
}

type indexEntry struct {
	File        string         `json:"file"`
	Endpoint    string         `json:"endpoint"`
	Params      map[string]any `json:"params"`
	Status      int            `json:"status"`
	ContentType string         `json:"contentType"`
}

var intradayStep = map[string]time.Duration{"1min": time.Minute, "5min": 5 * time.Minute, "1h": time.Hour}

// LoadSamples reads index.json and the files it lists from dir. Requests are matched to files by
// endpoint, symbol and interval (and ma_type), never by outputsize.
func LoadSamples(dir string) (*Samples, error) {
	data, err := os.ReadFile(filepath.Join(dir, "index.json"))
	if err != nil {
		return nil, fmt.Errorf("read samples index: %w", err)
	}
	var index []indexEntry
	if err := json.Unmarshal(data, &index); err != nil {
		return nil, fmt.Errorf("parse samples index: %w", err)
	}
	sm := &Samples{
		series:  map[seriesKey]*series{},
		raw:     map[rawKey]rawDoc{},
		news:    map[string][]PressRelease{},
		symbols: map[string]bool{},
	}
	for _, e := range index {
		if err := sm.add(dir, e); err != nil {
			return nil, fmt.Errorf("load %s: %w", e.File, err)
		}
	}
	if err := sm.finish(); err != nil {
		return nil, err
	}
	return sm, nil
}

func (sm *Samples) add(dir string, e indexEntry) error {
	switch {
	case strings.HasPrefix(e.File, "stream/"), strings.HasPrefix(e.File, "quirks/"):
		return nil // quirks are test oracles, not replay material
	}
	body, err := os.ReadFile(filepath.Join(dir, e.File))
	if err != nil {
		return err
	}
	if strings.HasPrefix(e.File, "errors/") {
		sm.addError(e.File, body, e.ContentType)
		return nil
	}
	if e.Status != 200 {
		return nil
	}
	symbol := SymbolKey(fmt.Sprint(e.Params["symbol"]))
	if e.Params["symbol"] == nil {
		symbol = ""
	}
	if symbol != "" {
		sm.symbols[symbol] = true
	}
	var doc struct {
		Meta          json.RawMessage   `json:"meta"`
		Values        []json.RawMessage `json:"values"`
		PressReleases []json.RawMessage `json:"press_releases"`
		Pagination    json.RawMessage   `json:"pagination"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return err
	}
	switch {
	case doc.Values != nil:
		return sm.addSeries(e, symbol, doc.Meta, doc.Values)
	case doc.Pagination != nil:
		for _, raw := range doc.PressReleases {
			pr, err := parsePressRelease(raw)
			if err != nil {
				return err
			}
			sm.addNews(symbol, pr)
		}
		return nil
	default:
		k := rawKey{e.Endpoint, symbol}
		if _, dup := sm.raw[k]; !dup {
			sm.raw[k] = rawDoc{body: body, contentType: e.ContentType}
		}
		return nil
	}
}

func (sm *Samples) addError(file string, body []byte, contentType string) {
	switch filepath.Base(file) {
	case "bad_key.json":
		sm.errs.badKey = body
	case "bad_interval.json":
		sm.errs.badInterval = body
	case "bad_parameter.json":
		sm.errs.badParameter = body
	case "unknown_symbol.json":
		sm.errs.unknownSymbol = body
	case "unknown_symbol_earnings.json":
		sm.errs.unknownSymbolOther = body
	case "unknown_endpoint.txt":
		sm.errs.unknownEndpoint = rawDoc{body: body, contentType: contentType}
	}
}

func (sm *Samples) addSeries(e indexEntry, symbol string, meta json.RawMessage, values []json.RawMessage) error {
	var m struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(meta, &m)
	key := seriesKey{endpoint: e.Endpoint, symbol: symbol, interval: fmt.Sprint(e.Params["interval"])}
	if v, ok := e.Params["ma_type"]; ok {
		key.maType = strings.ToUpper(fmt.Sprint(v))
	}
	if _, dup := sm.series[key]; dup {
		return nil
	}
	se := &series{key: key, meta: meta, forex: m.Type == "Physical Currency", params: indicatorParams(meta)}
	se.step, se.intraday = intradayStep[key.interval]
	for _, v := range values {
		row, err := parseRow(v)
		if err != nil {
			return err
		}
		se.rows = append(se.rows, row)
	}
	slices.SortStableFunc(se.rows, func(a, b Row) int { return b.T.Compare(a.T) })
	sm.series[key] = se
	return nil
}

func parseRow(raw json.RawMessage) (Row, error) {
	s := string(raw)
	if !strings.HasPrefix(s, rowPrefix) {
		return Row{}, fmt.Errorf("row does not start with datetime: %.40s", s)
	}
	end := strings.IndexByte(s[len(rowPrefix):], '"')
	if end < 0 {
		return Row{}, fmt.Errorf("unterminated datetime: %.40s", s)
	}
	t, err := parseTime(s[len(rowPrefix) : len(rowPrefix)+end])
	if err != nil {
		return Row{}, err
	}
	return Row{T: t, Raw: s}, nil
}

func parsePressRelease(raw json.RawMessage) (PressRelease, error) {
	var p struct {
		ID       string `json:"id"`
		Datetime string `json:"datetime"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return PressRelease{}, err
	}
	t, err := parseTime(p.Datetime)
	if err != nil {
		return PressRelease{}, err
	}
	return PressRelease{ID: p.ID, T: t, Raw: string(raw)}, nil
}

func (sm *Samples) addNews(symbol string, pr PressRelease) {
	for _, have := range sm.news[symbol] {
		if have.ID == pr.ID {
			return
		}
	}
	sm.news[symbol] = append(sm.news[symbol], pr)
}

func (sm *Samples) finish() error {
	for _, list := range sm.news {
		slices.SortStableFunc(list, func(a, b PressRelease) int { return b.T.Compare(a.T) })
	}
	for _, se := range sm.series {
		if se.key.endpoint == "time_series" && se.key.interval == "1min" && len(se.rows) > 0 {
			se.byTime = make(map[time.Time]int, len(se.rows))
			for i, r := range se.rows {
				se.byTime[r.T] = i
			}
			if end := se.rows[0].T.Add(time.Minute); end.After(sm.recEnd) {
				sm.recEnd = end
			}
		}
	}
	if sm.recEnd.IsZero() {
		return fmt.Errorf("samples hold no 1min time series, cannot tell where the recording ends")
	}
	if len(sm.errs.badKey) == 0 || len(sm.errs.unknownSymbol) == 0 || len(sm.errs.unknownEndpoint.body) == 0 ||
		len(sm.errs.badInterval) == 0 || len(sm.errs.badParameter) == 0 || len(sm.errs.unknownSymbolOther) == 0 {
		return fmt.Errorf("samples lack some of the recorded error bodies under errors/")
	}
	return nil
}

// RecordingEnd is the close of the newest recorded 1min bar (UTC).
func (sm *Samples) RecordingEnd() time.Time { return sm.recEnd }

// parseTime reads the datetime formats of the API and of request parameters, as UTC.
func parseTime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	for _, layout := range []string{dateTimeLayout, dateLayout, "2006-01-02T15:04:05Z", "2006-01-02T15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, time.UTC); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognised datetime %q", s)
}

// indicatorParams reads meta.indicator (time_period, series_type, sd, ma_type...) as lower-case strings.
func indicatorParams(meta json.RawMessage) map[string]string {
	var m struct {
		Indicator map[string]any `json:"indicator"`
	}
	_ = json.Unmarshal(meta, &m)
	out := map[string]string{}
	for k, v := range m.Indicator {
		if k != "name" {
			b, _ := json.Marshal(v)
			out[k] = strings.ToLower(strings.Trim(string(b), `"`))
		}
	}
	return out
}
