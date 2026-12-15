package sandbox

import (
	"errors"
	"io"
	"net"
	"strconv"
	"sync"
	"time"
)

// RunSupervisorPortRelay connects stdin/stdout to 127.0.0.1:port. It is run by
// the immutable outer binary (astonish-host run-supervisor port-relay) in the
// session's network namespace, outside the workload: it reads no environment,
// executes nothing and reaches only loopback. Callers authorize the port.
func RunSupervisorPortRelay(port int, in io.Reader, out io.Writer) error {
	if port < 1 || port > 65535 {
		return errors.New("sandbox: port-relay port must be 1-65535")
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 10*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(conn, in)
		if tc, ok := conn.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	_, err = io.Copy(out, conn)
	// The peer closed; stop waiting on stdin, which may never reach EOF.
	_ = conn.Close()
	if c, ok := in.(io.Closer); ok {
		_ = c.Close()
	}
	return err
}
