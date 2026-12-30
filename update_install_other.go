//go:build !linux && !darwin

package main

import "errors"

func trustedRootInstallDir() error {
	return errors.New("administrator-assisted install is not supported on this platform")
}
