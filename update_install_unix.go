//go:build linux || darwin

package main

import (
	"fmt"
	"os"
	"syscall"
)

// Every parent directory must be root-owned and not writable by unprivileged
// users. Otherwise a local symlink/rename race would make a sudo-assisted
// write unsafe.
func trustedRootInstallDir() error {
	for _, p := range []string{"/", "/usr", "/usr/local", "/usr/local/bin"} {
		st, err := os.Lstat(p)
		if err != nil {
			return err
		}
		sys, ok := st.Sys().(*syscall.Stat_t)
		if !ok || sys.Uid != 0 || !st.IsDir() || st.Mode().Perm()&0o022 != 0 {
			return fmt.Errorf("administrator-assisted install refused: %s is not a protected root-owned directory", p)
		}
	}
	return nil
}
