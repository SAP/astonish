package tools

import (
	"context"
	"errors"
	"net"
)

// dialFirstReachable dials the already-authorized addresses in DNS order and
// returns the first connection that succeeds. Callers authorize every address
// before calling it. Dialing only the first answer fails on hosts whose first
// record is IPv6 when the cluster or node has no IPv6 route ("network is
// unreachable"), even though the IPv4 records work.
func dialFirstReachable(ctx context.Context, network, port string, ips []net.IPAddr) (net.Conn, error) {
	if len(ips) == 0 {
		return nil, errors.New("empty DNS answer")
	}
	var errs []error
	for _, ip := range ips {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
		if err == nil {
			return conn, nil
		}
		errs = append(errs, err)
		if ctx.Err() != nil {
			break
		}
	}
	return nil, errors.Join(errs...)
}
