package cmd

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/stubbedev/harness/internal/ui/keys"
)

// TestErrNoProviderNamesTheSetupKey is #174: telling someone to "run
// harness" does not set a provider up, so the refusal names the key that
// does.
func TestErrNoProviderNamesTheSetupKey(t *testing.T) {
	t.Parallel()

	err := errNoProvider()
	require.Contains(t, err.Error(), "harness")
	require.Contains(t, err.Error(), keys.Active().Models.Help().Key)
}
