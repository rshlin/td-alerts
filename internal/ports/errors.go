package ports

import "errors"

// ErrRuleNotFound is returned by RuleStore.Delete when owner has no rule with the ID.
var ErrRuleNotFound = errors.New("rule not found")

// ErrUnavailable is returned for a rule change that cannot be taken now. Nothing has
// changed, and a later attempt may succeed.
var ErrUnavailable = errors.New("unavailable")
