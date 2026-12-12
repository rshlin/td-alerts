package server

import (
	"strings"
	"testing"
)

func TestConfigValidateReportsEveryError(t *testing.T) {
	err := Config{}.Validate()
	if err == nil {
		t.Fatal("Validate() = nil for an empty config")
	}
	for _, name := range []string{"HTTP_ADDR", "HTTP_MAX_BODY_BYTES", "HTTP_SHUTDOWN_TIMEOUT", "HTTP_FORWARD_TIMEOUT"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("Validate() = %q, want it to name %s", err, name)
		}
	}
	if err := testConfig.Validate(); err != nil {
		t.Errorf("Validate() on a good config = %v", err)
	}
}
