package indicator

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
)

// catalogJSON is a snapshot of GET /technical_indicators. It is metadata for
// validating rules, not a test sample, so it is committed.
//
//go:embed technical_indicators.json
var catalogJSON []byte

// local lists the indicators this package computes itself; every other one is
// fetched from the API.
var local = map[string]bool{"sma": true, "ema": true, "rsi": true, "macd": true, "bbands": true, "roc": true}

// Catalog is the set of indicators the API knows, by lower-case name.
type Catalog struct {
	specs map[string]Spec
}

// Spec describes one indicator of the catalog.
type Spec struct {
	Name       string
	Enabled    bool
	Parameters map[string]Parameter
	// Outputs are the API output names, sorted.
	Outputs []string
	// Local is true when the indicator is computed here from bars, not by the API.
	Local bool
}

// Parameter describes one parameter of an indicator as the API declares it.
type Parameter struct {
	// Type is "int", "float", "string", "bool" or empty when the API gives none.
	Type string `json:"type"`
	// Default is a float64, string or bool as decoded from JSON.
	Default any `json:"default"`
	// Range lists the allowed values of a string parameter.
	Range []string `json:"range"`
	// Min and Max bound a numeric parameter; nil when unbounded.
	Min *float64 `json:"min_range"`
	Max *float64 `json:"max_range"`
}

// LoadCatalog decodes the embedded catalog.
func LoadCatalog() (Catalog, error) {
	var doc struct {
		Data map[string]struct {
			Enable       bool                       `json:"enable"`
			Parameters   map[string]Parameter       `json:"parameters"`
			OutputValues map[string]json.RawMessage `json:"output_values"`
		} `json:"data"`
	}
	if err := json.Unmarshal(catalogJSON, &doc); err != nil {
		return Catalog{}, fmt.Errorf("indicator catalog: %w", err)
	}
	specs := make(map[string]Spec, len(doc.Data))
	for name, d := range doc.Data {
		outputs := make([]string, 0, len(d.OutputValues))
		for o := range d.OutputValues {
			outputs = append(outputs, o)
		}
		slices.Sort(outputs)
		specs[name] = Spec{Name: name, Enabled: d.Enable, Parameters: d.Parameters, Outputs: outputs, Local: local[name]}
	}
	return Catalog{specs: specs}, nil
}

// Lookup returns the indicator with the given name.
func (c Catalog) Lookup(name string) (Spec, bool) {
	s, ok := c.specs[name]
	return s, ok
}
