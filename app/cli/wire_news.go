package cli

// newsConfig holds the news module settings, read from NEWS_* variables.
type newsConfig struct{}

func wireNews(*wiring) error { return nil }
