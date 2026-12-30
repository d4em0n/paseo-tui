package main

// The fork's update channel is a platform-approved CI build of main, not an
// upstream release, a pull request, or an artifact selected merely by name.
// Trust comes from GitHub's authenticated metadata, exact run/commit identity,
// the artifact SHA-256 digest, and the inner archive's SHA-256 manifest.
import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
)

const (
	forkRepoID      = int64(1517461713)
	ciWorkflow      = ".github/workflows/ci.yml"
	ciArtifactName  = "paseo-tui-ci"
	ciVersionPrefix = "dev-d4em0n-"
	githubAPI       = "https://api.github.com"
	maxMetadata     = 8 << 20
	maxCIArtifact   = 256 << 20
)

var fullSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)
var ciVersionPattern = regexp.MustCompile(`^dev-d4em0n-[0-9a-f]{12}$`)

type repoIdentity struct {
	ID       int64  `json:"id"`
	FullName string `json:"full_name"`
}

func isFork(r repoIdentity) bool {
	return r.ID == forkRepoID && strings.EqualFold(r.FullName, repoSlug)
}

type ciRun struct {
	ID             int64        `json:"id"`
	Number         int64        `json:"run_number"`
	Attempt        int          `json:"run_attempt"`
	HeadBranch     string       `json:"head_branch"`
	HeadSHA        string       `json:"head_sha"`
	Path           string       `json:"path"`
	Event          string       `json:"event"`
	Status         string       `json:"status"`
	Conclusion     string       `json:"conclusion"`
	Repository     repoIdentity `json:"repository"`
	HeadRepository repoIdentity `json:"head_repository"`
}

// GitHub marks an otherwise platform-ready run queued again if an unrelated
// runner is still waiting. Per-platform completed jobs and artifact provenance
// are the actual readiness gate; a queued run alone can never qualify.
func (r ciRun) trusted() bool {
	return r.ID > 0 && r.Number > 0 && r.Attempt > 0 && fullSHA.MatchString(r.HeadSHA) &&
		r.HeadBranch == "main" && r.Event == "push" && r.Path == ciWorkflow &&
		(r.Status == "queued" || r.Status == "in_progress" || r.Status == "completed") &&
		isFork(r.Repository) && isFork(r.HeadRepository)
}

type ciJob struct {
	Name       string    `json:"name"`
	RunID      int64     `json:"run_id"`
	Attempt    int       `json:"run_attempt"`
	HeadSHA    string    `json:"head_sha"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
	Started    time.Time `json:"started_at"`
	Completed  time.Time `json:"completed_at"`
	RunnerID   int64     `json:"runner_id"`
	RunnerName string    `json:"runner_name"`
	Steps      []struct {
		Name       string `json:"name"`
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
	} `json:"steps"`
}

func (j ciJob) stepPassed(name string) bool {
	found := 0
	for _, step := range j.Steps {
		if step.Name == name {
			if step.Status != "completed" || step.Conclusion != "success" {
				return false
			}
			found++
		}
	}
	return found == 1
}

type ciArtifact struct {
	ID      int64     `json:"id"`
	Name    string    `json:"name"`
	Expired bool      `json:"expired"`
	Bytes   int64     `json:"size_in_bytes"`
	Digest  string    `json:"digest"`
	Created time.Time `json:"created_at"`
	Expires time.Time `json:"expires_at"`
	Run     struct {
		ID         int64  `json:"id"`
		RepoID     int64  `json:"repository_id"`
		HeadRepoID int64  `json:"head_repository_id"`
		HeadBranch string `json:"head_branch"`
		HeadSHA    string `json:"head_sha"`
	} `json:"workflow_run"`
}

func (a ciArtifact) trusted(r ciRun, cross ciJob, now time.Time) bool {
	digest, err := hex.DecodeString(strings.TrimPrefix(a.Digest, "sha256:"))
	return a.ID > 0 && a.Name == ciArtifactName && !a.Expired && a.Bytes > 0 && a.Bytes <= maxCIArtifact &&
		strings.HasPrefix(a.Digest, "sha256:") && err == nil && len(digest) == sha256.Size &&
		a.Expires.After(now) && !a.Created.IsZero() &&
		!a.Created.Before(cross.Started.Add(-2*time.Second)) && !a.Created.After(cross.Completed.Add(2*time.Second)) &&
		a.Run.ID == r.ID && a.Run.RepoID == forkRepoID && a.Run.HeadRepoID == forkRepoID &&
		a.Run.HeadBranch == "main" && a.Run.HeadSHA == r.HeadSHA
}

type ciCandidate struct {
	Run        ciRun
	Artifact   ciArtifact
	MainHead   string
	CrossBuilt bool // explicit development opt-in: Darwin runner never allocated
}

func (c *ciCandidate) version() string { return ciVersionPrefix + c.Run.HeadSHA[:12] }
func (c *ciCandidate) url() string {
	return fmt.Sprintf("https://github.com/%s/actions/runs/%d", repoSlug, c.Run.ID)
}
func (c *ciCandidate) status() string {
	if c.CrossBuilt {
		return "development macOS cross-build from Ubuntu; Darwin test binaries compiled, NOT native macOS-tested"
	}
	if c.Run.Status == "completed" && c.Run.Conclusion == "success" {
		return "all CI jobs passed"
	}
	state := c.Run.Status
	if state == "completed" {
		state = c.Run.Conclusion
	}
	return fmt.Sprintf("%s platform gates passed; overall CI: %s", runtime.GOOS, state)
}

func targetTestJob(goos string) (string, string, error) {
	switch goos {
	case "linux":
		return "Test (ubuntu-latest)", "go test (race detector)", nil
	case "darwin":
		return "Test (macos-latest)", "go test (race detector)", nil
	case "windows":
		return "Test (windows-latest)", "go test", nil
	default:
		return "", "", fmt.Errorf("no CI build for %s", goos)
	}
}

// A target may be released from CI when its own native tests and every shared
// gate passed. Do not mistake an unrelated cancelled/queued macOS runner for a
// Linux failure, nor claim the aggregate workflow succeeded in that case.
func platformPassed(r ciRun, jobs []ciJob, goos string) (ciJob, bool) {
	testName, testStep, err := targetTestJob(goos)
	if err != nil {
		return ciJob{}, false
	}
	required := map[string][]string{
		"Bridge bundle":                  {"Timeline and send-policy regression tests"},
		"Lint":                           {"govulncheck", "go vet", "go.mod is tidy", "gofmt"},
		"Compile every release platform": {"Cross-compile and package CI binaries", "Verify CI binary provenance and checksums", "Upload CI binaries"},
		testName:                         {testStep},
	}
	var cross ciJob
	for _, j := range jobs {
		steps, needed := required[j.Name]
		if !needed {
			continue
		}
		if j.RunID != r.ID || j.HeadSHA != r.HeadSHA || j.Attempt < 1 || j.Attempt > r.Attempt ||
			j.Status != "completed" || j.Conclusion != "success" || j.Started.IsZero() || j.Completed.Before(j.Started) {
			return ciJob{}, false
		}
		for _, step := range steps {
			if !j.stepPassed(step) {
				return ciJob{}, false
			}
		}
		if j.Name == "Compile every release platform" {
			cross = j
		}
		delete(required, j.Name)
	}
	// Reject duplicate names: they can otherwise make an ambiguous job set
	// look good when the first one passed and a second one failed.
	for name := range map[string]bool{"Bridge bundle": true, "Lint": true, "Compile every release platform": true, testName: true} {
		count := 0
		for _, j := range jobs {
			if j.Name == name {
				count++
			}
		}
		if count != 1 {
			return ciJob{}, false
		}
	}
	return cross, len(required) == 0
}

// Opt-in fallback only for development Darwin builds whose native runner
// was never allocated. A failed, started, ambiguously missing or duplicated
// Mac job can never qualify. Linux tests and all shared gates must pass,
// including explicit Darwin test compilation and real artifact verification.
func crossBuiltDarwinPassed(r ciRun, jobs []ciJob) (ciJob, bool) {
	cross, ok := platformPassed(r, jobs, "linux")
	if !ok || !cross.stepPassed("Cross-compile Darwin test binaries") || !cross.stepPassed("Verify live CI artifact download") {
		return ciJob{}, false
	}
	count := 0
	for _, j := range jobs {
		if j.Name != "Test (macos-latest)" {
			continue
		}
		count++
		if j.RunID != r.ID || j.HeadSHA != r.HeadSHA || j.Attempt < 1 || j.Attempt > r.Attempt || j.RunnerID != 0 || j.RunnerName != "" || len(j.Steps) != 0 {
			return ciJob{}, false
		}
		unavailable := j.Status == "queued" && j.Conclusion == "" || j.Status == "completed" && j.Conclusion == "cancelled" && !j.Completed.IsZero() && !j.Completed.Before(j.Started)
		if !unavailable {
			return ciJob{}, false
		}
	}
	return cross, count == 1
}

type githubStatusError struct{ code int }

func (e githubStatusError) Error() string { return fmt.Sprintf("GitHub API returned HTTP %d", e.code) }

type ciGitHub struct {
	http       *http.Client
	allowAuth  bool
	token      string
	triedToken bool
	loadToken  func(context.Context) (string, error)
}

func newCIGitHub(allowAuth bool) *ciGitHub {
	return &ciGitHub{http: newGitHubHTTPClient(), allowAuth: allowAuth, loadToken: githubAuthToken}
}

// The service may redirect an artifact ZIP to signed object storage. Never
// forward the GitHub credential, even to a subdomain or a same-host redirect.
func newGitHubHTTPClient() *http.Client {
	return &http.Client{Timeout: 60 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 6 || req.URL.Scheme != "https" || req.URL.User != nil {
			return errors.New("unsafe GitHub download redirect")
		}
		req.Header.Del("Authorization")
		req.Header.Del("Referer")
		req.Header.Del("Cookie")
		// The REST endpoint negotiates JSON, then redirects to an opaque
		// archive URL. Object storage does not speak GitHub API media types.
		if req.URL.Hostname() != "api.github.com" {
			req.Header.Del("Accept")
			req.Header.Del("X-GitHub-Api-Version")
		}
		return nil
	}}
}

func githubAuthToken(ctx context.Context) (string, error) {
	for _, key := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		if s := strings.TrimSpace(os.Getenv(key)); s != "" {
			return s, nil
		}
	}
	gh, err := exec.LookPath("gh")
	if err == nil {
		// Token is never placed in argv, logs, URLs or a persistent cache.
		token, e := exec.CommandContext(ctx, gh, "auth", "token", "--hostname", "github.com").Output()
		if e == nil && strings.TrimSpace(string(token)) != "" {
			return strings.TrimSpace(string(token)), nil
		}
	}
	return "", errors.New("GitHub artifact download needs authentication: run gh auth login --hostname github.com, or set a read-only GH_TOKEN with Actions access, then retry")
}

func (g *ciGitHub) one(ctx context.Context, path string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, githubAPI+"/repos/"+repoSlug+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "paseo-tui/"+version)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	// Download an artifact is a REST endpoint that returns a redirect,
	// not a raw release asset endpoint. GitHub requires this REST media
	// type even for /actions/artifacts/{id}/zip (octet-stream can yield 415).
	req.Header.Set("Accept", "application/vnd.github+json")
	if g.token != "" {
		req.Header.Set("Authorization", "Bearer "+g.token)
	}
	resp, err := g.http.Do(req)
	if err != nil {
		// net/http errors may contain a redirected presigned URL. Do not log it.
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("GitHub request failed (network or redirect error)")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, githubStatusError{resp.StatusCode}
	}
	return readLimited(resp.Body, limit)
}

func (g *ciGitHub) get(ctx context.Context, path string, limit int64, archive bool) ([]byte, error) {
	data, err := g.one(ctx, path, limit)
	var status githubStatusError
	if !g.allowAuth || !errors.As(err, &status) || (status.code != 401 && status.code != 403 && status.code != 404) || g.triedToken {
		return data, err
	}
	g.triedToken = true
	token, authErr := g.loadToken(ctx)
	if authErr != nil {
		return nil, authErr
	}
	g.token = token
	data, err = g.one(ctx, path, limit)
	if archive && errors.As(err, &status) && (status.code == 401 || status.code == 403 || status.code == 404) {
		return nil, errors.New("GitHub rejected artifact access; check gh auth status --hostname github.com or a GH_TOKEN with read-only Actions access")
	}
	return data, err
}
func (g *ciGitHub) json(ctx context.Context, path string, out any) error {
	data, err := g.get(ctx, path, maxMetadata, false)
	if err != nil {
		return err
	}
	if err = json.Unmarshal(data, out); err != nil {
		return errors.New("invalid GitHub API response")
	}
	return nil
}

func (g *ciGitHub) commit(ctx context.Context, ref string) (string, error) {
	if ref != "main" && !regexp.MustCompile(`^[0-9a-f]{12,40}$`).MatchString(ref) {
		return "", errors.New("invalid commit reference")
	}
	var result struct {
		SHA string `json:"sha"`
	}
	if err := g.json(ctx, "/commits/"+ref, &result); err != nil {
		return "", err
	}
	if !fullSHA.MatchString(result.SHA) || (ref != "main" && !strings.HasPrefix(result.SHA, ref)) {
		return "", errors.New("unexpected GitHub commit identity")
	}
	return result.SHA, nil
}

func (g *ciGitHub) compare(ctx context.Context, base, head string) (string, error) {
	if !fullSHA.MatchString(base) || !fullSHA.MatchString(head) {
		return "", errors.New("invalid commit identity")
	}
	if base == head {
		return "identical", nil
	}
	var r struct {
		Status string `json:"status"`
	}
	if err := g.json(ctx, "/compare/"+base+"..."+head+"?per_page=1", &r); err != nil {
		return "", err
	}
	switch r.Status {
	case "identical", "ahead", "behind", "diverged":
		return r.Status, nil
	}
	return "", errors.New("unexpected GitHub compare response")
}

func latestCI(ctx context.Context, g *ciGitHub, goos string) (*ciCandidate, error) {
	return latestCIWithPolicy(ctx, g, goos, false)
}
func latestCIWithPolicy(ctx context.Context, g *ciGitHub, goos string, allowCrossBuilt bool) (*ciCandidate, error) {
	if _, _, err := targetTestJob(goos); err != nil {
		return nil, err
	}
	main, err := g.commit(ctx, "main")
	if err != nil {
		return nil, err
	}
	var runs struct {
		Runs []ciRun `json:"workflow_runs"`
	}
	if err := g.json(ctx, "/actions/workflows/ci.yml/runs?branch=main&event=push&per_page=50", &runs); err != nil {
		return nil, err
	}
	// Run number records creation, not a rerun's updated timestamp.
	sort.Slice(runs.Runs, func(i, j int) bool { return runs.Runs[i].Number > runs.Runs[j].Number })
	for _, r := range runs.Runs {
		if !r.trusted() {
			continue
		}
		var response struct {
			Jobs  []ciJob `json:"jobs"`
			Total int     `json:"total_count"`
		}
		if err := g.json(ctx, fmt.Sprintf("/actions/runs/%d/jobs?filter=latest&per_page=100", r.ID), &response); err != nil {
			return nil, err
		}
		if response.Total != len(response.Jobs) {
			return nil, errors.New("incomplete GitHub jobs response")
		}
		cross, ok := platformPassed(r, response.Jobs, goos)
		crossBuilt := false
		if !ok && goos == "darwin" && allowCrossBuilt {
			cross, ok = crossBuiltDarwinPassed(r, response.Jobs)
			crossBuilt = ok
		}
		if !ok {
			continue
		}
		var artifacts struct {
			Artifacts []ciArtifact `json:"artifacts"`
			Total     int          `json:"total_count"`
		}
		if err := g.json(ctx, fmt.Sprintf("/actions/runs/%d/artifacts?per_page=100", r.ID), &artifacts); err != nil {
			return nil, err
		}
		if artifacts.Total != len(artifacts.Artifacts) {
			return nil, errors.New("incomplete GitHub artifact response")
		}
		var selected *ciArtifact
		for _, a := range artifacts.Artifacts {
			if !a.trusted(r, cross, time.Now()) {
				continue
			}
			if selected != nil {
				return nil, errors.New("multiple matching CI artifacts; refusing ambiguous update")
			}
			copy := a
			selected = &copy
		}
		if selected == nil {
			continue
		}
		relation, err := g.compare(ctx, r.HeadSHA, main)
		if err != nil {
			return nil, err
		}
		if relation != "ahead" && relation != "identical" {
			continue
		}
		return &ciCandidate{Run: r, Artifact: *selected, MainHead: main, CrossBuilt: crossBuilt}, nil
	}
	if goos == "darwin" && allowCrossBuilt {
		return nil, fmt.Errorf("no eligible native-tested or Ubuntu-cross-verified macOS development artifact is available in %s yet", repoSlug)
	}
	return nil, fmt.Errorf("no unexpired, %s-verified main CI artifact is available in %s yet", goos, repoSlug)
}

// Recheck before replacing the installed executable: a previously queued
// Mac runner may have started or failed while the archive was downloading.
func revalidateCrossBuiltDarwin(ctx context.Context, g *ciGitHub, c *ciCandidate) error {
	if !c.CrossBuilt {
		return nil
	}
	var response struct {
		Jobs  []ciJob `json:"jobs"`
		Total int     `json:"total_count"`
	}
	if err := g.json(ctx, fmt.Sprintf("/actions/runs/%d/jobs?filter=latest&per_page=100", c.Run.ID), &response); err != nil {
		return err
	}
	if response.Total != len(response.Jobs) {
		return errors.New("incomplete GitHub jobs response")
	}
	if _, ok := platformPassed(c.Run, response.Jobs, "darwin"); ok {
		return nil
	}
	if _, ok := crossBuiltDarwinPassed(c.Run, response.Jobs); !ok {
		return errors.New("macOS CI eligibility changed during download; retry update after native tests finish")
	}
	return nil
}

func isForkCIVersion(v string) bool { return ciVersionPattern.MatchString(v) }

// Do not accidentally replace an ahead or divergent fork branch build with
// older main merely because the two short hashes differ.
func ciIsNewer(ctx context.Context, g *ciGitHub, c *ciCandidate, current string) (bool, error) {
	if current == c.version() {
		return false, nil
	}
	if !isForkCIVersion(current) {
		if isRelease(current) {
			return true, nil
		} // explicit default channel is CI
		return false, errors.New("this is a local development build; update its source checkout with git pull && make")
	}
	installed, err := g.commit(ctx, strings.TrimPrefix(current, ciVersionPrefix))
	if err != nil {
		return false, err
	}
	relation, err := g.compare(ctx, installed, c.Run.HeadSHA)
	if err != nil {
		return false, err
	}
	switch relation {
	case "ahead":
		return true, nil
	case "identical", "behind":
		return false, nil
	default:
		return false, errors.New("installed fork build and verified main build are on different histories; refusing automatic branch replacement")
	}
}

func platformArchive(goos, goarch string) (archive, member string, err error) {
	if _, _, err = targetTestJob(goos); err != nil {
		return
	}
	if goarch != "amd64" && goarch != "arm64" {
		err = fmt.Errorf("no CI build for %s/%s", goos, goarch)
		return
	}
	base := "paseo-tui_" + goos + "_" + goarch
	if goos == "windows" {
		return base + ".zip", base + "/paseo-tui.exe", nil
	}
	return base + ".tar.gz", base + "/paseo-tui", nil
}

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("download exceeds %d byte limit", limit)
	}
	return data, nil
}

func zipMember(data []byte, name string, limit int64) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	var selected *zip.File
	for _, f := range zr.File {
		if f.Name != name {
			continue
		}
		if selected != nil {
			return nil, fmt.Errorf("duplicate archive member %s", name)
		}
		if !f.Mode().IsRegular() || f.UncompressedSize64 > uint64(limit) {
			return nil, fmt.Errorf("invalid archive member %s", name)
		}
		selected = f
	}
	if selected == nil {
		return nil, fmt.Errorf("archive member %s is missing", name)
	}
	rc, err := selected.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return readLimited(rc, limit)
}

func extractCIArtifact(data []byte, c *ciCandidate, goos, goarch string) ([]byte, error) {
	digest := sha256.Sum256(data)
	if c.Artifact.Digest != "sha256:"+hex.EncodeToString(digest[:]) {
		return nil, errors.New("CI artifact digest mismatch; not installing")
	}
	archive, member, err := platformArchive(goos, goarch)
	if err != nil {
		return nil, err
	}
	sums, err := zipMember(data, "SHA256SUMS", 1<<20)
	if err != nil {
		return nil, err
	}
	nested, err := zipMember(data, archive, maxArchiveSize)
	if err != nil {
		return nil, err
	}
	if err := verifyChecksum(sums, archive, nested); err != nil {
		return nil, err
	}
	bin, err := extractBinary(archive, nested, member)
	if err != nil {
		return nil, err
	}
	info, err := buildinfo.Read(bytes.NewReader(bin))
	if err != nil {
		return nil, errors.New("CI archive does not contain the expected Go executable")
	}
	if err := validateCIBuildInfo(info, c.Run.HeadSHA, goos, goarch); err != nil {
		return nil, err
	}
	return bin, nil
}

func validateCIBuildInfo(info *buildinfo.BuildInfo, sha, goos, goarch string) error {
	if info == nil || info.Path != "github.com/emielvangoor/paseo-tui" {
		return errors.New("CI executable has an unexpected Go module")
	}
	settings := map[string]string{}
	for _, s := range info.Settings {
		if _, ok := settings[s.Key]; ok {
			return errors.New("ambiguous executable build metadata")
		}
		settings[s.Key] = s.Value
	}
	if settings["GOOS"] != goos || settings["GOARCH"] != goarch || settings["vcs"] != "git" ||
		settings["vcs.revision"] != sha || settings["vcs.modified"] != "false" || settings["-buildmode"] != "exe" {
		return errors.New("CI executable does not match the exact clean commit or requested platform; not installing")
	}
	return nil
}

func downloadCIArtifactBytes(ctx context.Context, g *ciGitHub, c *ciCandidate) ([]byte, error) {
	if !c.Artifact.Expires.After(time.Now()) {
		return nil, errors.New("CI artifact expired; retry update discovery")
	}
	return g.get(ctx, fmt.Sprintf("/actions/artifacts/%d/zip", c.Artifact.ID), maxCIArtifact, true)
}
func downloadCI(ctx context.Context, g *ciGitHub, c *ciCandidate, goos, goarch string) ([]byte, error) {
	data, err := downloadCIArtifactBytes(ctx, g, c)
	if err != nil {
		return nil, err
	}
	return extractCIArtifact(data, c, goos, goarch)
}
