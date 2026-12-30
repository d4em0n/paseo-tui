package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

func updateExecutablePath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return "", err
	}
	if pm, cmd := packageManager(exe); pm != "" {
		return "", fmt.Errorf("paseo-tui was installed with %s; self-update won't overwrite its package database: %s", pm, cmd)
	}
	info, err := os.Stat(exe)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("installed executable is not a regular file")
	}
	return exe, nil
}

// Write a complete, synced file beside its destination, then rename it over
// the old inode. On Unix running processes retain the old executable until
// restart, and there is no ETXTBSY window from copying over a running binary.
func writeAtomic(dest string, data []byte, mode os.FileMode, executable bool) error {
	dir := filepath.Dir(dest)
	tmp, err := os.CreateTemp(dir, ".paseo-tui-update-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if executable && runtime.GOOS == "windows" {
		// Windows permits renaming a running executable but may not permit
		// replacing it. Keep the old image until the next start can remove it.
		old := dest + ".old"
		if err := os.Remove(old); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("previous executable is still in use; close other paseo-tui sessions before updating: %w", err)
		}
		if err := os.Rename(dest, old); err != nil {
			return fmt.Errorf("cannot move the running Windows executable; close other paseo-tui sessions and retry: %w", err)
		}
		if err := os.Rename(name, dest); err != nil {
			if restore := os.Rename(old, dest); restore != nil {
				return fmt.Errorf("replacement failed (%v), and restoring the old executable failed (%v); original binary preserved at %s", err, restore, old)
			}
			return err
		}
		return nil
	}
	if err := os.Rename(name, dest); err != nil {
		return err
	}
	if dirFile, e := os.Open(dir); e == nil {
		_ = dirFile.Sync()
		_ = dirFile.Close()
	}
	return nil
}

func replaceExecutable(exe string, bin []byte) error {
	return writeAtomic(exe, bin, 0o755, true)
}

// Best-effort marker is consumed only when its SHA-256 matches the installed
// file. A marker failure cannot make a successfully installed binary invalid.
type updateMarker struct {
	Version     string    `json:"version"`
	SHA256      string    `json:"sha256"`
	InstalledAt time.Time `json:"installedAt"`
}

func installVerifiedExecutable(exe string, bin []byte, version string) error {
	markerSHA := sha256.Sum256(bin)
	marker, _ := json.Marshal(updateMarker{Version: version, SHA256: hex.EncodeToString(markerSHA[:]), InstalledAt: time.Now().UTC()})
	markerPath := exe + ".paseo-update.json"
	if err := replaceExecutable(exe, bin); err == nil {
		_ = writeAtomic(markerPath, marker, 0o644, false)
		return nil
	} else if !errors.Is(err, os.ErrPermission) {
		return err
	} else if exe != "/usr/local/bin/paseo-tui" || runtime.GOOS == "windows" {
		return fmt.Errorf("no permission to replace %s; install the verified fork archive with your package owner or in a user-owned directory: %w", exe, err)
	}
	// A common manual installation used 'sudo cp ... /usr/local/bin/'. Keep
	// GitHub credentials and downloads unprivileged; sudo only installs bytes
	// that have already passed the cryptographic and provenance checks.
	fmt.Println("The verified update is ready. Administrator permission is needed only to replace /usr/local/bin/paseo-tui.")
	if err := sudoAtomicWrite(exe, bin, "0755"); err != nil {
		return fmt.Errorf("verified update was not installed: %w", err)
	}
	_ = sudoAtomicWrite(markerPath, marker, "0644")
	return nil
}

func sudoTool(names ...string) (string, error) {
	for _, name := range names {
		if st, e := os.Stat(name); e == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0 {
			return name, nil
		}
	}
	return "", fmt.Errorf("required system tool unavailable: %s", strings.Join(names, ", "))
}

// No shell, no token as an argument, and no privileged source checkout or
// temporary file supplied by a caller. Root creates a random file in the
// trusted destination directory. Verified bytes travel over stdin to tee;
// the old path is untouched until the same-directory rename succeeds.
func privilegedInstallEnv() []string {
	// A privileged file replacement has no reason to inherit API keys,
	// GitHub auth, SSH agent sockets, or provider credentials.
	env := []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	for _, name := range []string{"TERM", "LANG", "LC_ALL", "LC_CTYPE", "LC_MESSAGES"} {
		if value := os.Getenv(name); value != "" {
			env = append(env, name+"="+value)
		}
	}
	return env
}

func sudoAtomicWrite(dest string, data []byte, mode string) error {
	if dest != "/usr/local/bin/paseo-tui" && dest != "/usr/local/bin/paseo-tui.paseo-update.json" {
		return errors.New("administrator install path is not supported")
	}
	if err := trustedRootInstallDir(); err != nil {
		return err
	}
	sudo, err := sudoTool("/usr/bin/sudo", "/bin/sudo")
	if err != nil {
		return err
	}
	mktemp, err := sudoTool("/usr/bin/mktemp", "/bin/mktemp")
	if err != nil {
		return err
	}
	tee, err := sudoTool("/usr/bin/tee", "/bin/tee")
	if err != nil {
		return err
	}
	chmod, err := sudoTool("/usr/bin/chmod", "/bin/chmod")
	if err != nil {
		return err
	}
	mv, err := sudoTool("/usr/bin/mv", "/bin/mv")
	if err != nil {
		return err
	}
	rm, err := sudoTool("/usr/bin/rm", "/bin/rm")
	if err != nil {
		return err
	}
	run := func(input io.Reader, output io.Writer, args ...string) error {
		cmd := exec.Command(sudo, append([]string{"--"}, args...)...)
		cmd.Env = privilegedInstallEnv()
		cmd.Stdin = input
		cmd.Stdout = output
		cmd.Stderr = os.Stderr
		return cmd.Run()
	}
	var result bytes.Buffer
	if err := run(os.Stdin, &result, mktemp, "/usr/local/bin/.paseo-tui-update-XXXXXXXXXX"); err != nil {
		return err
	}
	temp := strings.TrimSpace(result.String())
	if filepath.Dir(temp) != "/usr/local/bin" || !strings.HasPrefix(filepath.Base(temp), ".paseo-tui-update-") ||
		len(filepath.Base(temp)) != len(".paseo-tui-update-XXXXXXXXXX") {
		return errors.New("unexpected administrator temporary path")
	}
	defer func() {
		cmd := exec.Command(sudo, "-n", "--", rm, "-f", temp)
		cmd.Env = privilegedInstallEnv()
		cmd.Stderr = io.Discard
		cmd.Stdout = io.Discard
		_ = cmd.Run()
	}()
	if err := run(bytes.NewReader(data), io.Discard, tee, temp); err != nil {
		return err
	}
	if err := run(os.Stdin, io.Discard, chmod, mode, temp); err != nil {
		return err
	}
	if err := run(os.Stdin, io.Discard, mv, "-f", temp, dest); err != nil {
		return err
	}
	return nil
}

func cleanupOldExecutable() {
	if runtime.GOOS != "windows" {
		return
	}
	if exe, err := os.Executable(); err == nil {
		_ = os.Remove(exe + ".old")
	}
}
