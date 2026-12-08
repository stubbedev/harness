//go:build !linux && !windows

package claudesession

import "errors"

var errUnsupportedPlatform = errors.New("peer inbox sockets are not available on this platform")
