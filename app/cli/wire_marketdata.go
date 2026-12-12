package cli

// marketDataConfig holds the Twelve Data client settings, read from TWELVEDATA_* variables.
type marketDataConfig struct{}

func wireMarketData(*wiring) error { return nil }
