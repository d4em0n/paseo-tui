//go:build !windows

package main

import "syscall"

// Bubble Tea has restored the terminal before this replaces only our process.
// The terminal's existing shell, remote connection and other panes stay intact.
func executeRestart(path string, args, env []string) (bool, error) {
	return false, syscall.Exec(path, args, env)
}
