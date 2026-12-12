package httpapi

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"td-alerts/internal/domain"
	"td-alerts/internal/ports"
)

type digest = [sha256.Size]byte

// ruleKey names a rule as a client does.
type ruleKey struct{ owner, id string }

// change is the creation or deletion of rules. It runs to its end in the background even
// if its clients stop waiting: they must not leave the store and the engine different.
type change struct {
	body  digest // of the request, if it has an Idempotency-Key
	done  chan struct{}
	reply reply // valid once done is closed
}

func newChange() *change { return &change{done: make(chan struct{})} }

func (c *change) finish(r reply) {
	c.reply = r
	close(c.done)
}

// answer sends the reply of c, or 503 if it takes longer than AckTimeout.
func (a *api) answer(w http.ResponseWriter, r *http.Request, c *change) {
	timeout := time.NewTimer(a.AckTimeout)
	defer timeout.Stop()
	var out reply
	select {
	case <-c.done:
		out = c.reply
	case <-timeout.C:
		out = newReply(http.StatusServiceUnavailable, errorJSON(fmt.Errorf("not confirmed within %v, the change is still pending", a.AckTimeout)))
	case <-r.Context().Done():
		return
	}
	if out.status == http.StatusServiceUnavailable {
		w.Header().Set("Retry-After", "1")
	}
	out.send(w)
}

func errorReply(err error) reply {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, ports.ErrRuleNotFound):
		status = http.StatusNotFound
	case errors.Is(err, ports.ErrUnavailable):
		status = http.StatusServiceUnavailable
	}
	return newReply(status, errorJSON(err))
}

// keyedChanges finds the change of an Idempotency-Key. It keeps all unfinished changes,
// whose number the engine limits, and the latest finished ones within max and maxBytes.
// The newest one is kept whatever its size: without it a retry would create its rules again.
type keyedChanges struct {
	max, maxBytes int

	mu       sync.Mutex
	byKey    map[digest]*change
	finished []finishedKey // oldest first
	bytes    int           // sum over finished
}

type finishedKey struct {
	key   digest
	bytes int // of the reply
}

func newKeyedChanges(limit, maxBytes int) *keyedChanges {
	return &keyedChanges{max: limit, maxBytes: maxBytes, byKey: map[digest]*change{}}
}

// do returns the change of key and starts it with create if there is none. ok is false
// if key was used with another body. A change that has created nothing is forgotten, so
// that the request can be repeated.
func (k *keyedChanges) do(key, body digest, create func() (r reply, created bool)) (c *change, ok bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if c := k.byKey[key]; c != nil {
		return c, c.body == body
	}
	c = newChange()
	c.body = body
	k.byKey[key] = c
	go func() {
		r, created := create()
		k.mu.Lock()
		if created {
			k.finished = append(k.finished, finishedKey{key, len(r.body)})
			k.bytes += len(r.body)
		} else {
			delete(k.byKey, key)
		}
		for len(k.finished) > k.max || k.bytes > k.maxBytes && len(k.finished) > 1 {
			delete(k.byKey, k.finished[0].key)
			k.bytes -= k.finished[0].bytes
			k.finished = k.finished[1:]
		}
		k.mu.Unlock()
		c.finish(r)
	}()
	return c, true
}

// create reports whether the rules are live. If not, they are not stored either.
func (a *api) create(ctx context.Context, rules []*domain.Rule) (r reply, created bool) {
	// Rules stored earlier could be loaded by the starting engine and then added again.
	if err := a.Rules.Ready(ctx); err != nil {
		return errorReply(err), false
	}
	a.mu.Lock()
	for _, rule := range rules {
		a.creating[ruleKey{rule.Owner, rule.ID}] = struct{}{}
	}
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		for _, rule := range rules {
			delete(a.creating, ruleKey{rule.Owner, rule.ID})
		}
	}()

	if err := a.Store.Put(ctx, rules); err != nil {
		return errorReply(err), false
	}
	acks, err := a.Rules.CreateRules(ctx, rules)
	if err != nil {
		return errorReply(errors.Join(err, a.unstore(ctx, rules))), false
	}
	byID := make(map[string]*domain.RuleAck, len(acks))
	for i := range acks {
		byID[acks[i].RuleID] = &acks[i]
	}
	encoded := make([]ackJSON, len(rules))
	for i, rule := range rules {
		ack := byID[rule.ID]
		if ack == nil {
			return errorReply(fmt.Errorf("rule %d: no ack for %s", i, rule.ID)), true
		}
		encoded[i] = encodeAck(ack)
	}
	return newReply(http.StatusOK, map[string]any{"rules": encoded}), true
}

// unstore removes rules that the engine has refused.
func (a *api) unstore(ctx context.Context, rules []*domain.Rule) error {
	var first error
	failed := 0
	for _, rule := range rules {
		err := a.Store.Delete(ctx, rule.Owner, rule.ID)
		if err == nil || errors.Is(err, ports.ErrRuleNotFound) { // a client may have deleted it
			continue
		}
		if failed++; first == nil {
			first = err
		}
	}
	if first == nil {
		return nil
	}
	err := fmt.Errorf("%d of %d refused rules are still stored: %w", failed, len(rules), first)
	slog.Error("create rules", "err", err) // the client may have stopped waiting
	return err
}

// startDelete returns the running deletion of the rule or starts one.
func (a *api) startDelete(ctx context.Context, key ruleKey) *change {
	a.mu.Lock()
	defer a.mu.Unlock()
	if c := a.deleting[key]; c != nil {
		return c
	}
	c := newChange()
	a.deleting[key] = c
	_, creating := a.creating[key]
	go func() {
		r := a.delete(ctx, key, creating)
		a.mu.Lock()
		delete(a.deleting, key)
		a.mu.Unlock()
		c.finish(r)
	}()
	return c
}

// delete removes the rule from the engine first and from the store once every shard has
// confirmed. So whatever fails or takes long, the rule stays listed while it may fire, a
// retry finds it in deleting or in the store, and 404 means that it cannot fire any more.
// creating tells whether the rule was being created when the deletion began: the engine
// may then not know it yet, and must not add it after it has left the store.
func (a *api) delete(ctx context.Context, key ruleKey, creating bool) reply {
	ack, err := a.Rules.DeleteRule(ctx, key.owner, key.id)
	if errors.Is(err, ports.ErrRuleNotFound) {
		if creating {
			return errorReply(fmt.Errorf("%w: the rule is being created", ports.ErrUnavailable))
		}
		ack, err = domain.RuleAck{RuleID: key.id}, nil // it may be left in the store by a failure
	}
	if err == nil {
		err = a.Store.Delete(ctx, key.owner, key.id)
	}
	if err != nil {
		return errorReply(err)
	}
	return newReply(http.StatusOK, map[string]any{"rules": []ackJSON{encodeAck(&ack)}})
}
