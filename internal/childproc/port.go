// Package childproc holds what every engine program Moviestracker runs needs,
// whichever engine it is: tying the child's lifetime to Moviestracker and
// finding it a free loopback port.
package childproc

import (
	"fmt"
	"net"
	"strconv"
	"time"
)

// PortFree reports whether nothing listens on port on loopback.
func PortFree(port int) bool {
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return false
	}
	_ = ln.Close()
	// macOS lets 127.0.0.1:port be bound while another program listens on
	// every interface (*:port), which then answers on loopback too: a port
	// anyone answers on is not free.
	conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
	if err != nil {
		return true
	}
	_ = conn.Close()
	return false
}

// AnyPort returns a loopback port nothing listens on now.
func AnyPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("find a free port: %w", err)
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

// LoopbackPort is preferred when it is free on loopback, else any free port.
func LoopbackPort(preferred int) (int, error) {
	if PortFree(preferred) {
		return preferred, nil
	}
	return AnyPort()
}
