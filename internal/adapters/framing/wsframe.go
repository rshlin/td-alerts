package framing

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"

	"td-alerts/internal/ports"
)

// Opcodes of RFC 6455, section 5.2.
const (
	OpContinuation = 0x0
	OpText         = 0x1
	OpBinary       = 0x2
	OpClose        = 0x8
	OpPing         = 0x9
	OpPong         = 0xa
)

const (
	finBit     = 0x80
	maskBit    = 0x80
	controlBit = 0x08

	maxMessage        = 64 << 20
	maxControlPayload = 125

	noStatus = 1005
)

// WebSocket frames RFC 6455 messages. It answers ping and close frames through the
// connection, one Write per frame, and returns a CloseError after a close frame.
func WebSocket() ports.Framing {
	return framingFunc(func(w io.Writer) ports.Framer { return &wsFramer{w: w} })
}

// CloseError reports that the peer closed the connection. errors.Is(err, io.EOF) holds.
type CloseError struct {
	Code uint16 // RFC 6455, section 7.4; 1005 if the peer gave none
	// Reason is the peer's text. It may repeat the API key, so Error leaves it out.
	Reason string
}

func (e CloseError) Error() string { return fmt.Sprintf("websocket: closed with code %d", e.Code) }

func (e CloseError) Unwrap() error { return io.EOF }

type wsFramer struct {
	w       io.Writer
	joining bool
	joined  []byte // fragments of the current message; keeps its largest capacity
	reply   []byte
}

func (f *wsFramer) Next(buf []byte) (msg []byte, advance int, err error) {
	if len(buf) < 2 {
		return nil, 0, nil
	}
	fin, opcode := buf[0]&finBit != 0, buf[0]&0x0f
	if err := f.check(buf[0], buf[1]); err != nil {
		return nil, 0, err
	}

	header, size := 2, uint64(buf[1]&^maskBit)
	switch size {
	case 126:
		header = 4
		if len(buf) < header {
			return nil, 0, nil
		}
		size = uint64(binary.BigEndian.Uint16(buf[2:]))
	case 127:
		header = 10
		if len(buf) < header {
			return nil, 0, nil
		}
		size = binary.BigEndian.Uint64(buf[2:])
	}
	limit := uint64(maxMessage)
	if opcode == OpContinuation {
		limit -= uint64(len(f.joined))
	}
	if size > limit {
		return nil, 0, fmt.Errorf("websocket: message above %d bytes", maxMessage)
	}

	masked := buf[1]&maskBit != 0
	if masked {
		header += 4
	}
	advance = header + int(size)
	if len(buf) < advance {
		return nil, 0, nil
	}
	payload := buf[header:advance]
	if masked {
		applyMask(payload, binary.LittleEndian.Uint32(buf[header-4:]))
	}

	switch opcode {
	case OpPing:
		return nil, advance, f.send(OpPong, payload)
	case OpPong:
		return nil, advance, nil
	case OpClose:
		closed := CloseError{Code: noStatus}
		var code []byte
		if len(payload) >= 2 {
			code = payload[:2]
			closed = CloseError{Code: binary.BigEndian.Uint16(code), Reason: string(payload[2:])}
		}
		// The peer may be gone already; its close matters more than a failed reply.
		_ = f.send(OpClose, code)
		return nil, advance, closed
	case OpText, OpBinary:
		if fin {
			return nonEmpty(payload), advance, nil
		}
		f.joined = f.joined[:0]
	}
	f.joined = append(f.joined, payload...)
	f.joining = !fin
	if !fin {
		return nil, advance, nil
	}
	return nonEmpty(f.joined), advance, nil
}

// check validates the first two bytes of a frame.
func (f *wsFramer) check(b0, b1 byte) error {
	if b0&0x70 != 0 {
		return errors.New("websocket: reserved bits are set")
	}
	switch opcode := b0 & 0x0f; opcode {
	case OpContinuation:
		if !f.joining {
			return errors.New("websocket: continuation without a first fragment")
		}
	case OpText, OpBinary:
		if f.joining {
			return errors.New("websocket: new message before the end of a fragmented one")
		}
	case OpClose, OpPing, OpPong:
		if b0&finBit == 0 || b1&^maskBit > maxControlPayload {
			return errors.New("websocket: control frame is fragmented or too long")
		}
	default:
		return fmt.Errorf("websocket: unknown opcode %#x", opcode)
	}
	return nil
}

func (f *wsFramer) send(opcode byte, payload []byte) error {
	f.reply = AppendFrame(f.reply[:0], opcode, payload, true)
	_, err := f.w.Write(f.reply)
	return err
}

// AppendFrame appends one unfragmented frame to dst. A client must mask its frames, a
// server must not.
func AppendFrame(dst []byte, opcode byte, payload []byte, mask bool) []byte {
	var bit byte
	if mask {
		bit = maskBit
	}
	dst = append(dst, finBit|opcode)
	switch n := len(payload); {
	case n <= 125:
		dst = append(dst, bit|byte(n))
	case n <= 0xffff:
		dst = binary.BigEndian.AppendUint16(append(dst, bit|126), uint16(n))
	default:
		dst = binary.BigEndian.AppendUint64(append(dst, bit|127), uint64(n))
	}
	if !mask {
		return append(dst, payload...)
	}
	key := rand.Uint32()
	dst = binary.LittleEndian.AppendUint32(dst, key)
	start := len(dst)
	dst = append(dst, payload...)
	applyMask(dst[start:], key)
	return dst
}

// applyMask masks or unmasks p. The first byte on the wire is the low byte of key.
func applyMask(p []byte, key uint32) {
	wide := uint64(key)<<32 | uint64(key)
	for len(p) >= 8 {
		binary.LittleEndian.PutUint64(p, binary.LittleEndian.Uint64(p)^wide)
		p = p[8:]
	}
	for i := range p {
		p[i] ^= byte(wide >> (8 * i))
	}
}
