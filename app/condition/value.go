// Package condition is the core of rule evaluation: operand values and the frames
// of values a condition is checked against. It uses the standard library only.
package condition

import "fmt"

// State says whether an operand has a value. The zero State is Unknown, so a key
// missing from a Frame reads as unknown.
type State uint8

const (
	// Unknown: the value is not known yet (warm-up, request in flight, temporary
	// failure). A comparison with it is unknown, and the rule neither fires nor rearms.
	Unknown State = iota
	// Absent: the value does not exist (no such path, too little history). A
	// comparison with it is false.
	Absent
	// Present: the value exists and is Value.Number.
	Present
)

// String returns the lower-case name of the state.
func (s State) String() string {
	switch s {
	case Unknown:
		return "unknown"
	case Absent:
		return "absent"
	case Present:
		return "present"
	}
	return fmt.Sprintf("State(%d)", uint8(s))
}

// MarshalText encodes the state by name, so stored frames do not depend on the
// order of the constants.
func (s State) MarshalText() ([]byte, error) {
	if s > Present {
		return nil, fmt.Errorf("condition: invalid state %d", uint8(s))
	}
	return []byte(s.String()), nil
}

// UnmarshalText decodes a state written by MarshalText.
func (s *State) UnmarshalText(text []byte) error {
	for c := Unknown; c <= Present; c++ {
		if c.String() == string(text) {
			*s = c
			return nil
		}
	}
	return fmt.Errorf("condition: unknown state %q", text)
}

// Value is the three-state value of one operand at one step.
type Value struct {
	State State `json:"state"`
	// Number is meaningful only when State is Present.
	Number float64 `json:"number,omitempty"`
}

// Of returns a present value.
func Of(number float64) Value { return Value{State: Present, Number: number} }

// None returns an absent value.
func None() Value { return Value{State: Absent} }

// OperandKey is the canonical text of an operand, for example "price" or an
// indicator with its interval and parameters. Equal operands have equal keys.
type OperandKey string

// Frame holds the operand values of one step. A missing key is Unknown.
type Frame map[OperandKey]Value
