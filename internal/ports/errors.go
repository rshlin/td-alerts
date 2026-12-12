package ports

import "errors"

// ErrRuleNotFound is returned by RuleStore.Delete when owner has no rule with the ID.
var ErrRuleNotFound = errors.New("rule not found")

// ErrUnavailable is returned for a rule change that cannot be taken now. Nothing has
// changed, and a later attempt may succeed.
var ErrUnavailable = errors.New("unavailable")

// ErrClosed is returned by Cursor.Next of a closed Journal once everything that the
// journal holds was returned.
var ErrClosed = errors.New("journal closed")
