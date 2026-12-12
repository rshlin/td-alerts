// Package transport holds what the feed transports share.
package transport

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net"
	"syscall"
	"time"
)

// OpenTimeout bounds everything from the dial to the server's response head.
const OpenTimeout = 10 * time.Second

// readBufferSize lets the kernel hold a burst while the reader is busy.
const readBufferSize = 6 << 20

// RequestError returns err if its text is safe to log. Other errors may quote what the
// server sent, and a server may repeat the request's URL with the API key in it.
func RequestError(err error) error {
	_, network := errors.AsType[net.Error](err)
	_, certificate := errors.AsType[*tls.CertificateVerificationError](err)
	if network || certificate || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return err
	}
	return errors.New("request failed, details withheld as they may repeat the URL")
}

// Dial connects over TCP and asks for a large receive buffer. It also returns the size
// the kernel reports, which may be smaller than the request; Linux reports double the
// size it was given. The size is 0 when it is unknown.
func Dial(ctx context.Context, addr string) (conn net.Conn, readBuffer int, err error) {
	var d net.Dialer
	conn, err = d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, 0, err
	}
	tcp := conn.(*net.TCPConn)
	if err := tcp.SetReadBuffer(readBufferSize); err != nil {
		slog.Warn("feed socket keeps its default receive buffer", "error", err)
	}
	if raw, err := tcp.SyscallConn(); err == nil {
		_ = raw.Control(func(fd uintptr) {
			readBuffer, _ = syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF)
		})
	}
	return conn, readBuffer, nil
}
