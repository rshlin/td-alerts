package httpapi

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"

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

// serve answers with the change that find returns, or else with the one that start begins
// or joins. A new change needs one of the MaxPending places and gives it back, with
// release, when it is finished. Without a place or a reply in AckTimeout the answer is 503.
func (a *api) serve(w http.ResponseWriter, r *http.Request, body digest, find func() *change, start func() (c *change, started bool)) {
	// The end of the request is no reason to leave without an answer: the client may have
	// closed only its sending side, and net/http would send it 200.
	ctx, cancel := context.WithTimeout(r.Context(), a.AckTimeout)
	defer cancel()
	c := find()
	if c == nil {
		select {
		case a.pending <- struct{}{}:
		case <-ctx.Done():
			send(w, errorReply(fmt.Errorf("%w: too many unfinished rule changes", ports.ErrUnavailable)))
			return
		}
		var started bool
		if c, started = start(); !started {
			a.release()
		}
	}
	if c.body != body {
		writeError(w, http.StatusConflict, errors.New("the Idempotency-Key was used with a different body"))
		return
	}
	select {
	case <-c.done:
		send(w, c.reply)
	case <-ctx.Done():
		send(w, newReply(http.StatusServiceUnavailable, errorJSON(errors.New("not confirmed in time, the change is still pending"))))
	}
}

func (a *api) release() { <-a.pending }

func send(w http.ResponseWriter, out reply) {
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
// whose number MaxPending limits, and the latest finished ones within max and maxBytes.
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

// get returns nil if there is no change of key.
func (k *keyedChanges) get(key digest) *change {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.byKey[key]
}

// do returns the change of key and starts it with create if there is none. A change that
// has created nothing is forgotten, so that the request can be repeated.
func (k *keyedChanges) do(key, body digest, create func() (r reply, created bool)) (c *change, started bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if c := k.byKey[key]; c != nil {
		return c, false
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

// create reports whether the rules are live. If not, they are not stored either, unless
// the store fails to remove them.
func (a *api) create(ctx context.Context, rules []*domain.Rule, withSymbolN bool) (r reply, created bool) {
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
		slog.Error("create rules", "err", err) // the client may have stopped waiting
		return errorReply(err), false
	}
	acks, err := a.Rules.CreateRules(ctx, rules)
	if err != nil {
		if failed := a.unstore(ctx, rules); failed != nil {
			return newReply(http.StatusInternalServerError, errorJSON(errors.Join(err, failed))), false
		}
		return errorReply(err), false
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
		encoded[i] = encodeAck(ack, withSymbolN)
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
	slog.Error("create rules", "err", err)
	return err
}

func (a *api) deletion(key ruleKey) *change {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.deleting[key]
}

// startDelete returns the running deletion of the rule or starts one.
func (a *api) startDelete(ctx context.Context, key ruleKey, withSymbolN bool) (c *change, started bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if c := a.deleting[key]; c != nil {
		return c, false
	}
	c = newChange()
	a.deleting[key] = c
	_, creating := a.creating[key]
	go func() {
		defer a.release()
		r := a.delete(ctx, key, creating, withSymbolN)
		a.mu.Lock()
		delete(a.deleting, key)
		a.mu.Unlock()
		c.finish(r)
	}()
	return c, true
}

// delete removes the rule from the engine first and from the store once every shard has
// confirmed. So whatever fails or takes long, the rule stays listed while it may fire, a
// retry finds it in deleting or in the store, and 404 means that it cannot fire any more.
// creating tells whether the rule was being created when the deletion began: the engine
// may then not know it yet, and must not add it after it has left the store.
func (a *api) delete(ctx context.Context, key ruleKey, creating, withSymbolN bool) reply {
	ack, err := a.Rules.DeleteRule(ctx, key.owner, key.id)
	if errors.Is(err, ports.ErrRuleNotFound) {
		if creating {
			return errorReply(fmt.Errorf("%w: the rule is being created", ports.ErrUnavailable))
		}
		ack, err = domain.RuleAck{RuleID: key.id}, nil // it may be left in the store by a failure
	}
	if err == nil {
		err = a.Store.Delete(ctx, key.owner, key.id)
		if err != nil && !errors.Is(err, ports.ErrRuleNotFound) {
			slog.Error("delete a rule", "err", err)
		}
	}
	if err != nil {
		return errorReply(err)
	}
	return newReply(http.StatusOK, map[string]any{"rules": []ackJSON{encodeAck(&ack, withSymbolN)}})
}
