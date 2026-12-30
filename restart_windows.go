//go:build windows

package main

import (
	"os"
	"os/exec"
)

// Windows cannot exec over the running image. Run the replacement attached
// to the same console and streams; the old launcher simply waits and exits.
func executeRestart(path string, args, env []string) (bool, error) {
	cmd := exec.Command(path, args[1:]...)
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return false, err
	}
	return true, cmd.Wait()
}
