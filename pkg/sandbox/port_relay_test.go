package sandbox

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func TestPortRelayEchoesLoopback(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		line, _ := bufio.NewReader(c).ReadString('\n')
		_, _ = io.WriteString(c, "echo:"+line)
	}()
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- RunSupervisorPortRelay(l.Addr().(*net.TCPAddr).Port, strings.NewReader("hello\n"), &out)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("relay did not finish")
	}
	if out.String() != "echo:hello\n" {
		t.Fatalf("relay output %q", out.String())
	}
}

func TestPortRelayRejectsInvalidPort(t *testing.T) {
	for _, port := range []int{0, -1, 70000} {
		if err := RunSupervisorPortRelay(port, strings.NewReader(""), io.Discard); err == nil {
			t.Fatalf("port %d accepted", port)
		}
	}
}
