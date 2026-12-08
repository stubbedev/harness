//go:build windows

package claudesession

import (
	"context"
	"net"
	"strings"

	"github.com/Microsoft/go-winio"
)

const pipePrefix = `\\.\pipe\`

func dial(ctx context.Context, socket string) (net.Conn, error) {
	if !strings.HasPrefix(socket, pipePrefix) {
		socket = pipePrefix + socket
	}
	return winio.DialPipeContext(ctx, socket)
}
