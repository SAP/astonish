package tools

import (
	"context"
	"errors"
	"net"
	"time"
)

// dialAttemptMax bounds one address attempt, so an address whose packets are
// silently dropped cannot use up the caller's whole budget before the next
// address is tried.
const dialAttemptMax = 5 * time.Second

// dialFirstReachable dials the already-authorized addresses in DNS order and
// returns the first connection that succeeds. Callers authorize every address
// before calling it. Dialing only the first answer fails on hosts whose first
// record is IPv6 when the cluster or node has no IPv6 route ("network is
// unreachable"), even though the IPv4 records work. Each attempt gets at most
// dialAttemptMax, or an equal share of the remaining deadline.
func dialFirstReachable(ctx context.Context, network, port string, ips []net.IPAddr) (net.Conn, error) {
	return dialFirstReachableWith(ctx, network, port, ips, dialAttemptMax)
}

func dialFirstReachableWith(ctx context.Context, network, port string, ips []net.IPAddr, attemptMax time.Duration) (net.Conn, error) {
	if len(ips) == 0 {
		return nil, errors.New("empty DNS answer")
	}
	var errs []error
	for i, ip := range ips {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		timeout := attemptMax
		if deadline, ok := ctx.Deadline(); ok {
			if share := time.Until(deadline) / time.Duration(len(ips)-i); share < timeout {
				timeout = share
			}
		}
		conn, err := (&net.Dialer{Timeout: timeout}).DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
		if err == nil {
			return conn, nil
		}
		errs = append(errs, err)
	}
	return nil, errors.Join(errs...)
}
