package httpapi

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strings"

	"github.com/oklog/ulid/v2"

	"td-alerts/internal/domain"
)

const (
	maxRulesPerRequest = 100_000
	maxRulesBody       = 64 << 20
	nsPerMS            = 1_000_000
)

// The names of the enums in JSON, indexed by value.
var (
	kindNames = []string{
		domain.KindLast: "last", domain.KindPctChange: "pct_change", domain.KindSMA: "sma",
		domain.KindEMA: "ema", domain.KindVolumeSum: "volume_sum",
	}
	baseNames = []string{
		domain.BaseMin: "min", domain.BaseMax: "max", domain.BaseFirst: "first", domain.BaseExact: "exact",
	}
	modeNames = []string{
		domain.CrossAny: "crosses", domain.CrossUp: "crosses_up", domain.CrossDown: "crosses_down",
		domain.IsAbove: "is_above", domain.IsBelow: "is_below",
	}
	opNames    = []string{domain.Diff: "diff", domain.Ratio: "ratio"}
	sideNames  = []string{"below", "above"} // indexed by domain.Condition.Above
	rearmNames = []string{domain.Once: "once", domain.Every: "every", domain.Cooldown: "cooldown"}
)

type seriesJSON struct {
	Kind     string `json:"kind"`
	N        int32  `json:"n,omitempty"`
	WindowMS int64  `json:"window_ms,omitempty"`
	Base     string `json:"base,omitempty"`
}

type pairJSON struct {
	Op     string          `json:"op"`
	Symbol string          `json:"symbol"`
	Series seriesJSON      `json:"series"`
	Pair   json.RawMessage `json:"pair,omitempty"` // only to refuse it
}

type conditionJSON struct {
	Series seriesJSON `json:"series"`
	Mode   string     `json:"mode"`
	Level  *float64   `json:"level"` // nil = missing
}

type ruleJSON struct {
	Owner      string          `json:"owner"`
	Symbol     string          `json:"symbol"`
	Series     seriesJSON      `json:"series"`
	Pair       *pairJSON       `json:"pair,omitempty"`
	Mode       string          `json:"mode"`
	Level      *float64        `json:"level"` // nil = missing
	Rearm      string          `json:"rearm"`
	CooldownMS int64           `json:"cooldown_ms,omitempty"`
	All        []conditionJSON `json:"all,omitempty"`
}

type storedRuleJSON struct {
	ID string `json:"id"`
	ruleJSON
}

type ackJSON struct {
	ID       string            `json:"id"`
	Baseline *float64          `json:"baseline"`
	N        uint64            `json:"n"`
	OtherN   *uint64           `json:"other_n,omitempty"` // only of a pair rule
	Symbols  *int              `json:"symbols,omitempty"` // only of a wildcard rule
	SymbolN  map[string]uint64 `json:"symbol_n,omitzero"` // only on request
}

// wantsSymbolN tells whether the acks shall name every symbol of a wildcard rule. With a
// million symbols that is tens of megabytes per rule.
func wantsSymbolN(r *http.Request) bool { return r.URL.Query().Get("symbol_n") == "1" }

func encodeAck(ack *domain.RuleAck, withSymbolN bool) ackJSON {
	out := ackJSON{ID: ack.RuleID, N: ack.N}
	if ack.HasOther {
		out.OtherN = &ack.OtherN
	}
	if ack.SymbolN != nil {
		symbols := len(ack.SymbolN)
		out.Symbols = &symbols
		if withSymbolN {
			out.SymbolN = ack.SymbolN
		}
	}
	if ack.HasBaseline {
		out.Baseline = &ack.Baseline
	}
	return out
}

func (a *api) createRules(w http.ResponseWriter, r *http.Request) {
	hash := sha256.New()
	rules, err := decodeRules(io.TeeReader(http.MaxBytesReader(w, r.Body, maxRulesBody), hash), a.Limits)
	if err != nil {
		status := http.StatusBadRequest
		if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		writeError(w, status, err)
		return
	}
	ctx, withSymbolN := context.WithoutCancel(r.Context()), wantsSymbolN(r)
	create := func() (reply, bool) {
		defer a.release()
		return a.create(ctx, rules, withSymbolN)
	}
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		a.serve(w, r, digest{}, func() *change { return nil }, func() (*change, bool) {
			c := newChange()
			go func() {
				out, _ := create()
				c.finish(out)
			}()
			return c, true
		})
		return
	}
	// A batch belongs to the owner of its first rule. A header cannot contain the NUL,
	// so different pairs of key and owner stay different.
	id, sum := sha256.Sum256([]byte(key+"\x00"+rules[0].Owner)), digest(hash.Sum(nil))
	a.serve(w, r, sum, func() *change { return a.keys.get(id) },
		func() (*change, bool) { return a.keys.do(id, sum, create) })
}

func (a *api) listRules(w http.ResponseWriter, r *http.Request) {
	rules, err := a.Store.List(r.Context(), r.URL.Query().Get("owner"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	reply := make([]storedRuleJSON, len(rules))
	for i, rule := range rules {
		reply[i] = encodeRule(rule)
	}
	writeJSON(w, http.StatusOK, map[string]any{"rules": reply})
}

func (a *api) deleteRule(w http.ResponseWriter, r *http.Request) {
	key := ruleKey{r.URL.Query().Get("owner"), r.PathValue("id")}
	a.serve(w, r, digest{}, func() *change { return a.deletion(key) },
		func() (*change, bool) {
			return a.startDelete(context.WithoutCancel(r.Context()), key, wantsSymbolN(r))
		})
}

// decodeRules reads one rule or an array of rules. Errors name the index of the
// rule and the field.
func decodeRules(body io.Reader, limits domain.Limits) ([]*domain.Rule, error) {
	in := bufio.NewReader(body)
	first, err := peekValue(in)
	if err != nil {
		return nil, fmt.Errorf("no rules: %w", err)
	}
	isArray := first == '['
	dec := json.NewDecoder(in)
	dec.DisallowUnknownFields()
	if isArray {
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
	}
	var rules []*domain.Rule
	for isArray && dec.More() || !isArray && len(rules) == 0 {
		if len(rules) == maxRulesPerRequest {
			return nil, fmt.Errorf("more than %d rules in one request", maxRulesPerRequest)
		}
		var rule ruleJSON
		if err := dec.Decode(&rule); err != nil {
			if wrongType := (*json.UnmarshalTypeError)(nil); errors.As(err, &wrongType) && wrongType.Field != "" {
				err = fmt.Errorf("%s: unexpected %s", wrongType.Field, wrongType.Value)
			}
			return nil, fmt.Errorf("rule %d: %w", len(rules), err)
		}
		decoded, err := rule.decode(limits)
		if err != nil {
			return nil, fmt.Errorf("rule %d: %w", len(rules), err)
		}
		rules = append(rules, decoded)
	}
	if isArray {
		if _, err := dec.Token(); err != nil {
			return nil, fmt.Errorf("end of the array: %w", err)
		}
	}
	// dec.Token would take quadratic time for a long run of white space.
	switch _, err := peekValue(bufio.NewReader(io.MultiReader(dec.Buffered(), in))); {
	case err == nil:
		return nil, errors.New("unexpected data after the rules")
	case !errors.Is(err, io.EOF):
		return nil, err
	}
	if len(rules) == 0 {
		return nil, errors.New("no rules")
	}
	return rules, nil
}

// peekValue skips white space and returns the first byte of the JSON value after it.
func peekValue(in *bufio.Reader) (byte, error) {
	for {
		c, err := in.ReadByte()
		if err != nil {
			return 0, err
		}
		if c != ' ' && c != '\t' && c != '\r' && c != '\n' {
			return c, in.UnreadByte()
		}
	}
}

func (j *ruleJSON) decode(limits domain.Limits) (*domain.Rule, error) {
	series, err := j.Series.decode("series")
	if err != nil {
		return nil, err
	}
	pair, err := j.Pair.decode()
	if err != nil {
		return nil, err
	}
	mode, err := parseName("mode", modeNames, j.Mode)
	if err != nil {
		return nil, err
	}
	rearm, err := parseName("rearm", rearmNames, j.Rearm)
	if err != nil {
		return nil, err
	}
	cooldown, err := parseMS("cooldown_ms", j.CooldownMS)
	if err != nil {
		return nil, err
	}
	r := &domain.Rule{
		ID: ulid.Make().String(), Owner: j.Owner, Symbol: upperASCII(j.Symbol), Series: series, Pair: pair,
		Mode: domain.Mode(mode), Rearm: domain.Rearm(rearm), Cooldown: cooldown,
	}
	if j.Level == nil {
		return nil, errors.New("level: must be given")
	}
	r.Level = *j.Level
	for i := range j.All {
		c, err := j.All[i].decode(fmt.Sprintf("all[%d]", i))
		if err != nil {
			return nil, err
		}
		r.All = append(r.All, c)
	}
	if r.Rearm != domain.Cooldown && cooldown != 0 {
		return nil, fmt.Errorf("cooldown_ms: not used by rearm %q", j.Rearm)
	}
	if err := r.Validate(limits); err != nil {
		field, problem, _ := strings.Cut(err.Error(), ": ")
		if field == "cooldown" || strings.HasSuffix(field, ".window") {
			field += "_ms"
		}
		return nil, fmt.Errorf("%s: %s", field, problem)
	}
	return r, nil
}

func (j *pairJSON) decode() (*domain.PairSpec, error) {
	if j == nil {
		return nil, nil
	}
	if j.Pair != nil {
		return nil, errors.New("pair.pair: a pair of a pair is not supported")
	}
	op, err := parseName("pair.op", opNames, j.Op)
	if err != nil {
		return nil, err
	}
	other, err := j.Series.decode("pair.series")
	if err != nil {
		return nil, err
	}
	return &domain.PairSpec{Op: domain.PairOp(op), OtherSymbol: upperASCII(j.Symbol), Other: other}, nil
}

func (j *conditionJSON) decode(field string) (c domain.Condition, err error) {
	if c.Series, err = j.Series.decode(field + ".series"); err != nil {
		return c, err
	}
	side, err := parseName(field+".mode", sideNames, j.Mode)
	if err != nil {
		return c, err
	}
	if j.Level == nil {
		return c, fmt.Errorf("%s.level: must be given", field)
	}
	c.Above, c.Level = side == 1, *j.Level
	return c, nil
}

// decode names the series field in its errors.
func (j *seriesJSON) decode(field string) (s domain.SeriesSpec, err error) {
	kind, err := parseName(field+".kind", kindNames, j.Kind)
	if err != nil {
		return s, err
	}
	s.Kind, s.N = domain.SeriesKind(kind), j.N
	if s.Window, err = parseMS(field+".window_ms", j.WindowMS); err != nil {
		return s, err
	}
	usesN := s.Kind == domain.KindSMA || s.Kind == domain.KindEMA
	usesWindow := s.Kind == domain.KindPctChange || s.Kind == domain.KindVolumeSum
	switch {
	case !usesN && j.N != 0:
		return s, fmt.Errorf("%s.n: not used by kind %q", field, j.Kind)
	case !usesWindow && j.WindowMS != 0:
		return s, fmt.Errorf("%s.window_ms: not used by kind %q", field, j.Kind)
	case s.Kind != domain.KindPctChange && j.Base != "":
		return s, fmt.Errorf("%s.base: not used by kind %q", field, j.Kind)
	}
	if s.Kind == domain.KindPctChange {
		base, err := parseName(field+".base", baseNames, j.Base)
		if err != nil {
			return s, err
		}
		s.Base = domain.BaseKind(base)
	}
	return s, nil
}

func encodeRule(r *domain.Rule) storedRuleJSON {
	out := storedRuleJSON{ID: r.ID, ruleJSON: ruleJSON{
		Owner: r.Owner, Symbol: r.Symbol, Mode: modeNames[r.Mode], Level: &r.Level,
		Rearm: rearmNames[r.Rearm], CooldownMS: r.Cooldown / nsPerMS,
		Series: encodeSeries(r.Series),
	}}
	if p := r.Pair; p != nil {
		out.Pair = &pairJSON{Op: opNames[p.Op], Symbol: p.OtherSymbol, Series: encodeSeries(p.Other)}
	}
	for i := range r.All {
		c := &r.All[i]
		side := sideNames[0]
		if c.Above {
			side = sideNames[1]
		}
		out.All = append(out.All, conditionJSON{Series: encodeSeries(c.Series), Mode: side, Level: &c.Level})
	}
	return out
}

func encodeSeries(s domain.SeriesSpec) seriesJSON {
	out := seriesJSON{Kind: kindNames[s.Kind], N: s.N, WindowMS: s.Window / nsPerMS}
	if s.Kind == domain.KindPctChange {
		out.Base = baseNames[s.Base]
	}
	return out
}

func parseName(field string, names []string, s string) (int, error) {
	i := slices.Index(names, s)
	if i < 0 {
		return 0, fmt.Errorf("%s: %q is not one of %s", field, s, strings.Join(names, ", "))
	}
	return i, nil
}

func parseMS(field string, ms int64) (ns int64, err error) {
	if ms < 0 || ms > math.MaxInt64/nsPerMS {
		return 0, fmt.Errorf("%s: out of range", field)
	}
	return ms * nsPerMS, nil
}

// upperASCII matches domain.Batch.SetSymbol, which leaves other letters alone.
func upperASCII(s string) string {
	return strings.Map(func(c rune) rune {
		if 'a' <= c && c <= 'z' {
			return c - ('a' - 'A')
		}
		return c
	}, s)
}
