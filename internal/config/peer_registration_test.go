package config

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/envvars"
)

func TestSetDefaultsReadsDisablePeerRegistration(t *testing.T) {
	t.Setenv(envvars.DisablePeerRegistration, "true")

	cfg := &Config{}
	cfg.setDefaults(t.TempDir(), "")
	require.True(t, cfg.Options.DisablePeerRegistration)

	t.Setenv(envvars.DisablePeerRegistration, "false")
	cfg = &Config{}
	cfg.setDefaults(t.TempDir(), "")
	require.False(t, cfg.Options.DisablePeerRegistration)
}
