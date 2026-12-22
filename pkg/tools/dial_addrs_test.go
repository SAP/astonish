package tools

import (
	"context"
	"net"
	"testing"
	"time"
)

func TestDialFirstReachableFallsBackToNextAddress(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		if c, err := ln.Accept(); err == nil {
			_ = c.Close()
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	// ::1 cannot be dialed over tcp4, standing in for an IPv6 first answer on
	// a node without an IPv6 route; the IPv4 listener must still be reached.
	unreachable := net.IPAddr{IP: net.ParseIP("::1")}
	ctx := context.Background()
	conn, err := dialFirstReachable(ctx, "tcp4", port, []net.IPAddr{unreachable, {IP: net.ParseIP("127.0.0.1")}})
	if err != nil {
		t.Fatalf("expected fallback to the reachable address, got %v", err)
	}
	_ = conn.Close()
}

func TestDialFirstReachableReportsAllFailures(t *testing.T) {
	if _, err := dialFirstReachable(context.Background(), "tcp4", "1", []net.IPAddr{{IP: net.ParseIP("::1")}}); err == nil {
		t.Fatal("expected an error when no address is reachable")
	}
	if _, err := dialFirstReachable(context.Background(), "tcp", "1", nil); err == nil {
		t.Fatal("expected an error for an empty answer")
	}
}

// An address whose packets are dropped (TEST-NET-1 is not routed) must not use
// up the whole budget: the next address is still tried within it.
func TestDialFirstReachableHangingFirstAddress(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		if c, err := ln.Accept(); err == nil {
			_ = c.Close()
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	start := time.Now()
	conn, err := dialFirstReachableWith(ctx, "tcp4", port, []net.IPAddr{{IP: net.ParseIP("192.0.2.1")}, {IP: net.ParseIP("127.0.0.1")}}, 300*time.Millisecond)
	if err != nil {
		t.Fatalf("second address not reached: %v", err)
	}
	_ = conn.Close()
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("first attempt was not bounded: %s", elapsed)
	}
}
