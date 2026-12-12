package framing_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"td-alerts/internal/adapters/framing"
	"td-alerts/internal/ports"
	"td-alerts/internal/race"
)

// reader feeds a framer the way a connection loop does: unread bytes stay at the
// front of one buffer and new bytes are appended to them.
type reader struct {
	framer ports.Framer
	buf    []byte
}

func (r *reader) feed(chunk []byte, emit func(msg []byte)) error {
	r.buf = append(r.buf, chunk...)
	rest := r.buf
	for {
		msg, advance, err := r.framer.Next(rest)
		if err != nil {
			return err
		}
		if msg != nil {
			emit(msg)
		}
		if advance == 0 {
			break
		}
		rest = rest[advance:]
	}
	if len(rest) < len(r.buf) {
		r.buf = r.buf[:copy(r.buf, rest)]
	}
	return nil
}

func collect(t *testing.T, r *reader, stream []byte, chunk func() int) [][]byte {
	t.Helper()
	var got [][]byte
	for len(stream) > 0 {
		n := min(chunk(), len(stream))
		err := r.feed(stream[:n], func(msg []byte) { got = append(got, bytes.Clone(msg)) })
		if err != nil {
			t.Fatal(err)
		}
		stream = stream[n:]
	}
	if len(r.buf) != 0 {
		t.Fatalf("%d bytes left unread", len(r.buf))
	}
	return got
}

func encodeNDJSON(rng *rand.Rand, msgs [][]byte) []byte {
	var out []byte
	for _, m := range msgs {
		out = append(out, m...)
		out = append(out, []string{"\n", "\r\n", "\n\n", "\r\n\r\n"}[rng.IntN(4)]...)
	}
	return out
}

func encodeSSE(rng *rand.Rand, msgs [][]byte) []byte {
	out := []byte([]string{"", "\ufeff", "\ufeff: hello\n\n"}[rng.IntN(3)])
	for _, m := range msgs {
		eol := []string{"\n", "\r\n"}[rng.IntN(2)]
		if rng.IntN(2) == 0 {
			out = append(out, "id: 7"+eol+"event: trade"+eol...)
		}
		for line := range bytes.SplitSeq(m, []byte("\n")) {
			// The space after the colon is optional unless the value starts with one.
			field := "data:"
			if bytes.HasPrefix(line, []byte(" ")) || rng.IntN(2) == 0 {
				field = "data: "
			}
			out = append(out, field...)
			out = append(out, line...)
			out = append(out, eol...)
			if rng.IntN(3) == 0 {
				out = append(out, ": keep-alive"+eol+"database: x"+eol...)
			}
		}
		out = append(out, "retry: 10"+eol+eol...)
	}
	return out
}

func encodeWS(rng *rand.Rand, msgs [][]byte) []byte {
	var out []byte
	frame := func(opcode byte, payload []byte, fin bool) {
		start := len(out)
		out = framing.AppendFrame(out, opcode, payload, rng.IntN(2) == 0)
		if !fin {
			out[start] &^= 0x80
		}
	}
	for _, m := range msgs {
		opcode := byte(framing.OpText + rng.IntN(2))
		for rng.IntN(2) == 0 {
			n := rng.IntN(len(m) + 1)
			frame(opcode, m[:n], false)
			m, opcode = m[n:], framing.OpContinuation
			if rng.IntN(2) == 0 {
				frame(framing.OpPing, []byte("are you there"), true)
			}
		}
		frame(opcode, m, true)
	}
	return out
}

var framings = []struct {
	name      string
	framing   ports.Framing
	encode    func(*rand.Rand, [][]byte) []byte
	multiline bool
}{
	{"ndjson", framing.NDJSON(), encodeNDJSON, false},
	{"sse", framing.SSE(), encodeSSE, true},
	{"websocket", framing.WebSocket(), encodeWS, true},
}

// randomMessages covers the three WebSocket length encodings.
func randomMessages(rng *rand.Rand, multiline bool) [][]byte {
	const alphabet = "\n{}[]\",: data"
	msgs := make([][]byte, 1+rng.IntN(12))
	for i := range msgs {
		size := 1 + rng.IntN([]int{125, 2000, 80_000}[rng.IntN(3)])
		m := make([]byte, size)
		for j := range m {
			m[j] = alphabet[rng.IntN(len(alphabet))]
			if m[j] == '\n' && !multiline {
				m[j] = ' '
			}
		}
		msgs[i] = m
	}
	return msgs
}

func TestFramersAgreeAtAnySplit(t *testing.T) {
	for _, f := range framings {
		t.Run(f.name, func(t *testing.T) {
			for seed := range uint64(60) {
				rng := rand.New(rand.NewPCG(seed, 11))
				want := randomMessages(rng, f.multiline)
				stream := f.encode(rng, want)
				largest := []int{1, 9, 700, 300_000}[rng.IntN(4)]
				r := &reader{framer: f.framing.NewFramer(io.Discard)}
				got := collect(t, r, stream, func() int { return 1 + rng.IntN(largest) })
				if !slices.EqualFunc(got, want, bytes.Equal) {
					t.Fatalf("seed %d: %d messages differ from the %d sent", seed, len(got), len(want))
				}
			}
		})
	}
}

// The examples of RFC 6455, section 5.7.
func TestWebSocketConversation(t *testing.T) {
	stream := slices.Concat(
		[]byte{0x81, 0x05, 'H', 'e', 'l', 'l', 'o'},
		[]byte{0x81, 0x85, 0x37, 0xfa, 0x21, 0x3d, 0x7f, 0x9f, 0x4d, 0x51, 0x58},
		[]byte{0x01, 0x03, 'H', 'e', 'l', 0x89, 0x05, 'H', 'e', 'l', 'l', 'o', 0x80, 0x02, 'l', 'o'},
	)

	var replies bytes.Buffer
	r := &reader{framer: framing.WebSocket().NewFramer(&replies)}
	got := collect(t, r, stream, func() int { return len(stream) })
	hello := []byte("Hello")
	if !slices.EqualFunc(got, [][]byte{hello, hello, hello}, bytes.Equal) {
		t.Fatalf("got %q", got)
	}
	expectMasked(t, &replies, 0x8a, hello)
}

func TestWebSocketClose(t *testing.T) {
	for name, c := range map[string]struct {
		payload string
		want    framing.CloseError
		reply   string
	}{
		"code and reason": {"\x03\xf0invalid key s3cret", framing.CloseError{Code: 1008, Reason: "invalid key s3cret"}, "\x03\xf0"},
		"no code":         {"", framing.CloseError{Code: 1005}, ""},
		"half a code":     {"\x03", framing.CloseError{Code: 1005}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			var replies bytes.Buffer
			frame := framing.AppendFrame(nil, framing.OpClose, []byte(c.payload), false)
			_, _, err := framing.WebSocket().NewFramer(&replies).Next(frame)
			var got framing.CloseError
			if !errors.Is(err, io.EOF) || !errors.As(err, &got) || got != c.want {
				t.Fatalf("got %#v, want %#v", err, c.want)
			}
			if strings.Contains(err.Error(), "s3cret") {
				t.Fatalf("the error text repeats the server's reason: %v", err)
			}
			expectMasked(t, &replies, 0x88, []byte(c.reply))
		})
	}
}

func expectMasked(t *testing.T, sent *bytes.Buffer, first byte, payload []byte) {
	t.Helper()
	frame := sent.Next(6 + len(payload))
	if len(frame) != 6+len(payload) || frame[0] != first || frame[1] != 0x80|byte(len(payload)) {
		t.Fatalf("frame % x, want first byte %#x and a masked payload of %d bytes", frame, first, len(payload))
	}
	for i := range payload {
		if frame[6+i]^frame[2+i%4] != payload[i] {
			t.Fatalf("payload of % x is not %q", frame, payload)
		}
	}
	if sent.Len() != 0 {
		t.Fatalf("unexpected bytes after the frame: % x", sent.Bytes())
	}
}

func TestWebSocketRejectsProtocolErrors(t *testing.T) {
	long := func(first byte, size uint64) []byte {
		return binary.BigEndian.AppendUint64([]byte{first, 127}, size)
	}
	for name, stream := range map[string][]byte{
		"reserved bit":                  {0xc1, 0x01, 'x'},
		"unknown opcode":                {0x83, 0x00},
		"fragmented ping":               {0x09, 0x00},
		"long ping":                     {0x89, 126, 0, 126},
		"continuation of nothing":       {0x80, 0x01, 'x'},
		"new message inside a message":  {0x01, 0x01, 'x', 0x81, 0x01, 'y'},
		"frame above 64 MiB":            long(0x82, 64<<20+1),
		"joined fragments above 64 MiB": append([]byte{0x02, 0x01, 'x'}, long(0x80, 64<<20)...),
		"length with the top bit set":   long(0x82, 1<<63),
	} {
		t.Run(name, func(t *testing.T) {
			r := &reader{framer: framing.WebSocket().NewFramer(io.Discard)}
			err := r.feed(stream, func(msg []byte) { t.Errorf("message %q", msg) })
			if err == nil || errors.Is(err, io.EOF) {
				t.Fatalf("got %v, want a protocol error", err)
			}
		})
	}
}

// feedStream is a stream of n messages of a typical trade's size.
func feedStream(encode func(*rand.Rand, [][]byte) []byte, n int) []byte {
	msg := []byte(`{"ev":"T","sym":"AAPL","x":4,"i":"52983525029461","z":3,"p":189.3275,"s":100,"t":1718900000123,"q":4521}`)
	return encode(rand.New(rand.NewPCG(1, 1)), slices.Repeat([][]byte{msg}, n))
}

// drain frames a whole stream. WebSocket frames it returns are unmasked in place, so
// each round restores the stream first.
func drain(tb testing.TB, f ports.Framer, buf, stream []byte) int {
	rest := buf[:copy(buf, stream)]
	messages := 0
	for len(rest) > 0 {
		msg, advance, err := f.Next(rest)
		if err != nil || advance == 0 {
			tb.Fatalf("advance %d, error %v", advance, err)
		}
		if msg != nil {
			messages++
		}
		rest = rest[advance:]
	}
	return messages
}

func TestFramingDoesNotAllocate(t *testing.T) {
	if race.Enabled {
		t.Skip("the race detector allocates")
	}
	for _, f := range framings {
		t.Run(f.name, func(t *testing.T) {
			stream := feedStream(f.encode, 100)
			buf := make([]byte, len(stream))
			framer := f.framing.NewFramer(io.Discard)
			if allocs := testing.AllocsPerRun(100, func() { drain(t, framer, buf, stream) }); allocs != 0 {
				t.Fatalf("%v allocations per 100 messages", allocs)
			}
		})
	}
}

func BenchmarkFraming(b *testing.B) {
	plainWS := func(_ *rand.Rand, msgs [][]byte) []byte {
		var out []byte
		for _, m := range msgs {
			out = framing.AppendFrame(out, framing.OpText, m, false)
		}
		return out
	}
	plainSSE := func(_ *rand.Rand, msgs [][]byte) []byte {
		var out []byte
		for _, m := range msgs {
			out = append(out, "data: "...)
			out = append(out, m...)
			out = append(out, "\n\n"...)
		}
		return out
	}
	for _, f := range []struct {
		name    string
		framing ports.Framing
		encode  func(*rand.Rand, [][]byte) []byte
	}{
		{"ndjson", framing.NDJSON(), encodeNDJSON},
		{"sse", framing.SSE(), plainSSE},
		{"websocket", framing.WebSocket(), plainWS},
		{"websocket-masked-fragments", framing.WebSocket(), encodeWS},
	} {
		b.Run(f.name, func(b *testing.B) {
			stream := feedStream(f.encode, 2000)
			buf := make([]byte, len(stream))
			framer := f.framing.NewFramer(io.Discard)
			b.SetBytes(int64(len(stream)))
			messages := 0
			for b.Loop() {
				messages += drain(b, framer, buf, stream)
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(messages), "ns/msg")
		})
	}
}

// BenchmarkFramingSlowTail shows that the cost per byte does not grow with the size of
// a message that arrives 64 bytes at a time.
func BenchmarkFramingSlowTail(b *testing.B) {
	for _, f := range framings {
		for _, size := range []struct {
			name  string
			bytes int
		}{{"64KiB", 64 << 10}, {"1MiB", 1 << 20}, {"8MiB", 8 << 20}} {
			b.Run(f.name+"/"+size.name, func(b *testing.B) {
				stream := f.encode(rand.New(rand.NewPCG(1, 1)), [][]byte{bytes.Repeat([]byte("x"), size.bytes)})
				buf := make([]byte, len(stream))
				b.SetBytes(int64(len(stream)))
				for b.Loop() {
					framer := f.framing.NewFramer(io.Discard)
					copy(buf, stream)
					start := 0
					for end := 0; end < len(buf); {
						end = min(end+64, len(buf))
						for {
							_, advance, err := framer.Next(buf[start:end])
							if err != nil {
								b.Fatal(err)
							}
							if advance == 0 {
								break
							}
							start += advance
						}
					}
				}
			})
		}
	}
}
