package flood

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
)

// ResyncError means that the firings after the requested position were evicted.
type ResyncError struct{}

func (*ResyncError) Error() string { return "the server lost the position: resync" }

// Collect reads the alert stream at url and calls onFrame for every firing; recv is
// when the server received the tick, in ns. tickSymbol is empty unless that was a tick of
// the other symbol of a pair rule. The byte slices are valid only during the call. It returns the id to pass as
// lastEventID in order to continue right after the last firing reported;
// lastEventID "" opens the stream without one. The error is nil when the server
// ended the stream and a *ResyncError when firings were lost. Anything else in
// the stream that is not a complete firing is an error too, never skipped.
func Collect(
	ctx context.Context, client *http.Client, url, lastEventID string,
	onFrame func(id uint64, ruleID, symbol, tickSymbol []byte, fireNo, n uint64, up bool, recv int64),
) (last string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return lastEventID, err
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Accept-Encoding", "identity")
	if lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}
	resp, err := client.Do(req)
	if err != nil {
		return lastEventID, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return lastEventID, fmt.Errorf("GET %s: %s", url, resp.Status)
	}

	in := bufio.NewReaderSize(resp.Body, 1<<20)
	lastBytes := []byte(lastEventID)
	var id, event, data []byte
	for {
		line, err := in.ReadSlice('\n')
		if err == io.EOF {
			if len(line)+len(id)+len(event)+len(data) > 0 {
				return string(lastBytes), io.ErrUnexpectedEOF
			}
			return string(lastBytes), nil
		}
		if err != nil {
			return string(lastBytes), err
		}
		line = bytes.TrimRight(line, "\r\n")
		if len(line) > 0 {
			name, value, _ := bytes.Cut(line, []byte{':'})
			value = bytes.TrimPrefix(value, []byte{' '})
			switch string(name) {
			case "id":
				id = append(id[:0], value...)
			case "event":
				event = append(event[:0], value...)
			case "data":
				data = append(data, value...)
			}
			continue
		}

		switch {
		case string(event) == "resync":
			if len(id) > 0 {
				lastBytes = id
			}
			return string(lastBytes), &ResyncError{}
		case len(event) > 0:
			return string(lastBytes), fmt.Errorf("unknown event %q", event)
		case len(data) > 0:
			seq, err := parseUint(id)
			if err != nil {
				return string(lastBytes), fmt.Errorf("frame id: %w", err)
			}
			f, err := parseFiring(data)
			if err != nil {
				return string(lastBytes), fmt.Errorf("frame %d: %w in %s", seq, err, data)
			}
			onFrame(seq, f.ruleID, f.symbol, f.tickSymbol, f.fireNo, f.n, f.up, int64(f.recv))
			lastBytes = append(lastBytes[:0], id...)
		case len(id) > 0:
			return string(lastBytes), fmt.Errorf("frame %s has no data", id)
		}
		id, data = id[:0], data[:0]
	}
}

type firing struct {
	ruleID, symbol, tickSymbol []byte
	fireNo, n                  uint64
	recv                       uint64
	up                         bool
}

var errSyntax = errors.New("malformed JSON")

// parseFiring reads the members of the top-level object only: a series may have
// an "n" of its own.
func parseFiring(data []byte) (firing, error) {
	const all = 1<<6 - 1
	var f firing
	found := 0
	if len(data) == 0 || data[0] != '{' {
		return f, errSyntax
	}
	for rest := data[1:]; ; {
		keyLen := valueLen(rest)
		if keyLen < 2 || rest[0] != '"' || keyLen >= len(rest) || rest[keyLen] != ':' {
			return f, errSyntax
		}
		key := rest[1 : keyLen-1]
		rest = rest[keyLen+1:]
		size := valueLen(rest)
		if size <= 0 || size >= len(rest) {
			return f, errSyntax
		}
		value := rest[:size]
		var err error
		switch string(key) {
		case "rule_id":
			f.ruleID, err = text(value)
			found |= 1
		case "symbol":
			f.symbol, err = text(value)
			found |= 2
		case "tick_symbol":
			f.tickSymbol, err = text(value)
		case "fire_no":
			f.fireNo, err = parseUint(value)
			found |= 4
		case "n":
			f.n, err = parseUint(value)
			found |= 8
		case "dir":
			f.up = string(value) == `"up"`
			if !f.up && string(value) != `"down"` {
				err = fmt.Errorf("dir %s", value)
			}
			found |= 16
		case "recv_ns":
			f.recv, err = parseUint(value)
			found |= 32
		}
		if err != nil {
			return f, err
		}
		end := rest[size]
		rest = rest[size+1:]
		switch {
		case end == ',':
		case end == '}' && len(rest) == 0 && found == all:
			return f, nil
		case end == '}' && len(rest) == 0:
			return f, errors.New("a field is missing")
		default:
			return f, errSyntax
		}
	}
}

// valueLen returns the length of the compact JSON value at the start of b, or -1
// if it does not end in b.
func valueLen(b []byte) int {
	depth := 0
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '"':
			for i++; i < len(b) && b[i] != '"'; i++ {
				if b[i] == '\\' {
					i++
				}
			}
			if i >= len(b) {
				return -1
			}
			if depth == 0 {
				return i + 1
			}
		case '{', '[':
			depth++
		case '}', ']':
			if depth == 0 {
				return i
			}
			depth--
			if depth == 0 {
				return i + 1
			}
		case ',', ':':
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// text returns the contents of a JSON string.
func text(value []byte) ([]byte, error) {
	if value[0] != '"' {
		return nil, fmt.Errorf("%s is not a string", value)
	}
	if bytes.IndexByte(value, '\\') < 0 {
		return value[1 : len(value)-1], nil
	}
	var s string
	err := json.Unmarshal(value, &s)
	return []byte(s), err
}

func parseUint(b []byte) (uint64, error) { return strconv.ParseUint(string(b), 10, 64) }
