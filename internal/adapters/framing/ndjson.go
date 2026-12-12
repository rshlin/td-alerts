// Package framing cuts the byte stream of a connection into messages without copying
// them.
//
// After advance == 0 the next call must get the same bytes, as Next left them, with
// more bytes behind them: the framers resume where they stopped. An empty message
// carries no ticks and is skipped in every format.
package framing

import (
	"bytes"
	"io"

	"td-alerts/internal/ports"
)

type framingFunc func(w io.Writer) ports.Framer

func (f framingFunc) NewFramer(w io.Writer) ports.Framer { return f(w) }

// NDJSON frames one message per line. Lines end with LF or CRLF.
func NDJSON() ports.Framing {
	return framingFunc(func(io.Writer) ports.Framer { return new(ndjson) })
}

type ndjson struct {
	scanned int // bytes at the front of buf known to hold no LF
}

func (f *ndjson) Next(buf []byte) (msg []byte, advance int, err error) {
	i := bytes.IndexByte(buf[f.scanned:], '\n')
	if i < 0 {
		f.scanned = len(buf)
		return nil, 0, nil
	}
	end := f.scanned + i
	f.scanned = 0
	return nonEmpty(trimCR(buf[:end])), end + 1, nil
}

func trimCR(line []byte) []byte {
	if n := len(line); n > 0 && line[n-1] == '\r' {
		return line[:n-1]
	}
	return line
}

func nonEmpty(msg []byte) []byte {
	if len(msg) == 0 {
		return nil
	}
	return msg
}
