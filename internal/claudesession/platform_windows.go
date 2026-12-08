//go:build windows

package claudesession

import "errors"

var errUnsupportedPlatform = errors.New("peer inbox sockets are not available on this platform")
