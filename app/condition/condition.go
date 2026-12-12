package condition

import "fmt"

// Class says where a rule is evaluated: on the tick stream or on daily candles.
type Class string

const (
	// ClassStream rules are checked on every tick of their symbols.
	ClassStream Class = "stream"
	// ClassDaily rules are checked on closed daily candles (and news steps).
	ClassDaily Class = "daily"
)

// Truth is the three-valued result of a condition. The zero Truth is Undecided.
type Truth uint8

const (
	// Undecided: a current operand is unknown, so the result is not known yet. The
	// rule neither fires nor rearms.
	Undecided Truth = iota
	// False: the condition does not hold.
	False
	// True: the condition holds.
	True
)

// String returns the lower-case name of the truth value.
func (t Truth) String() string {
	switch t {
	case Undecided:
		return "undecided"
	case False:
		return "false"
	case True:
		return "true"
	}
	return fmt.Sprintf("Truth(%d)", uint8(t))
}

func truth(b bool) Truth {
	if b {
		return True
	}
	return False
}

// Condition is a parsed, validated condition tree. It is immutable and safe for
// concurrent use.
type Condition struct {
	root     node
	class    Class
	operands []OperandKey
}

// Class returns where the rule is evaluated.
func (c *Condition) Class() Class { return c.class }

// Operands returns the keys of every operand the condition reads, once each, in
// order of appearance. Constants have no key; a news leaf has one.
func (c *Condition) Operands() []OperandKey { return append([]OperandKey(nil), c.operands...) }

// Eval evaluates the condition on the current step cur; prev is the previous step,
// read only by crosses_above and crosses_below. A missing key reads as unknown.
//
// A comparison with an absent operand is False; otherwise one with an unknown
// current operand is Undecided. A crossing whose previous step is not fully present
// is False. all is False if any child is False, any is True if any child is True,
// otherwise both are Undecided unless every child agrees. A news leaf is True only
// when cur carries its key as a present non-zero value (the news step).
func (c *Condition) Eval(prev, cur Frame) Truth { return c.root.eval(prev, cur) }

// node is one element of the condition tree.
type node interface {
	eval(prev, cur Frame) Truth
}

type allNode []node

func (n allNode) eval(prev, cur Frame) Truth {
	result := True
	for _, child := range n {
		switch child.eval(prev, cur) {
		case False:
			return False
		case Undecided:
			result = Undecided
		}
	}
	return result
}

type anyNode []node

func (n anyNode) eval(prev, cur Frame) Truth {
	result := False
	for _, child := range n {
		switch child.eval(prev, cur) {
		case True:
			return True
		case Undecided:
			result = Undecided
		}
	}
	return result
}

type comparison struct {
	left, right operand
	op          operator
}

func (c comparison) eval(prev, cur Frame) Truth {
	l, r := c.left.value(cur), c.right.value(cur)
	if l.State == Absent || r.State == Absent {
		return False
	}
	if l.State != Present || r.State != Present {
		return Undecided
	}
	if !c.op.holds(l.Number, r.Number) {
		return False
	}
	if c.op.before == nil {
		return True
	}
	pl, pr := c.left.value(prev), c.right.value(prev)
	if pl.State != Present || pr.State != Present {
		return False
	}
	return truth(c.op.before(pl.Number, pr.Number))
}

// newsNode is the news leaf: true on the step that carries a fresh news item.
type newsNode struct{ key OperandKey }

func (n newsNode) eval(_, cur Frame) Truth {
	v := cur[n.key]
	return truth(v.State == Present && v.Number != 0)
}
