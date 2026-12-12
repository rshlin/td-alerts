package service

import "context"

// The modules that follow ownership take it through functional options on their
// constructors, defaulting to Solo and no fence so existing wiring compiles unchanged:
//
//	WithOwnership(o service.Ownership)        // stream, daily and news services, eval forwarding
//	WithFence(f service.Fence[*sql.Tx])       // stream, daily and news Postgres stores
//
// Fence is generic in the transaction type only because services do no SQL (depguard);
// every store uses Fence[*sql.Tx], which the Postgres adapter's FenceFor returns.

// Fence checks, inside the commit's transaction tx, which of symbols this instance no
// longer holds the lease of, and returns them (nil when it holds all). It locks the lease
// rows it finds held (FOR SHARE) until tx ends, so a lease cannot move under the commit.
// The store drops the writes of the returned symbols, commits the rest and returns
// domain.ErrFenced. A nil Fence means no fencing (SQLite, Solo).
type Fence[Tx any] func(ctx context.Context, tx Tx, symbols []string) (notOwned []string, err error)
