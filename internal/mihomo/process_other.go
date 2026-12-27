//go:build !windows

package mihomo

import (
	"context"
	"os/exec"
)

// Non-Windows builds are for development. Only the direct child is owned.
func startCore(ctx context.Context, dir string, args, env []string) (int, func() error, error) {
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = dir
	cmd.Env = env
	if err := cmd.Start(); err != nil {
		return 0, nil, err
	}
	return cmd.Process.Pid, cmd.Wait, nil
}
