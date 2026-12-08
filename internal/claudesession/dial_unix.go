//go:build !windows

package claudesession

import (
	"context"
	"net"
)

func dial(ctx context.Context, socket string) (net.Conn, error) {
	var dialer net.Dialer
	return dialer.DialContext(ctx, "unix", socket)
}
