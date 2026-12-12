//go:build !linux

package claudesession

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProcessIdentityIsUnsupportedOffLinux(t *testing.T) {
	t.Parallel()
	_, _, err := processIdentity()
	require.ErrorIs(t, err, errors.ErrUnsupported)
}

func TestRegisterReportsWhyItIsUnsupported(t *testing.T) {
	t.Parallel()
	sessions := t.TempDir()
	registry, err := Register(t.Context(), RegisterOptions{SessionsDir: sessions, SocketDir: t.TempDir()})
	require.ErrorIs(t, err, errors.ErrUnsupported)
	require.ErrorContains(t, err, "cross-session registration is unavailable")
	require.Nil(t, registry)
}
