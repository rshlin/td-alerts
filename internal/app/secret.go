package app

import (
	"fmt"
	"io"
)

// Secret is a text that may hold an API key. fmt, slog and encoding/json show only
// whether it is set; string(s) is the text.
type Secret string

func (s Secret) shown() string {
	if s == "" {
		return ""
	}
	return "[secret]"
}

// Format implements fmt.Formatter, which covers every verb.
func (s Secret) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, s.shown()) }

func (s Secret) MarshalText() ([]byte, error) { return []byte(s.shown()), nil }
