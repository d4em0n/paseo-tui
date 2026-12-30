package main

// Fork-only update notices and self-update. CI builds are selected from the
// authenticated main workflow and verified against the artifact digest and
// checksum manifest. Stable releases additionally require the embedded,
// fork-specific Ed25519 signing key. The upstream key is never trusted here.

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"golang.org/x/mod/semver"
)

const (
	repoSlug       = "d4em0n/paseo-tui"
	checkInterval  = 24 * time.Hour
	noCheckEnv     = "PASEO_TUI_NO_UPDATE_CHECK"
	maxArchiveSize = 256 << 20
)

//go:embed keys/release.pub.pem
var releasePublicKeyPEM []byte // upstream key retained only for original signature tests

//go:embed keys/fork-release.pub.pem
var forkReleasePublicKeyPEM []byte

// updateCheck is turned off by --no-update-check or PASEO_TUI_NO_UPDATE_CHECK.
var updateCheck = true

type ghRelease struct {
	TagName    string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	HTMLURL    string `json:"html_url"`
	Assets     []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
	} `json:"assets"`
}

func (r *ghRelease) assetURL(name string) string {
	for _, a := range r.Assets {
		if a.Name == name {
			return a.URL
		}
	}
	return ""
}

// isRelease reports whether v is a released version (not "dev" or a dirty local build).
func isRelease(v string) bool {
	return semver.IsValid(v) && !strings.Contains(v, "dirty") && !strings.Contains(semver.Prerelease(v), "-g")
}

// newer reports whether latest is a newer version than current.
func newer(latest, current string) bool {
	return semver.IsValid(latest) && semver.IsValid(current) && semver.Compare(latest, current) > 0
}

var httpClient = newGitHubHTTPClient()

func httpGet(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "paseo-tui/"+version)
	if strings.HasPrefix(url, "https://api.github.com/") {
		req.Header.Set("Accept", "application/vnd.github+json")
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, errors.New("GitHub request failed (network or redirect error)")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, githubStatusError{resp.StatusCode}
	}
	return readLimited(resp.Body, limit)
}

func fetchLatestRelease(ctx context.Context) (*ghRelease, error) {
	data, err := httpGet(ctx, "https://api.github.com/repos/"+repoSlug+"/releases/latest", 1<<20)
	if err != nil {
		return nil, err
	}
	var rel ghRelease
	if err := json.Unmarshal(data, &rel); err != nil {
		return nil, fmt.Errorf("reading the latest release: %w", err)
	}
	if rel.Draft || rel.Prerelease || !semver.IsValid(rel.TagName) || semver.Prerelease(rel.TagName) != "" {
		return nil, fmt.Errorf("latest release has an unexpected tag %q", rel.TagName)
	}
	return &rel, nil
}

// ---------- background check for the TUI ----------

type updateAvailableMsg struct{ version string }
type updateCache struct {
	Checked time.Time `json:"checked"`
	Current string    `json:"current"`
	Latest  string    `json:"latest"`
}

func updateCachePath() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "paseo-tui", "fork-ci-update-check.json")
}

// Background metadata checks are public, read-only, and never request
// credentials. Explicit update independently revalidates all gates and bytes.
func checkForUpdateCmd() tea.Cmd {
	if !updateCheck || os.Getenv(noCheckEnv) != "" || (!isForkCIVersion(version) && !isRelease(version)) {
		return nil
	}
	return func() tea.Msg {
		path := updateCachePath()
		var cache updateCache
		if data, err := os.ReadFile(path); err == nil {
			_ = json.Unmarshal(data, &cache)
		}
		now := time.Now()
		if cache.Current != version || now.Sub(cache.Checked) > checkInterval || cache.Checked.After(now) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			cache = updateCache{Checked: now, Current: version}
			g := newCIGitHub(false)
			if candidate, err := latestCI(ctx, g, runtime.GOOS); err == nil {
				if yes, e := ciIsNewer(ctx, g, candidate, version); e == nil && yes {
					cache.Latest = candidate.version()
				}
			}
			if path != "" {
				if data, err := json.Marshal(cache); err == nil {
					_ = os.MkdirAll(filepath.Dir(path), 0o755)
					_ = os.WriteFile(path, data, 0o600)
				}
			}
		}
		if isForkCIVersion(cache.Latest) && cache.Latest != version {
			return updateAvailableMsg{version: cache.Latest}
		}
		return nil
	}
}

// ---------- paseo-tui update ----------

func runUpdate(args []string) error {
	return runUpdateForPlatform(args, runtime.GOOS, runtime.GOARCH)
}
func runUpdateForPlatform(args []string, goos, goarch string) error {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	checkOnly := fs.Bool("check", false, "only report the available build")
	stable := fs.Bool("stable", false, "use a signed stable release of the fork instead of main CI")
	allowCrossBuilt := fs.Bool("allow-cross-built", false, "macOS development only: permit verified Ubuntu cross-build when the native Mac runner was never allocated")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: paseo-tui update [--check] [--stable | --allow-cross-built]\n\nInstall the latest platform-verified main CI build of d4em0n/paseo-tui. Use --stable for a signed fork release.")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected arguments; use paseo-tui update --help")
	}
	if *stable && *allowCrossBuilt {
		return errors.New("--allow-cross-built cannot be combined with --stable")
	}
	if *allowCrossBuilt && goos != "darwin" {
		return errors.New("--allow-cross-built is only for macOS development updates")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if *stable {
		return runStableUpdate(ctx, *checkOnly)
	}
	if _, _, err := platformArchive(goos, goarch); err != nil {
		return err
	}
	g := newCIGitHub(true)
	candidate, err := latestCIWithPolicy(ctx, g, goos, *allowCrossBuilt)
	if err != nil {
		return err
	}
	yes, err := ciIsNewer(ctx, g, candidate, version)
	if err != nil {
		return err
	}
	if !yes {
		if version == candidate.version() {
			fmt.Printf("paseo-tui %s is up to date (%s).\n", version, candidate.status())
		} else {
			fmt.Printf("No newer verified main CI build (installed %s; latest eligible %s).\n", version, candidate.version())
		}
		if candidate.MainHead != candidate.Run.HeadSHA {
			fmt.Println("A newer main commit is not yet eligible.")
		}
		return nil
	}
	fmt.Printf("paseo-tui %s is available (installed %s; %s).\n%s\n", candidate.version(), version, candidate.status(), candidate.url())
	if candidate.MainHead != candidate.Run.HeadSHA {
		fmt.Println("A newer main commit is not yet eligible; this is the latest verified build.")
	}
	if *checkOnly {
		if candidate.CrossBuilt {
			fmt.Println("Install it with: paseo-tui update --allow-cross-built")
		} else {
			fmt.Println("Install it with: paseo-tui update")
		}
		return nil
	}
	exe, err := updateExecutablePath()
	if err != nil {
		return err
	}
	if candidate.CrossBuilt {
		fmt.Println("Warning: this development build has not been native-tested on macOS.")
	}
	fmt.Println("Downloading and verifying the CI artifact…")
	bin, err := downloadCI(ctx, g, candidate, goos, goarch)
	if err != nil {
		return err
	}
	if err := revalidateCrossBuiltDarwin(ctx, g, candidate); err != nil {
		return err
	}
	if err := installVerifiedExecutable(exe, bin, candidate.version()); err != nil {
		return err
	}
	fmt.Printf("✓ paseo-tui %s installed at %s (artifact digest, archive checksum and exact commit verified)\n", candidate.version(), exe)
	return nil
}

func runStableUpdate(ctx context.Context, checkOnly bool) error {
	rel, err := fetchLatestRelease(ctx)
	if err != nil {
		var status githubStatusError
		if errors.As(err, &status) && status.code == http.StatusNotFound {
			return errors.New("no stable release has been published in d4em0n/paseo-tui; use paseo-tui update for the CI channel")
		}
		return err
	}
	if !validForkReleaseKey() {
		return fmt.Errorf("fork stable release %s exists, but this build has no trusted fork signing key; not installing. Use the verified CI channel", rel.TagName)
	}
	if isRelease(version) && !newer(rel.TagName, version) {
		fmt.Printf("paseo-tui %s is up to date on the stable channel.\n", version)
		return nil
	}
	fmt.Printf("Fork stable release %s is available (installed %s).\n", rel.TagName, version)
	if checkOnly {
		return nil
	}
	exe, err := updateExecutablePath()
	if err != nil {
		return err
	}
	archive, member, err := platformArchive(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return err
	}
	get := func(name string, limit int64) ([]byte, error) {
		want := "https://github.com/" + repoSlug + "/releases/download/" + rel.TagName + "/" + name
		if rel.assetURL(name) != want {
			return nil, fmt.Errorf("fork stable release %s has no expected %s asset", rel.TagName, name)
		}
		return httpGet(ctx, want, limit)
	}
	sums, err := get("checksums.txt", 1<<20)
	if err != nil {
		return err
	}
	sig, err := get("checksums.txt.sig", 4<<10)
	if err != nil {
		return err
	}
	if err := verifySignature(forkReleasePublicKeyPEM, sums, sig); err != nil {
		return err
	}
	data, err := get(archive, maxArchiveSize)
	if err != nil {
		return err
	}
	if err := verifyChecksum(sums, archive, data); err != nil {
		return err
	}
	bin, err := extractBinary(archive, data, member)
	if err != nil {
		return err
	}
	if err := installVerifiedExecutable(exe, bin, rel.TagName); err != nil {
		return err
	}
	fmt.Printf("✓ paseo-tui %s installed at %s (fork signature and checksum verified)\n", rel.TagName, exe)
	return nil
}

func validForkReleaseKey() bool {
	block, _ := pem.Decode(forkReleasePublicKeyPEM)
	if block == nil {
		return false
	}
	key, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return false
	}
	pub, ok := key.(ed25519.PublicKey)
	if !ok {
		return false
	}
	// An accidentally copied upstream key is not a fork trust anchor.
	upstream, _ := pem.Decode(releasePublicKeyPEM)
	if upstream != nil {
		if original, e := x509.ParsePKIXPublicKey(upstream.Bytes); e == nil {
			if u, ok := original.(ed25519.PublicKey); ok && bytes.Equal(u, pub) {
				return false
			}
		}
	}
	return true
}

// verifySignature checks a base64 Ed25519 signature of msg against a PEM public key.
func verifySignature(pubPEM, msg, sigB64 []byte) error {
	block, _ := pem.Decode(pubPEM)
	if block == nil {
		return errors.New("release public key: not PEM")
	}
	key, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return fmt.Errorf("release public key: %w", err)
	}
	pub, ok := key.(ed25519.PublicKey)
	if !ok {
		return errors.New("release public key: not Ed25519")
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sigB64)))
	if err != nil || !ed25519.Verify(pub, msg, sig) {
		return errors.New("checksums.txt has no valid signature from the paseo-tui release key; not installing")
	}
	return nil
}

// verifyChecksum validates the one exact manifest entry and refuses ambiguous duplicates.
func verifyChecksum(sums []byte, name string, data []byte) error {
	found := false
	for _, line := range strings.Split(string(sums), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 || strings.TrimPrefix(f[1], "*") != name {
			continue
		}
		if found {
			return fmt.Errorf("duplicate checksum for %s; not installing", name)
		}
		found = true
		expected, err := hex.DecodeString(f[0])
		sum := sha256.Sum256(data)
		if err != nil || !bytes.Equal(expected, sum[:]) {
			return fmt.Errorf("%s: checksum mismatch; not installing", name)
		}
	}
	if !found {
		return fmt.Errorf("checksum manifest has no entry for %s", name)
	}
	return nil
}

// extractBinary never extracts the archive to disk or follows an archive symlink.
func extractBinary(archive string, data []byte, member string) ([]byte, error) {
	if strings.HasSuffix(archive, ".zip") {
		return zipMember(data, member, maxArchiveSize)
	}
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	bounded := &io.LimitedReader{R: gz, N: 2*maxArchiveSize + 1}
	tr := tar.NewReader(bounded)
	var bin []byte
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if h.Name != member {
			continue
		}
		if bin != nil {
			return nil, fmt.Errorf("duplicate binary member %s", member)
		}
		if h.Typeflag != tar.TypeReg || h.Size < 0 || h.Size > maxArchiveSize {
			return nil, fmt.Errorf("invalid binary member %s", member)
		}
		bin, err = readLimited(tr, maxArchiveSize)
		if err != nil {
			return nil, err
		}
	}
	if bounded.N <= 0 {
		return nil, errors.New("tar archive exceeds decompression limit")
	}
	if len(bin) == 0 {
		return nil, fmt.Errorf("%s not found in %s", member, archive)
	}
	return bin, nil
}

// hasPacman reports whether this is an Arch-based system; a variable so tests can fake it.
var hasPacman = func() bool { _, err := os.Stat("/usr/bin/pacman"); return err == nil }

// packageManager names the package manager that owns exe, if any, and how to update with it.
// paseo-tui update never overwrites a binary a package manager owns: its database would go stale.
func packageManager(exe string) (name, cmd string) {
	p := filepath.ToSlash(exe)
	switch {
	case strings.Contains(p, "/Cellar/") || strings.Contains(p, "/homebrew/") || strings.Contains(p, "/linuxbrew/"):
		// brew upgrade only refreshes taps once its auto-update interval (a day) has passed
		return "Homebrew", "install the fork CI archive separately"
	case strings.Contains(strings.ToLower(p), "/scoop/apps/"):
		return "Scoop", "install the fork CI archive separately"
	case strings.HasPrefix(p, "/nix/store/"):
		return "Nix", "update your Nix configuration to use the fork"
	case p == "/usr/bin/paseo-tui" && hasPacman():
		return "the AUR (paseo-tui-bin)", "install the fork CI archive separately from paseo-tui-bin"
	case p == "/usr/bin/paseo-tui":
		return "a .deb, .rpm or .apk package", "install the new package from " +
			"https://github.com/" + repoSlug + "/releases/latest"
	}
	return "", ""
}

// updateHint is the footer's "how to update" text for this install.
func updateHint() string {
	exe, err := os.Executable()
	if err == nil {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		if pm, cmd := packageManager(exe); pm != "" {
			if strings.HasPrefix(cmd, "install the new package") {
				return "download it from GitHub"
			}
			return cmd
		}
	}
	return "run paseo-tui update"
}
