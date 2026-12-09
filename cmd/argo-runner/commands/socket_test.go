package commands

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDinDSocketGuard(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("DinD uses Linux mountinfo")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "docker.sock")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	require.NoError(t, err)
	l.SetUnlinkOnClose(false)
	require.ErrorContains(t, cleanSocket(path), "live")
	require.NoError(t, l.Close())
	link := filepath.Join(dir, "link")
	require.NoError(t, os.Symlink(path, link))
	require.Error(t, cleanSocket(link))
	require.NoError(t, cleanSocket(path))
	require.NoFileExists(t, path)
}
