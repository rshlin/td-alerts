package framing

import (
	"bytes"
	"io"

	"td-alerts/internal/ports"
)

// SSE frames one message per server-sent event: its data lines joined with LF. Lines end
// with LF or CRLF; the lone CR that the standard also allows is not supported.
func SSE() ports.Framing {
	return framingFunc(func(io.Writer) ports.Framer { return new(sse) })
}

// sse holds offsets into the unread bytes of the current event.
type sse struct {
	started            bool // the first line, which may begin with a byte order mark, is done
	line               int  // start of the first line not yet handled
	scanned            int  // no LF between line and here
	hasData            bool
	dataStart, dataEnd int
}

func (f *sse) Next(buf []byte) (msg []byte, advance int, err error) {
	for {
		i := bytes.IndexByte(buf[f.scanned:], '\n')
		if i < 0 {
			f.scanned = len(buf)
			return nil, 0, nil
		}
		next := f.scanned + i + 1
		if !f.started {
			f.started = true
			if bytes.HasPrefix(buf[:next], []byte("\ufeff")) {
				f.line = len("\ufeff")
			}
		}
		line := trimCR(buf[f.line : next-1])
		if len(line) == 0 {
			msg = buf[f.dataStart:f.dataEnd]
			*f = sse{started: true}
			return nonEmpty(msg), next, nil
		}
		if value, ok := dataValue(line); ok {
			f.addData(buf, value, f.line+len(line))
		}
		f.line, f.scanned = next, next
	}
}

// addData records a value that ends at offset end of buf. Further values of an event
// move down behind the first one, over the field name and line end between them, so the
// message stays contiguous.
func (f *sse) addData(buf, value []byte, end int) {
	if !f.hasData {
		f.hasData = true
		f.dataStart, f.dataEnd = end-len(value), end
		return
	}
	buf[f.dataEnd] = '\n'
	f.dataEnd++
	f.dataEnd += copy(buf[f.dataEnd:], value)
}

func dataValue(line []byte) (value []byte, ok bool) {
	rest, ok := bytes.CutPrefix(line, []byte("data"))
	if !ok || len(rest) == 0 {
		return rest, ok
	}
	if rest[0] != ':' {
		return nil, false
	}
	return bytes.TrimPrefix(rest[1:], []byte(" ")), true
}
