package trust

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestInlineBundleLimit(t *testing.T) {
	// Such an environment cannot normally survive execve on a 4 KiB-page host.
	// Set it after startup to exercise the diagnostic without relying on the kernel.
	t.Setenv("BROKER_CA_FILE", "")
	t.Setenv("BROKER_CA_PEM", strings.Repeat("x", 193351))
	_, err := Config()
	require.ErrorContains(t, err, "193351")
	require.ErrorContains(t, err, "131072")
	require.ErrorContains(t, err, "BROKER_CA_FILE")
}
