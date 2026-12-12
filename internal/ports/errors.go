package ports

import "errors"

// ErrRuleNotFound is returned by RuleStore.Delete when owner has no rule with the ID.
var ErrRuleNotFound = errors.New("rule not found")
