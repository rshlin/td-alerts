package decoder_test

import (
	"testing"

	"td-alerts/internal/adapters/decoder"
	"td-alerts/internal/adapters/decoder/scan"
	"td-alerts/internal/adapters/decoder/stdjson"
	"td-alerts/internal/domain"
	"td-alerts/internal/flood"
	"td-alerts/internal/ports"
)

// BenchmarkDecode measures frames to ticks. docs/decisions/0001-decoder.md compares
// these decoders with the rejected ones on the same inputs.
func BenchmarkDecode(b *testing.B) {
	const batch = 250
	const documented = `{"event":"price","symbol":"AAPL","currency":"USD","exchange":"NASDAQ","type":"Common Stock","timestamp":1592249566,"price":342.0157,"day_volume":27631112}`

	// Enough messages that neither the caches nor the branch predictor can hold them.
	corpus := flood.Corpus(1, 1_000_000)
	spaced := make([][]byte, len(corpus))
	for i, msg := range corpus {
		spaced[i] = addBlanks(msg)
	}
	for _, input := range []struct {
		name string
		msgs [][]byte
	}{
		{"documented", [][]byte{[]byte(documented)}},
		{"corpus", corpus},
		{"spaced", spaced},
	} {
		for _, d := range []struct {
			name string
			new  func(decoder.Options) ports.Decoder
		}{{"scan", scan.New}, {"stdjson", stdjson.New}} {
			b.Run(input.name+"/"+d.name, func(b *testing.B) {
				dec := d.new(decoder.Options{})
				dst := domain.Batch{Ticks: make([]domain.Tick, 0, batch)}
				b.ReportAllocs()
				i := 0
				for b.Loop() {
					if i%batch == 0 {
						dst.Reset()
					}
					if err := dec.Decode(&dst, input.msgs[i%len(input.msgs)]); err != nil {
						b.Fatal(err)
					}
					i++
				}
			})
		}
	}
}

// addBlanks puts a blank after every ':' and ',' outside strings. msg has no escapes.
func addBlanks(msg []byte) []byte {
	var out []byte
	inString := false
	for _, c := range msg {
		out = append(out, c)
		if c == '"' {
			inString = !inString
		}
		if !inString && (c == ':' || c == ',') {
			out = append(out, ' ')
		}
	}
	return out
}
