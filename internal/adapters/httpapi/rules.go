package httpapi

import (
	"bufio"
	"context"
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
	"td-alerts/internal/ports"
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
	rearmNames = []string{domain.Once: "once", domain.Every: "every", domain.Cooldown: "cooldown"}
)

type seriesJSON struct {
	Kind     string `json:"kind"`
	N        int32  `json:"n,omitempty"`
	WindowMS int64  `json:"window_ms,omitempty"`
	Base     string `json:"base,omitempty"`
}

type ruleJSON struct {
	Owner      string     `json:"owner"`
	Symbol     string     `json:"symbol"`
	Series     seriesJSON `json:"series"`
	Mode       string     `json:"mode"`
	Level      *float64   `json:"level"` // nil = missing
	Rearm      string     `json:"rearm"`
	CooldownMS int64      `json:"cooldown_ms,omitempty"`
}

type storedRuleJSON struct {
	ID string `json:"id"`
	ruleJSON
}

type ackJSON struct {
	ID       string            `json:"id"`
	Baseline *float64          `json:"baseline"`
	N        uint64            `json:"n"`
	SymbolN  map[string]uint64 `json:"symbol_n,omitempty"`
}

func encodeAck(ack *domain.RuleAck) ackJSON {
	out := ackJSON{ID: ack.RuleID, N: ack.N, SymbolN: ack.SymbolN}
	if ack.HasBaseline {
		out.Baseline = &ack.Baseline
	}
	return out
}

func (a *api) createRules(w http.ResponseWriter, r *http.Request) {
	rules, err := decodeRules(http.MaxBytesReader(w, r.Body, maxRulesBody), a.TSResolution)
	if err != nil {
		status := http.StatusBadRequest
		if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		writeError(w, status, err)
		return
	}
	// A client that leaves must not stop the change halfway between the store and
	// the engine.
	ctx := context.WithoutCancel(r.Context())
	if err := a.Store.Put(ctx, rules); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	acks, err := a.Rules.CreateRules(ctx, rules)
	if err != nil {
		for _, rule := range rules {
			err = errors.Join(err, a.Store.Delete(ctx, rule.Owner, rule.ID))
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	byID := make(map[string]*domain.RuleAck, len(acks))
	for i := range acks {
		byID[acks[i].RuleID] = &acks[i]
	}
	reply := make([]ackJSON, len(rules))
	for i, rule := range rules {
		ack := byID[rule.ID]
		if ack == nil {
			writeError(w, http.StatusInternalServerError, fmt.Errorf("rule %d: no ack for %s", i, rule.ID))
			return
		}
		reply[i] = encodeAck(ack)
	}
	writeJSON(w, http.StatusOK, map[string]any{"rules": reply})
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
	ctx := context.WithoutCancel(r.Context()) // as in createRules
	owner, id := r.URL.Query().Get("owner"), r.PathValue("id")
	err := a.Store.Delete(ctx, owner, id)
	if errors.Is(err, ports.ErrRuleNotFound) {
		writeError(w, http.StatusNotFound, err)
		return
	}
	var ack domain.RuleAck
	if err == nil {
		ack, err = a.Rules.DeleteRule(ctx, owner, id)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rules": []ackJSON{encodeAck(&ack)}})
}

// decodeRules reads one rule or an array of rules. Errors name the index of the
// rule and the field.
func decodeRules(body io.Reader, tsResolution int64) ([]*domain.Rule, error) {
	in := bufio.NewReader(body)
	isArray, err := startsArray(in)
	if err != nil {
		return nil, err
	}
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
		decoded, err := rule.decode(tsResolution)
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
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected data after the rules")
	}
	if len(rules) == 0 {
		return nil, errors.New("no rules")
	}
	return rules, nil
}

// startsArray skips white space and looks at the first byte of the JSON value.
func startsArray(in *bufio.Reader) (bool, error) {
	for {
		c, err := in.ReadByte()
		if err != nil {
			return false, fmt.Errorf("no rules: %w", err)
		}
		if !strings.ContainsRune(" \t\r\n", rune(c)) {
			return c == '[', in.UnreadByte()
		}
	}
}

func (j *ruleJSON) decode(tsResolution int64) (*domain.Rule, error) {
	series, err := j.Series.decode()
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
		ID: ulid.Make().String(), Owner: j.Owner, Symbol: upperASCII(j.Symbol), Series: series,
		Mode: domain.Mode(mode), Rearm: domain.Rearm(rearm), Cooldown: cooldown,
	}
	if j.Level == nil {
		return nil, errors.New("level: must be given")
	}
	r.Level = *j.Level
	if r.Rearm != domain.Cooldown && cooldown != 0 {
		return nil, fmt.Errorf("cooldown_ms: not used by rearm %q", j.Rearm)
	}
	return r, r.Validate(tsResolution)
}

func (j *seriesJSON) decode() (s domain.SeriesSpec, err error) {
	kind, err := parseName("series.kind", kindNames, j.Kind)
	if err != nil {
		return s, err
	}
	s.Kind, s.N = domain.SeriesKind(kind), j.N
	if s.Window, err = parseMS("series.window_ms", j.WindowMS); err != nil {
		return s, err
	}
	usesN := s.Kind == domain.KindSMA || s.Kind == domain.KindEMA
	usesWindow := s.Kind == domain.KindPctChange || s.Kind == domain.KindVolumeSum
	switch {
	case !usesN && j.N != 0:
		return s, fmt.Errorf("series.n: not used by kind %q", j.Kind)
	case !usesWindow && j.WindowMS != 0:
		return s, fmt.Errorf("series.window_ms: not used by kind %q", j.Kind)
	case s.Kind != domain.KindPctChange && j.Base != "":
		return s, fmt.Errorf("series.base: not used by kind %q", j.Kind)
	}
	if s.Kind == domain.KindPctChange {
		base, err := parseName("series.base", baseNames, j.Base)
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
		Series: seriesJSON{Kind: kindNames[r.Series.Kind], N: r.Series.N, WindowMS: r.Series.Window / nsPerMS},
	}}
	if r.Series.Kind == domain.KindPctChange {
		out.Series.Base = baseNames[r.Series.Base]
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
