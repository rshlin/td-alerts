package indicator

import (
	"slices"
	"testing"
)

func TestCatalogMarksLocalIndicators(t *testing.T) {
	c, err := LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	outputs := map[string][]string{
		"sma":    {"sma"},
		"ema":    {"ema"},
		"rsi":    {"rsi"},
		"macd":   {"macd", "macd_hist", "macd_signal"},
		"bbands": {"lower_band", "middle_band", "upper_band"},
		"roc":    {"roc"},
	}
	for name, want := range outputs {
		s, ok := c.Lookup(name)
		if !ok || !s.Local || !s.Enabled {
			t.Errorf("%s: found %v, local %v, enabled %v; want all true", name, ok, s.Local, s.Enabled)
			continue
		}
		if !slices.Equal(s.Outputs, want) {
			t.Errorf("%s outputs = %v, want %v", name, s.Outputs, want)
		}
	}
	if s, ok := c.Lookup("adx"); !ok || s.Local {
		t.Errorf("adx: found %v, local %v; want an API indicator", ok, s.Local)
	}
	if _, ok := c.Lookup("nope"); ok {
		t.Error("unknown indicator found")
	}
}

func TestCatalogDecodesParameters(t *testing.T) {
	c, err := LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	macd, _ := c.Lookup("macd")
	slow := macd.Parameters["slow_period"]
	if slow.Type != "int" || slow.Default != float64(26) || slow.Min == nil || *slow.Min != 1 || slow.Max != nil {
		t.Errorf("macd slow_period = %+v", slow)
	}
	bb, _ := c.Lookup("bbands")
	if sd := bb.Parameters["sd"]; sd.Max == nil || *sd.Max != 50 {
		t.Errorf("bbands sd = %+v", sd)
	}
	if mt := bb.Parameters["ma_type"]; mt.Default != "SMA" || !slices.Contains(mt.Range, "EMA") {
		t.Errorf("bbands ma_type = %+v", mt)
	}
}
