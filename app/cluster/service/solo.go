package service

// Solo is the Ownership of a single instance (SQLite, or one replica): it owns every
// symbol, never changes and never forwards. Its zero value is ready.
type Solo struct{}

var _ Ownership = Solo{}

// never is the Changes channel of Solo: nothing is ever sent on it.
var never = make(chan Change)

// Owns reports true for every symbol.
func (Solo) Owns(string) bool { return true }

// Changes returns a channel that never receives.
func (Solo) Changes() <-chan Change { return never }

// OwnerURL reports this instance.
func (Solo) OwnerURL(string) (string, bool, error) { return "", true, nil }

// SetWanted does nothing: Solo owns everything.
func (Solo) SetWanted(string, []string) {}
