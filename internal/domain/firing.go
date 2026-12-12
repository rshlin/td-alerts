package domain

// FiringMeta describes one firing of a FiringBatch. It holds no pointers.
type FiringMeta struct {
	FireNo   uint64
	Recv     int64  // Tick.Recv of the tick that fired; 0 for an insertion firing
	Slot     uint32 // the (rule, symbol) pair, dense within the shard and never reused
	Owner    uint32 // Rule.OwnerIdx
	Off, Len uint32 // the payload is Payload[Off:Off+Len]
}

// FiringBatch has one owner at a time; passing it on passes ownership.
type FiringBatch struct {
	Shard   int
	Metas   []FiringMeta
	Payload []byte
}

type FiringSink interface {
	// Emit takes ownership of full and gives the caller an empty batch. It may block.
	Emit(full *FiringBatch) (empty *FiringBatch)
}

// Renderer builds payloads in layers, so that what is constant per rule or per
// tick is rendered once. Every method appends to dst and returns it.
type Renderer interface {
	RulePrefix(dst []byte, r *Rule, symbol string) []byte
	// TickTail renders the tick that caused a firing. symbol is "" unless that is a tick
	// of the other symbol of a pair rule.
	TickTail(dst []byte, t *Tick, symbol string) []byte
	Firing(dst, prefix, tail []byte, up bool, fireNo uint64, value float64, hasValue bool) []byte
}

// CommandKind is the action of a Command.
type CommandKind uint8

const (
	CmdAdd CommandKind = iota
	CmdDelete
)

// Command changes the rules of a shard at one point in its tick order.
type Command struct {
	Kind    CommandKind
	Rules   []*Rule    // CmdAdd
	RuleIDs []string   // CmdDelete
	Reply   chan<- Ack // capacity 1: the shard must never block on it
}

// RuleAck says from which tick on a command is in effect for one rule.
type RuleAck struct {
	RuleID      string
	Baseline    float64
	HasBaseline bool
	N           uint64            // Tick.N of the symbol's latest tick, 0 if there was none
	OtherN      uint64            // the same for the other symbol of a pair rule
	HasOther    bool              // it is a pair rule
	SymbolN     map[string]uint64 // wildcard rules: the same per symbol, instead of N
}

// Ack is a shard's answer to a Command. Err != nil: the shard applied nothing of it.
type Ack struct {
	Shard int
	Rules []RuleAck
	Err   error
}
