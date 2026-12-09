package commands

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
)

// Only unlink an unmounted socket whose listener is definitely gone. A failed
// Docker ping is insufficient: a live socket might reject HTTP or require auth.
func newCheckSocketCommand() *cobra.Command {
	return &cobra.Command{Use: "dind-clean-socket PATH", Hidden: true, Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error { return cleanSocket(args[0]) }}
}
func cleanSocket(path string) error {
	if !filepath.IsAbs(path) {
		return errors.New("daemon socket path must be absolute")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSocket == 0 {
		return errors.New("refusing non-socket or symbolic link at daemon socket path")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	for line := range strings.SplitSeq(string(mounts), "\n") {
		parts := strings.Fields(line)
		if len(parts) > 4 {
			mount := unescape.Replace(parts[4])
			if mount != "/" && (mount == resolved || strings.HasPrefix(resolved, mount+"/") && parts[3] != "/") {
				return errors.New("refusing mounted daemon socket; do not mount a host Docker socket into DinD")
			}
		}
	}
	conn, err := net.DialTimeout("unix", resolved, time.Second)
	if err == nil {
		conn.Close()
		return errors.New("refusing live daemon socket")
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("cannot confirm stale daemon socket: %w", err)
	}
	if err := os.Remove(resolved); err != nil {
		return err
	}
	fmt.Println("[argo-runner-dind] removed stale socket", resolved)
	return nil
}
