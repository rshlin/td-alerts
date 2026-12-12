package service

import "strings"

// Stand-in for app/cluster types until task S1 lands (deleted at the merge).

// OwnershipChange is cluster Change: shards gained and lost.
type OwnershipChange struct{ Gained, Lost []string }

// ErrFenced is cluster ErrFenced: the commit skipped the shards not owned.
type ErrFenced struct{ Symbols []string }

func (e ErrFenced) Error() string { return "fenced: not the owner of " + strings.Join(e.Symbols, ", ") }
