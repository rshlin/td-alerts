package domain

import (
	"fmt"
	"math"
	"slices"
)

const anySymbol = "*"

// liveRule is a rule that has been added and not deleted.
type liveRule struct {
	rule *Rule // nil once deleted
	// slots has one element, or for a wildcard rule one per element of
	// Shard.ranked, in the same order, without the last ones if MaxWildcardSlots
	// did not allow them.
	slots []uint32
}

// Exec applies cmd between two ticks. It does not send to cmd.Reply. Insertion
// firings may stay in a partial batch until Flush.
func (s *Shard) Exec(cmd Command) Ack {
	ack := Ack{Shard: s.cfg.ID}
	switch cmd.Kind {
	case CmdAdd:
		if ack.Err = s.check(cmd.Rules); ack.Err == nil {
			ack.Rules = s.add(cmd.Rules)
		}
	case CmdDelete:
		ack.Rules = s.remove(cmd.RuleIDs)
	default:
		ack.Err = fmt.Errorf("unknown command kind %d", cmd.Kind)
	}
	return ack
}

// check finds what would make add fail halfway.
func (s *Shard) check(rules []*Rule) error {
	known := map[SeriesSpec]bool{}
	for _, r := range rules {
		if live := s.rules[r.ID]; live != nil && live.rule.Symbol != r.Symbol {
			return fmt.Errorf("rule %s: the symbol cannot change from %s to %s", r.ID, live.rule.Symbol, r.Symbol)
		}
		for spec := range r.AllSeries() {
			if known[spec] {
				continue
			}
			if _, err := NewSeries(spec); err != nil {
				return fmt.Errorf("rule %s: %w", r.ID, err)
			}
			known[spec] = true
		}
	}
	return nil
}

func (s *Shard) add(rules []*Rule) []RuleAck {
	acks := make([]RuleAck, 0, len(rules))
	symbolN := map[int]map[string]uint64{}
	for _, r := range rules {
		live := s.rules[r.ID]
		if live == nil {
			live = &liveRule{}
			s.rules[r.ID] = live
			if r.Symbol == anySymbol {
				s.wildcards = append(s.wildcards, live)
			}
		}
		live.rule = r
		ack := RuleAck{RuleID: r.ID}
		if r.Symbol == anySymbol {
			for i, sym := range s.ranked {
				if i == len(live.slots) && s.wildcardSlots >= s.cfg.MaxWildcardSlots {
					s.stats.WildcardRefused += uint64(len(s.ranked) - i)
					break
				}
				s.place(live, i, sym)
			}
			ack.SymbolN = s.symbolN(symbolN, len(live.slots))
		} else {
			ser := s.place(live, 0, s.named(r.Symbol))
			s.buildPrefix(s.slots.at(live.slots[0]))
			ack.N, ack.OtherN = ser.latestN()
			ack.Baseline, ack.HasBaseline = ser.index.Value()
		}
		acks = append(acks, ack)
	}
	// Released only now, so that a series passed on within the command keeps running.
	s.release()
	s.insertPlaced()
	return acks
}

func (s *Shard) remove(ids []string) []RuleAck {
	acks := make([]RuleAck, 0, len(ids))
	symbolN := map[int]map[string]uint64{}
	for _, id := range ids {
		live := s.rules[id]
		if live == nil {
			continue
		}
		ack := RuleAck{RuleID: id}
		if live.rule.Symbol == anySymbol {
			ack.SymbolN = s.symbolN(symbolN, len(live.slots))
			s.wildcardSlots -= len(live.slots)
		} else {
			ack.N, ack.OtherN = s.slots.at(live.slots[0]).series.latestN()
		}
		acks = append(acks, ack)

		for _, slotID := range live.slots {
			s.withdraw(slotID)
			s.slots.remove(slotID)
		}
		s.stats.Slots -= len(live.slots)
		live.rule = nil
		delete(s.rules, id)
	}
	if len(symbolN) > 0 {
		s.wildcards = slices.DeleteFunc(s.wildcards, func(live *liveRule) bool { return live.rule == nil })
	}
	s.release()
	return acks
}

// named returns the symbol, which may not have ticked yet.
func (s *Shard) named(name string) *symbol {
	key := []byte(name)
	hash := HashSymbol(key)
	if sym := s.lookup(hash, key); sym != nil {
		return sym
	}
	return s.intern(hash, name)
}

// symbolN returns the N of the symbols that a wildcard rule with this number of slots
// evaluates. made holds the results for one ack, so that its rules share them.
func (s *Shard) symbolN(made map[int]map[string]uint64, slots int) map[string]uint64 {
	m := made[slots]
	if m == nil {
		m = make(map[string]uint64, slots)
		for _, sym := range s.ranked[:slots] {
			m[sym.name] = sym.last.N
		}
		made[slots] = m
	}
	return m
}

// place resets the i-th slot of live, which is the one on sym, to the rule's
// current definition, and creates it if i is new. insertPlaced must follow.
func (s *Shard) place(live *liveRule, i int, sym *symbol) *series {
	if i == len(live.slots) {
		live.slots = append(live.slots, s.slots.add())
		s.stats.Slots++
		if live.rule.Symbol == anySymbol {
			s.wildcardSlots++
		}
	} else {
		s.withdraw(live.slots[i])
	}
	id, r := live.slots[i], live.rule
	sl := s.slots.at(id)
	var ser *series
	if r.Pair != nil {
		ser = s.pairOf(sym, r)
	} else {
		ser = s.seriesOf(sym, r.Series)
	}
	ser.users++
	for i := range r.All {
		s.seriesOf(sym, r.All[i].Series).users++
	}
	if len(ser.pending) == 0 {
		s.touched = append(s.touched, ser)
	}
	ser.pending = append(ser.pending, Entry{Level: r.Level, Slot: id})
	*sl = slot{
		rule: r, series: ser, fireNo: sl.fireNo, until: math.MinInt64,
		owner: r.OwnerIdx, mode: r.Mode, rearm: r.Rearm, conditional: len(r.All) > 0,
	}
	return ser
}

// withdraw takes the slot out of its series. release must follow.
func (s *Shard) withdraw(id uint32) {
	sl := s.slots.at(id)
	sl.series.index.Remove(id, sl.rule.Level)
	s.released = append(s.released, sl.series)
	for i := range sl.rule.All {
		s.released = append(s.released, sl.series.sym.find(sl.rule.All[i].Series))
	}
}

// insertPlaced puts the placed slots into their indexes, with one Insert per index,
// and gives them their baseline if there is one.
func (s *Shard) insertPlaced() {
	for _, ser := range s.touched {
		// An updated slot may return to the index it was removed from: Insert first
		// drops the removed entries.
		ser.index.Insert(ser.pending)
		if v, ok := ser.index.Value(); ok {
			s.tail = s.tail[:0]
			ev := event{
				tick: &ser.sym.last, now: ser.clock(), value: v,
				hasValue: !ser.isPrice(), baseline: true,
			}
			for _, e := range ser.pending {
				ev.up = v >= e.Level
				s.offer(e.Slot, &ev)
			}
			s.dropFinished()
		}
		ser.pending = nil
	}
	clear(s.touched)
	s.touched = s.touched[:0]
}
