package service

import (
	"bytes"
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// endpointName is what a field's first segment must look like to become a request path.
var endpointName = regexp.MustCompile(`^[a-z][a-z_]*$`)

// fieldPath splits a field "endpoint.path.in.response" into the endpoint and the path. ok is false when
// the field cannot name a value: no path, an empty segment, or an endpoint that is not a plain name.
func fieldPath(field string) (endpoint string, path []string, ok bool) {
	endpoint, rest, found := strings.Cut(field, ".")
	if !found || !endpointName.MatchString(endpoint) {
		return "", nil, false
	}
	path = strings.Split(rest, ".")
	for _, seg := range path {
		if seg == "" {
			return "", nil, false
		}
	}
	return endpoint, path, true
}

// resolveField finds the number at path in the decoded response of endpoint. The path starts at the
// root of the response. Only statistics also accepts the short form that leaves out its "statistics"
// wrapper (the README's own example); every other endpoint must be spelled from the root.
func resolveField(doc any, endpoint string, path []string) (float64, bool) {
	if v, ok := numberAt(doc, path); ok {
		return v, true
	}
	if endpoint == "statistics" {
		if m, ok := doc.(map[string]any); ok {
			return numberAt(m["statistics"], path)
		}
	}
	return 0, false
}

// numberAt walks path: an object by key, an array by a numeric index.
func numberAt(v any, path []string) (float64, bool) {
	for _, seg := range path {
		switch node := v.(type) {
		case map[string]any:
			next, ok := node[seg]
			if !ok {
				return 0, false
			}
			v = next
		case []any:
			i, err := strconv.Atoi(seg)
			if err != nil || i < 0 || i >= len(node) || seg != strconv.Itoa(i) {
				return 0, false
			}
			v = node[i]
		default:
			return 0, false
		}
	}
	return number(v)
}

// number reads a JSON number or a numeric string; anything else, NaN and infinities are no number.
func number(v any) (float64, bool) {
	var s string
	switch v := v.(type) {
	case json.Number:
		s = v.String()
	case string:
		s = strings.TrimSpace(v)
	default:
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

// decodeJSON decodes with numbers kept as json.Number, so large values lose no digits before parsing.
func decodeJSON(body []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	return dec.Decode(dst)
}
