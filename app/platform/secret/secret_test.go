package secret_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"td-alerts/app/platform/secret"
)

const value = "td-key-12345"

type config struct {
	APIKey secret.Secret `json:"api_key"`
	Addr   string        `json:"addr"`
}

func TestSecretNeverPrintsItsValue(t *testing.T) {
	s := secret.Secret(value)
	cfg := config{APIKey: s, Addr: "127.0.0.1:10000"}

	var textLog, jsonLog bytes.Buffer
	slog.New(slog.NewTextHandler(&textLog, nil)).Info("start", "key", s, "cfg", cfg)
	slog.New(slog.NewJSONHandler(&jsonLog, nil)).Info("start", "key", s, "cfg", cfg)
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}

	outputs := map[string]string{
		"%v":         fmt.Sprintf("%v", s),
		"%s":         fmt.Sprintf("%s", s),
		"%q":         fmt.Sprintf("%q", s),
		"%x":         fmt.Sprintf("%x", s),
		"%#v":        fmt.Sprintf("%#v", s),
		"struct %v":  fmt.Sprintf("%v", cfg),
		"struct %+v": fmt.Sprintf("%+v", cfg),
		"slog text":  textLog.String(),
		"slog json":  jsonLog.String(),
		"json":       string(encoded),
	}
	for name, out := range outputs {
		if strings.Contains(out, value) {
			t.Errorf("%s leaks the secret: %s", name, out)
		}
		if !strings.Contains(out, "***") {
			t.Errorf("%s has no mask: %s", name, out)
		}
	}
}

func TestReveal(t *testing.T) {
	var s secret.Secret
	if err := s.UnmarshalText([]byte(value)); err != nil {
		t.Fatal(err)
	}
	if got := s.Reveal(); got != value {
		t.Errorf("Reveal() = %q, want %q", got, value)
	}
}
