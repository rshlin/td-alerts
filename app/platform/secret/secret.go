// Package secret holds the Secret type: a string that never prints its value.
package secret

import (
	"fmt"
	"log/slog"
)

const mask = "***"

// Secret is a sensitive string such as an API key. fmt, slog, JSON and text encodings print it as
// "***"; only Reveal returns the value.
type Secret string

// Reveal returns the secret value. Call it only where the value is sent to its destination.
func (s Secret) Reveal() string { return string(s) }

// String implements fmt.Stringer.
func (Secret) String() string { return mask }

// Format implements fmt.Formatter so every verb, %#v included, prints the mask.
func (Secret) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(mask)) }

// LogValue implements slog.LogValuer.
func (Secret) LogValue() slog.Value { return slog.StringValue(mask) }

// MarshalJSON implements json.Marshaler.
func (Secret) MarshalJSON() ([]byte, error) { return []byte(`"` + mask + `"`), nil }

// MarshalText implements encoding.TextMarshaler.
func (Secret) MarshalText() ([]byte, error) { return []byte(mask), nil }

// UnmarshalText implements encoding.TextUnmarshaler, so env and flag parsers can fill a Secret.
func (s *Secret) UnmarshalText(b []byte) error {
	*s = Secret(b)
	return nil
}
