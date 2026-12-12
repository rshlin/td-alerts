package condition

// operator is one entry of the operator registry. A new operator is one entry.
type operator struct {
	name string
	// holds reports whether left op right holds on the current step.
	holds func(l, r float64) bool
	// before, when set, must hold on the previous step too: the operator is a
	// crossing and is true only at the moment of crossing.
	before func(l, r float64) bool
}

// operators is the operator registry, in the order error messages list them.
var operators = []operator{
	{name: "gt", holds: func(l, r float64) bool { return l > r }},
	{name: "gte", holds: func(l, r float64) bool { return l >= r }},
	{name: "lt", holds: func(l, r float64) bool { return l < r }},
	{name: "lte", holds: func(l, r float64) bool { return l <= r }},
	{
		name:   "crosses_above",
		holds:  func(l, r float64) bool { return l > r },
		before: func(l, r float64) bool { return l <= r },
	},
	{
		name:   "crosses_below",
		holds:  func(l, r float64) bool { return l < r },
		before: func(l, r float64) bool { return l >= r },
	},
}

func lookupOperator(name string) (operator, bool) {
	for _, op := range operators {
		if op.name == name {
			return op, true
		}
	}
	return operator{}, false
}

func operatorNames() []string {
	names := make([]string, len(operators))
	for i, op := range operators {
		names[i] = op.name
	}
	return names
}
