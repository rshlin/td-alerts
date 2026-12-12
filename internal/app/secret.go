package app

import (
	"fmt"
	"io"
)

const hidden = "[secret]"

// Secret is a text that may hold an API key. fmt, slog and encoding/json show only
// whether it is set. The zero value is the empty text.
type Secret struct {
	// A pointer, because fmt prints the bare fields where it calls no method: for %p and
	// %w, and for a Secret in an unexported field.
	text *string
}

func NewSecret(text string) Secret {
	if text == "" {
		return Secret{}
	}
	return Secret{&text}
}

// Reveal returns the text.
func (s Secret) Reveal() string {
	if s.text == nil {
		return ""
	}
	return *s.text
}

func (s Secret) shown() string {
	if s.text == nil {
		return ""
	}
	return hidden
}

// Format implements fmt.Formatter, which covers every verb but %p and %w.
func (s Secret) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, s.shown()) }

func (s Secret) MarshalText() ([]byte, error) { return []byte(s.shown()), nil }
