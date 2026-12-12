package condition

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"td-alerts/app/indicator"
)

// Error is a validation error of a condition. Path names the element, for example
// "condition.all[1].right"; Reason says what is wrong and how to fix it.
type Error struct {
	Path   string
	Reason string
}

// Error returns "path: reason".
func (e *Error) Error() string { return e.Path + ": " + e.Reason }

func errorf(path, format string, args ...any) *Error {
	return &Error{Path: path, Reason: fmt.Sprintf(format, args...)}
}

// root is the path of the condition in a rule.
const root = "condition"

// Parser parses and validates conditions against the indicator catalog.
type Parser struct {
	catalog indicator.Catalog
	// names are the enabled indicators; local the ones computed from bars.
	names, local []string
}

// NewParser returns a parser that validates indicators against the catalog.
func NewParser(catalog indicator.Catalog) *Parser {
	p := &Parser{catalog: catalog, names: catalog.Names()}
	for _, name := range p.names {
		if spec, _ := catalog.Lookup(name); spec.Local {
			p.local = append(p.local, name)
		}
	}
	return p
}

// Parse parses the JSON of a rule's condition. It returns an *Error naming the
// first problem by its path, for example `condition.all[1].right: missing`.
func (p *Parser) Parse(raw json.RawMessage) (*Condition, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || jsonKind(raw) == "null" {
		return nil, errorf(root, "missing")
	}
	if !json.Valid(raw) {
		return nil, errorf(root, "not valid JSON")
	}
	var ops []operand
	n, err := p.parseNode(root, raw, &ops)
	if err != nil {
		return nil, err
	}
	class, err := classify(ops)
	if err != nil {
		return nil, err
	}
	c := &Condition{root: n, class: class}
	for _, o := range ops {
		if o.key != "" && !slices.Contains(c.operands, o.key) {
			c.operands = append(c.operands, o.key)
		}
	}
	return c, nil
}

// conditionKeys are the keys a condition object may have, by kind.
var conditionKeys = []string{"all", "any", "news", "left", "op", "right"}

func (p *Parser) parseNode(path string, raw json.RawMessage, ops *[]operand) (node, error) {
	obj, err := object(path, raw)
	if err != nil {
		return nil, err
	}
	keys := sortedKeys(obj)
	for _, k := range keys {
		if !slices.Contains(conditionKeys, k) {
			return nil, errorf(path, "unknown key %q; allowed: %s", k, strings.Join(conditionKeys, ", "))
		}
	}
	var kinds []string
	for _, k := range []string{"all", "any", "news"} {
		if _, ok := obj[k]; ok {
			kinds = append(kinds, k)
		}
	}
	for _, k := range []string{"left", "op", "right"} {
		if _, ok := obj[k]; ok {
			kinds = append(kinds, "comparison")
			break
		}
	}
	switch len(kinds) {
	case 0:
		return nil, errorf(path, "empty; use all, any, news or a comparison (left, op, right)")
	case 1:
	default:
		return nil, errorf(path, "mixes %s and %s; a condition is one of all, any, news or a comparison (left, op, right), so wrap them in all or any",
			describeKind(kinds[0]), describeKind(kinds[1]))
	}
	switch kinds[0] {
	case "all", "any":
		return p.parseGroup(path+"."+kinds[0], kinds[0], obj[kinds[0]], ops)
	case "news":
		return p.parseNews(path+".news", obj["news"], ops)
	}
	return p.parseComparison(path, obj, ops)
}

func describeKind(kind string) string {
	if kind == "comparison" {
		return "a comparison (left, op, right)"
	}
	return fmt.Sprintf("%q", kind)
}

func (p *Parser) parseGroup(path, kind string, raw json.RawMessage, ops *[]operand) (node, error) {
	if k := jsonKind(raw); k != "array" {
		return nil, errorf(path, "must be an array of conditions, got %s", k)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, errorf(path, "must be an array of conditions")
	}
	if len(items) == 0 {
		return nil, errorf(path, "must not be empty; give at least one condition")
	}
	children := make([]node, len(items))
	for i, item := range items {
		child, err := p.parseNode(fmt.Sprintf("%s[%d]", path, i), item, ops)
		if err != nil {
			return nil, err
		}
		children[i] = child
	}
	if kind == "all" {
		return allNode(children), nil
	}
	return anyNode(children), nil
}

func (p *Parser) parseComparison(path string, obj map[string]json.RawMessage, ops *[]operand) (node, error) {
	var c comparison
	var err error
	if c.left, err = p.parseOperandAt(path+".left", obj, "left"); err != nil {
		return nil, err
	}
	opRaw, ok := obj["op"]
	if !ok {
		return nil, errorf(path+".op", "missing; use %s", oneOf(operatorNames()))
	}
	name, err := str(path+".op", opRaw)
	if err != nil {
		return nil, err
	}
	if c.op, ok = lookupOperator(name); !ok {
		return nil, errorf(path+".op", "%q is not supported; use %s", name, oneOf(operatorNames()))
	}
	if c.right, err = p.parseOperandAt(path+".right", obj, "right"); err != nil {
		return nil, err
	}
	*ops = append(*ops, c.left, c.right)
	return c, nil
}

func (p *Parser) parseOperandAt(path string, obj map[string]json.RawMessage, key string) (operand, error) {
	raw, ok := obj[key]
	if !ok {
		return operand{}, errorf(path, "missing")
	}
	return p.parseOperand(path, raw)
}

// MaxNewsAgeHours caps a news leaf's max_age_hours. A symbol's press releases are read with one
// request for all its rules from the earliest start, so one rule reaching far back would make every
// poll of the symbol read (and pay for) years of pages.
const MaxNewsAgeHours = 720

func (p *Parser) parseNews(path string, raw json.RawMessage, ops *[]operand) (node, error) {
	obj, err := object(path, raw)
	if err != nil {
		return nil, err
	}
	if err := onlyKeys(path, obj, "max_age_hours"); err != nil {
		return nil, err
	}
	desc := Operand{Kind: KindNews}
	if v, ok := obj["max_age_hours"]; ok {
		hours, err := number(path+".max_age_hours", v)
		if err != nil {
			return nil, err
		}
		if hours < 0 {
			return nil, errorf(path+".max_age_hours", "%s is negative; use 0 or more hours", formatNumber(hours))
		}
		if hours > MaxNewsAgeHours {
			return nil, errorf(path+".max_age_hours", "%s is more than %d; use at most %d hours (30 days)",
				formatNumber(hours), MaxNewsAgeHours, MaxNewsAgeHours)
		}
		desc.MaxAgeHours = hours
	}
	o := operand{desc: desc, key: desc.Key(), class: ClassDaily, path: path, what: "news"}
	*ops = append(*ops, o)
	return newsNode{key: o.key}, nil
}

// classify returns the class of a rule from its operands: any daily operand makes it
// daily; a stream operand mixed with a daily one is an error.
func classify(ops []operand) (Class, error) {
	var stream, daily *operand
	for i := range ops {
		switch o := &ops[i]; o.class {
		case ClassStream:
			if stream == nil {
				stream = o
			}
		case ClassDaily:
			if daily == nil {
				daily = o
			}
		}
	}
	switch {
	case daily == nil:
		return ClassStream, nil
	case stream == nil:
		return ClassDaily, nil
	}
	return "", errorf(stream.path,
		"%s is a stream operand, but the %s at %s makes the rule daily; a rule is either stream (1min, 5min, 1h, price) or daily (1day, field, news), so use 1day here or split the rule",
		stream.what, daily.what, daily.path)
}

// jsonKind names the JSON type of a raw value: object, array, string, number,
// boolean or null.
func jsonKind(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return "nothing"
	}
	switch raw[0] {
	case '{':
		return "object"
	case '[':
		return "array"
	case '"':
		return "string"
	case 't', 'f':
		return "boolean"
	case 'n':
		return "null"
	}
	return "number"
}

func object(path string, raw json.RawMessage) (map[string]json.RawMessage, error) {
	if k := jsonKind(raw); k != "object" {
		return nil, errorf(path, "must be an object, got %s", k)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, errorf(path, "must be an object")
	}
	return obj, nil
}

func str(path string, raw json.RawMessage) (string, error) {
	if k := jsonKind(raw); k != "string" {
		return "", errorf(path, "must be a string, got %s", k)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", errorf(path, "must be a string")
	}
	return s, nil
}

func number(path string, raw json.RawMessage) (float64, error) {
	if k := jsonKind(raw); k != "number" {
		return 0, errorf(path, "must be a number, got %s", k)
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err != nil {
		return 0, errorf(path, "must be a finite number")
	}
	return f, nil
}

// onlyKeys rejects any key of obj not in allowed.
func onlyKeys(path string, obj map[string]json.RawMessage, allowed ...string) error {
	for _, k := range sortedKeys(obj) {
		if slices.Contains(allowed, k) {
			continue
		}
		if len(allowed) == 0 {
			return errorf(path, "unknown key %q; it takes no keys, use {}", k)
		}
		return errorf(path, "unknown key %q; allowed: %s", k, strings.Join(allowed, ", "))
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// oneOf joins names as "a, b or c".
func oneOf(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1]
}
