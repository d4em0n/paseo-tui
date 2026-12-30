package main

import (
	"archive/zip"
	"bufio"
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
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"
	"time"
)

var shaA = strings.Repeat("a", 40)
var shaB = strings.Repeat("b", 40)
var shaC = strings.Repeat("c", 40)
var fixtureNow = time.Now().UTC().Truncate(time.Second)

func fixtureRun(id int64, sha string) ciRun {
	return ciRun{ID: id, Number: id, Attempt: 1, HeadSHA: sha, HeadBranch: "main", Path: ciWorkflow, Event: "push", Status: "completed", Conclusion: "success",
		Repository: repoIdentity{forkRepoID, repoSlug}, HeadRepository: repoIdentity{forkRepoID, repoSlug}}
}
func fixtureJob(r ciRun, name string, steps ...string) ciJob {
	j := ciJob{Name: name, RunID: r.ID, Attempt: r.Attempt, HeadSHA: r.HeadSHA, Status: "completed", Conclusion: "success", Started: fixtureNow.Add(-2 * time.Minute), Completed: fixtureNow.Add(-time.Minute)}
	for _, name := range steps {
		j.Steps = append(j.Steps, struct {
			Name       string `json:"name"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
		}{name, "completed", "success"})
	}
	return j
}
func fixtureJobs(r ciRun) []ciJob {
	return []ciJob{
		fixtureJob(r, "Bridge bundle", "Timeline and send-policy regression tests"),
		fixtureJob(r, "Lint", "govulncheck", "go vet", "go.mod is tidy", "gofmt"),
		fixtureJob(r, "Compile every release platform", "Cross-compile and package CI binaries", "Verify CI binary provenance and checksums", "Upload CI binaries"),
		fixtureJob(r, "Test (ubuntu-latest)", "go test (race detector)"),
		fixtureJob(r, "Test (windows-latest)", "go test"),
		fixtureJob(r, "Test (macos-latest)", "go test (race detector)"),
	}
}
func fixtureArtifact(r ciRun) ciArtifact {
	a := ciArtifact{ID: r.ID + 100, Name: ciArtifactName, Bytes: 100, Digest: "sha256:" + strings.Repeat("a", 64), Created: fixtureNow.Add(-90 * time.Second), Expires: fixtureNow.Add(24 * time.Hour)}
	a.Run.ID = r.ID
	a.Run.RepoID = forkRepoID
	a.Run.HeadRepoID = forkRepoID
	a.Run.HeadBranch = "main"
	a.Run.HeadSHA = r.HeadSHA
	return a
}

type updaterTransport func(*http.Request) (*http.Response, error)

func (f updaterTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func apiFixture(t *testing.T, routes map[string]any) *ciGitHub {
	t.Helper()
	return &ciGitHub{http: &http.Client{Transport: updaterTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "api.github.com" || !strings.HasPrefix(req.URL.Path, "/repos/"+repoSlug+"/") {
			t.Fatalf("unexpected endpoint: %s", req.URL)
		}
		path := strings.TrimPrefix(req.URL.RequestURI(), "/repos/"+repoSlug)
		v, ok := routes[path]
		if !ok {
			t.Fatalf("unexpected API request: %s", path)
		}
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data)), Header: make(http.Header), Request: req}, nil
	})}}
}
func routesFor(runs []ciRun, main string) map[string]any {
	return map[string]any{
		"/commits/main": map[string]any{"sha": main},
		"/actions/workflows/ci.yml/runs?branch=main&event=push&per_page=50": map[string]any{"workflow_runs": runs},
	}
}
func addRunRoutes(routes map[string]any, r ciRun, jobs []ciJob, artifacts []ciArtifact) {
	routes[fmt.Sprintf("/actions/runs/%d/jobs?filter=latest&per_page=100", r.ID)] = map[string]any{"jobs": jobs, "total_count": len(jobs)}
	routes[fmt.Sprintf("/actions/runs/%d/artifacts?per_page=100", r.ID)] = map[string]any{"artifacts": artifacts, "total_count": len(artifacts)}
}

func TestLatestCIPerPlatformAndForkOnly(t *testing.T) {
	newer := fixtureRun(30, shaC)
	newer.Status = "queued" // aggregate re-enters queued while the Mac runner waits
	newer.Conclusion = ""
	older := fixtureRun(20, shaB)
	pr := fixtureRun(50, shaA)
	pr.Event = "pull_request"
	branch := fixtureRun(60, shaA)
	branch.HeadBranch = "fix/large-session-reliability"
	foreign := fixtureRun(70, shaA)
	foreign.HeadRepository = repoIdentity{99, "evil/paseo-tui"}
	// Deliberately unordered listing.
	routes := routesFor([]ciRun{older, foreign, newer, pr, branch}, shaC)
	j := fixtureJobs(newer)
	j[5].Conclusion = "cancelled"
	j[5].Steps = nil
	addRunRoutes(routes, newer, j, []ciArtifact{fixtureArtifact(newer)})
	addRunRoutes(routes, older, fixtureJobs(older), []ciArtifact{fixtureArtifact(older)})
	routes["/compare/"+shaB+"..."+shaC+"?per_page=1"] = map[string]any{"status": "ahead"}
	g := apiFixture(t, routes)
	for osName, want := range map[string]int64{"linux": 30, "windows": 30, "darwin": 20} {
		got, err := latestCI(context.Background(), g, osName)
		if err != nil || got.Run.ID != want {
			t.Fatalf("%s: got %+v %v", osName, got, err)
		}
		if osName != "darwin" && strings.Contains(got.status(), "all CI jobs passed") {
			t.Fatal("platform-only approval misrepresented aggregate result")
		}
	}
}

func crossDarwinJobs(r ciRun) []ciJob {
	j := fixtureJobs(r)
	j[2] = fixtureJob(r, "Compile every release platform", "Cross-compile Darwin test binaries", "Cross-compile and package CI binaries", "Verify CI binary provenance and checksums", "Upload CI binaries", "Verify live CI artifact download")
	j[5].Conclusion = "cancelled"
	j[5].Steps = nil
	return j
}

func TestCrossBuiltDarwinPolicy(t *testing.T) {
	r := fixtureRun(30, shaC)
	r.Conclusion = "failure" // aggregate gate remains failed
	if _, ok := platformPassed(r, crossDarwinJobs(r), "darwin"); ok {
		t.Fatal("default accepted untested Mac")
	}
	if _, ok := crossBuiltDarwinPassed(r, crossDarwinJobs(r)); !ok {
		t.Fatal("unallocated Mac runner rejected")
	}
	queued := crossDarwinJobs(r)
	queued[5].Status, queued[5].Conclusion = "queued", ""
	if _, ok := crossBuiltDarwinPassed(r, queued); !ok {
		t.Fatal("queued unallocated runner rejected")
	}
	tests := map[string]func([]ciJob) []ciJob{
		"failed native test":         func(j []ciJob) []ciJob { j[5].Conclusion = "failure"; return j },
		"skipped native test":        func(j []ciJob) []ciJob { j[5].Conclusion = "skipped"; return j },
		"runner allocated":           func(j []ciJob) []ciJob { j[5].RunnerID = 12; return j },
		"runner named":               func(j []ciJob) []ciJob { j[5].RunnerName = "mac"; return j },
		"started and cancelled":      func(j []ciJob) []ciJob { j[5].Steps = fixtureJob(r, "mac", "Set up job").Steps; return j },
		"running native test":        func(j []ciJob) []ciJob { j[5].Status = "in_progress"; j[5].Conclusion = ""; return j },
		"wrong native job commit":    func(j []ciJob) []ciJob { j[5].HeadSHA = shaA; return j },
		"missing native job":         func(j []ciJob) []ciJob { return j[:5] },
		"duplicate native job":       func(j []ciJob) []ciJob { return append(j, j[5]) },
		"failed Ubuntu test":         func(j []ciJob) []ciJob { j[3].Conclusion = "failure"; return j },
		"missing cross test compile": func(j []ciJob) []ciJob { j[2].Steps = j[2].Steps[1:]; return j },
		"failed live download":       func(j []ciJob) []ciJob { j[2].Steps[len(j[2].Steps)-1].Conclusion = "failure"; return j },
		"missing live download":      func(j []ciJob) []ciJob { j[2].Steps = j[2].Steps[:len(j[2].Steps)-1]; return j },
		"failed lint":                func(j []ciJob) []ciJob { j[1].Conclusion = "failure"; return j },
	}
	for name, f := range tests {
		t.Run(name, func(t *testing.T) {
			if _, ok := crossBuiltDarwinPassed(r, f(crossDarwinJobs(r))); ok {
				t.Fatal("ineligible cross-build accepted")
			}
		})
	}
}

func TestCrossBuiltDarwinDiscoveryAndCLI(t *testing.T) {
	r := fixtureRun(30, shaC)
	r.Conclusion = "failure"
	older := fixtureRun(20, shaB)
	routes := routesFor([]ciRun{r, older}, shaC)
	addRunRoutes(routes, r, crossDarwinJobs(r), []ciArtifact{fixtureArtifact(r)})
	addRunRoutes(routes, older, fixtureJobs(older), []ciArtifact{fixtureArtifact(older)})
	routes["/compare/"+shaB+"..."+shaC+"?per_page=1"] = map[string]any{"status": "ahead"}
	routes["/commits/"+shaA[:12]] = map[string]any{"sha": shaA}
	routes["/compare/"+shaA+"..."+shaB+"?per_page=1"] = map[string]any{"status": "ahead"}
	routes["/compare/"+shaA+"..."+shaC+"?per_page=1"] = map[string]any{"status": "ahead"}
	g := apiFixture(t, routes)
	native, err := latestCI(context.Background(), g, "darwin")
	if err != nil || native.Run.ID != older.ID || native.CrossBuilt {
		t.Fatalf("default changed: %+v %v", native, err)
	}
	cross, err := latestCIWithPolicy(context.Background(), g, "darwin", true)
	if err != nil || cross.Run.ID != r.ID || !cross.CrossBuilt || !strings.Contains(cross.status(), "NOT native macOS-tested") {
		t.Fatalf("wrong dev candidate: %+v %v", cross, err)
	}
	if err := revalidateCrossBuiltDarwin(context.Background(), g, cross); err != nil {
		t.Fatal(err)
	}
	failed := crossDarwinJobs(r)
	failed[5].Conclusion = "failure"
	addRunRoutes(routes, r, failed, []ciArtifact{fixtureArtifact(r)})
	if err := revalidateCrossBuiltDarwin(context.Background(), g, cross); err == nil {
		t.Fatal("failed native test installed after download")
	}
	addRunRoutes(routes, r, crossDarwinJobs(r), []ciArtifact{fixtureArtifact(r)})
	oldTransport, oldVersion := http.DefaultTransport, version
	http.DefaultTransport = g.http.Transport
	version = ciVersionPrefix + shaA[:12]
	defer func() { http.DefaultTransport = oldTransport; version = oldVersion }()
	if err := runUpdateForPlatform([]string{"--allow-cross-built", "--check"}, "darwin", "arm64"); err != nil {
		t.Fatal(err)
	}
	if err := runUpdateForPlatform([]string{"--allow-cross-built", "--stable", "--check"}, "darwin", "arm64"); err == nil {
		t.Fatal("stable bypass accepted")
	}
	if err := runUpdateForPlatform([]string{"--allow-cross-built", "--check"}, "linux", "amd64"); err == nil {
		t.Fatal("non-Mac opt-in accepted")
	}
}

func TestCIGatesFailClosed(t *testing.T) {
	r := fixtureRun(1, shaA)
	tests := map[string]func([]ciJob) []ciJob{
		"failed lint":      func(j []ciJob) []ciJob { j[1].Conclusion = "failure"; return j },
		"skipped security": func(j []ciJob) []ciJob { j[1].Steps[0].Conclusion = "skipped"; return j },
		"wrong commit":     func(j []ciJob) []ciJob { j[3].HeadSHA = shaB; return j },
		"wrong run":        func(j []ciJob) []ciJob { j[3].RunID = 99; return j },
		"missing test":     func(j []ciJob) []ciJob { return append(j[:3], j[4:]...) },
		"duplicate test":   func(j []ciJob) []ciJob { return append(j, j[3]) },
		"pending own test": func(j []ciJob) []ciJob { j[3].Status = "in_progress"; return j },
		"missing upload":   func(j []ciJob) []ciJob { j[2].Steps = j[2].Steps[:1]; return j },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			if _, ok := platformPassed(r, mutate(fixtureJobs(r)), "linux"); ok {
				t.Fatal("accepted unverified platform")
			}
		})
	}
	if _, ok := platformPassed(r, fixtureJobs(r), "linux"); !ok {
		t.Fatal("valid platform rejected")
	}
	cross := fixtureJobs(r)[2]
	a := fixtureArtifact(r)
	if !a.trusted(r, cross, fixtureNow) {
		t.Fatal("valid artifact rejected")
	}
	changes := []func(*ciArtifact){
		func(a *ciArtifact) { a.Digest = "" }, func(a *ciArtifact) { a.Expired = true }, func(a *ciArtifact) { a.Expires = fixtureNow.Add(-time.Minute) },
		func(a *ciArtifact) { a.Run.HeadBranch = "other" }, func(a *ciArtifact) { a.Run.HeadSHA = shaB }, func(a *ciArtifact) { a.Run.HeadRepoID = 99 },
		func(a *ciArtifact) { a.Run.ID = 99 }, func(a *ciArtifact) { a.Created = fixtureNow.Add(-3 * time.Minute) },
	}
	for i, mutate := range changes {
		b := a
		mutate(&b)
		if b.trusted(r, cross, fixtureNow) {
			t.Fatalf("accepted corrupt artifact identity %d", i)
		}
	}
}

func TestLatestCIRejectsNonAncestorAndExpiredNewer(t *testing.T) {
	rNewest := fixtureRun(3, shaC)
	rOther := fixtureRun(2, shaB)
	rOld := fixtureRun(1, shaA)
	routes := routesFor([]ciRun{rNewest, rOther, rOld}, shaC)
	expired := fixtureArtifact(rNewest)
	expired.Expired = true
	addRunRoutes(routes, rNewest, fixtureJobs(rNewest), []ciArtifact{expired})
	addRunRoutes(routes, rOther, fixtureJobs(rOther), []ciArtifact{fixtureArtifact(rOther)})
	addRunRoutes(routes, rOld, fixtureJobs(rOld), []ciArtifact{fixtureArtifact(rOld)})
	routes["/compare/"+shaB+"..."+shaC+"?per_page=1"] = map[string]any{"status": "diverged"}
	routes["/compare/"+shaA+"..."+shaC+"?per_page=1"] = map[string]any{"status": "ahead"}
	c, err := latestCI(context.Background(), apiFixture(t, routes), "linux")
	if err != nil || c.Run.ID != 1 {
		t.Fatalf("no correct fallback: %+v: %v", c, err)
	}
}

func TestCIRefusesDowngradeAndDivergence(t *testing.T) {
	c := &ciCandidate{Run: fixtureRun(1, shaB)}
	installed := ciVersionPrefix + shaA[:12]
	for _, status := range []string{"ahead", "behind", "diverged"} {
		g := apiFixture(t, map[string]any{
			"/commits/" + shaA[:12]:                           map[string]any{"sha": shaA},
			"/compare/" + shaA + "..." + shaB + "?per_page=1": map[string]any{"status": status},
		})
		got, err := ciIsNewer(context.Background(), g, c, installed)
		if got != (status == "ahead") || (err != nil) != (status == "diverged") {
			t.Fatalf("relation %s got %v %v", status, got, err)
		}
	}
	if got, err := ciIsNewer(context.Background(), nil, c, c.version()); got || err != nil {
		t.Fatal("same version was offered")
	}
	if got, err := ciIsNewer(context.Background(), nil, c, "dev"); got || err == nil {
		t.Fatal("local checkout was offered self update")
	}
}

func TestGitHubAuthAndRedirect(t *testing.T) {
	calls := 0
	tokens := 0
	g := &ciGitHub{allowAuth: true, loadToken: func(context.Context) (string, error) { tokens++; return "test-secret", nil }, http: &http.Client{Transport: updaterTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		status := 401
		if calls == 1 && req.Header.Get("Authorization") != "" {
			t.Fatal("unexpected initial credential")
		}
		if calls == 2 {
			if req.Header.Get("Authorization") != "Bearer test-secret" {
				t.Fatal("missing auth fallback")
			}
			status = 200
		}
		if req.URL.Host != "api.github.com" {
			t.Fatal("token sent to another service")
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("zip")), Header: make(http.Header), Request: req}, nil
	})}}
	data, err := g.get(context.Background(), "/actions/artifacts/123/zip", 100, true)
	if err != nil || string(data) != "zip" || calls != 2 || tokens != 1 {
		t.Fatalf("auth fallback failed: %s %v", data, err)
	}
	original, _ := http.NewRequest("GET", githubAPI, nil)
	original.Header.Set("Authorization", "Bearer test-secret")
	redirect, _ := http.NewRequest("GET", "https://storage.example.test/signed", nil)
	redirect.Header.Set("Authorization", "Bearer test-secret")
	redirect.Header.Set("Referer", "https://storage.example.test/signed?secret=private")
	redirect.Header.Set("Cookie", "session=secret")
	client := newGitHubHTTPClient()
	if err := client.CheckRedirect(redirect, []*http.Request{original}); err != nil || redirect.Header.Get("Authorization") != "" || redirect.Header.Get("Referer") != "" || redirect.Header.Get("Cookie") != "" {
		t.Fatal("redirect leaked credential")
	}
	redirect.URL = &url.URL{Scheme: "http", Host: "storage.example.test"}
	if client.CheckRedirect(redirect, []*http.Request{original}) == nil {
		t.Fatal("insecure redirect allowed")
	}
	g.allowAuth = false
	g.token = ""
	g.triedToken = false
	calls = 0
	tokens = 0
	_, _ = g.get(context.Background(), "/actions/artifacts/123/zip", 100, true)
	if tokens != 0 {
		t.Fatal("background check requested credentials")
	}
}

func asZip(t *testing.T, entries map[string][]byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for name, data := range entries {
		out, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = out.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
func digestOf(data []byte) string { d := sha256.Sum256(data); return hex.EncodeToString(d[:]) }
func TestCIArtifactDigestManifestAndExecutable(t *testing.T) {
	c := &ciCandidate{Run: fixtureRun(1, shaA)}
	archive, member, _ := platformArchive("windows", "amd64")
	nested := asZip(t, map[string][]byte{member: []byte("not an executable")})
	outer := asZip(t, map[string][]byte{archive: nested, "SHA256SUMS": []byte(digestOf(nested) + "  " + archive + "\n")})
	c.Artifact.Digest = "sha256:" + digestOf(outer)
	if _, err := extractCIArtifact(outer, c, "windows", "amd64"); err == nil || !strings.Contains(err.Error(), "Go executable") {
		t.Fatalf("non-Go payload accepted: %v", err)
	}
	tampered := append([]byte(nil), outer...)
	tampered[0] ^= 1
	if _, err := extractCIArtifact(tampered, c, "windows", "amd64"); err == nil || !strings.Contains(err.Error(), "digest") {
		t.Fatal("tampered artifact accepted")
	}
	outer = asZip(t, map[string][]byte{archive: nested, "SHA256SUMS": []byte(strings.Repeat("0", 64) + "  " + archive + "\n")})
	c.Artifact.Digest = "sha256:" + digestOf(outer)
	if _, err := extractCIArtifact(outer, c, "windows", "amd64"); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatal("wrong nested checksum accepted")
	}
	if err := verifyChecksum([]byte(digestOf(nested)+"  "+archive+"\n"+digestOf(nested)+"  "+archive+"\n"), archive, nested); err == nil {
		t.Fatal("duplicate checksum accepted")
	}
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for i := 0; i < 2; i++ {
		w, _ := zw.Create("duplicate")
		_, _ = w.Write([]byte("x"))
	}
	_ = zw.Close()
	if _, err := zipMember(b.Bytes(), "duplicate", 100); err == nil {
		t.Fatal("duplicate zip member accepted")
	}
}
func TestExactBuildInfo(t *testing.T) {
	b := &buildinfo.BuildInfo{Path: "github.com/emielvangoor/paseo-tui", Settings: []debug.BuildSetting{
		{Key: "GOOS", Value: "linux"}, {Key: "GOARCH", Value: "amd64"}, {Key: "vcs", Value: "git"},
		{Key: "vcs.revision", Value: shaA}, {Key: "vcs.modified", Value: "false"}, {Key: "-buildmode", Value: "exe"},
	}}
	if err := validateCIBuildInfo(b, shaA, "linux", "amd64"); err != nil {
		t.Fatal(err)
	}
	for _, v := range []struct{ sha, os, arch string }{{shaB, "linux", "amd64"}, {shaA, "windows", "amd64"}, {shaA, "linux", "arm64"}} {
		if validateCIBuildInfo(b, v.sha, v.os, v.arch) == nil {
			t.Fatal("incorrect build metadata accepted")
		}
	}
	b.Settings[4].Value = "true"
	if validateCIBuildInfo(b, shaA, "linux", "amd64") == nil {
		t.Fatal("dirty build accepted")
	}
}

func TestInstallMarkerAndNoPartialWrite(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "paseo-tui")
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	bin := []byte("verified new fixture")
	if err := installVerifiedExecutable(exe, bin, "dev-d4em0n-123456789012"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(exe)
	if err != nil || !bytes.Equal(data, bin) {
		t.Fatal("binary not installed")
	}
	data, err = os.ReadFile(exe + ".paseo-update.json")
	if err != nil {
		t.Fatal(err)
	}
	var marker updateMarker
	if err := json.Unmarshal(data, &marker); err != nil || marker.SHA256 != digestOf(bin) || marker.Version != "dev-d4em0n-123456789012" || marker.InstalledAt.IsZero() {
		t.Fatal("invalid update marker")
	}
	if err := sudoAtomicWrite(filepath.Join(filepath.Dir(exe), "arbitrary"), bin, "0755"); err == nil || !strings.Contains(err.Error(), "not supported") {
		t.Fatal("arbitrary privileged install path accepted")
	}
}
func TestForkSigningKeyFailsClosed(t *testing.T) {
	original := forkReleasePublicKeyPEM
	defer func() { forkReleasePublicKeyPEM = original }()
	if validForkReleaseKey() {
		t.Fatal("unset fork trust anchor accepted")
	}
	forkReleasePublicKeyPEM = releasePublicKeyPEM
	if validForkReleaseKey() {
		t.Fatal("upstream key accepted as fork trust anchor")
	}
	pub, _ := testKey(t)
	forkReleasePublicKeyPEM = pub
	if !validForkReleaseKey() {
		t.Fatal("valid independent fork public key rejected")
	}
}

// Exercise the actual HTTP redirect path with a strict REST endpoint,
// rather than calling CheckRedirect by itself.
func TestArtifactRESTMediaTypeAndStorageRedirect(t *testing.T) {
	for _, unauthorized := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(fmt.Sprint(unauthorized), func(t *testing.T) {
			calls, tokens := 0, 0
			client := newGitHubHTTPClient()
			client.Transport = updaterTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				status := http.StatusOK
				headers := make(http.Header)
				body := "zip"
				if req.URL.Host == "api.github.com" {
					if req.Header.Get("Accept") != "application/vnd.github+json" || req.Header.Get("X-GitHub-Api-Version") != "2022-11-28" {
						// Mirrors GitHub's strict REST media negotiation.
						status = http.StatusUnsupportedMediaType
					} else if calls == 1 {
						if req.Header.Get("Authorization") != "" {
							t.Fatal("initial request leaked credential")
						}
						status = unauthorized
					} else {
						if req.Header.Get("Authorization") != "Bearer test-token" {
							t.Fatal("missing authenticated retry")
						}
						status = http.StatusFound
						headers.Set("Location", "https://storage.example.test/archive.zip?signed=opaque")
						body = ""
					}
				} else if req.URL.Host == "storage.example.test" {
					for _, h := range []string{"Authorization", "Cookie", "Referer", "Accept", "X-GitHub-Api-Version"} {
						if req.Header.Get(h) != "" {
							t.Fatalf("redirect carried %s", h)
						}
					}
				} else {
					t.Fatal("unexpected host")
				}
				return &http.Response{StatusCode: status, Header: headers, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
			})
			g := &ciGitHub{http: client, allowAuth: true, loadToken: func(context.Context) (string, error) { tokens++; return "test-token", nil }}
			got, err := g.get(context.Background(), "/actions/artifacts/123/zip", 100, true)
			if err != nil || string(got) != "zip" || calls != 3 || tokens != 1 {
				t.Fatalf("download failed: %q %v calls=%d tokens=%d", got, err, calls, tokens)
			}
		})
	}
}

// Main-push-only CI smoke test: verify the actual authenticated API download
// of the freshly uploaded artifact. Ordinary test runs never use network or
// credentials, and the smoke test verifies bytes without installing anything.
func TestLiveCIArtifactDownload(t *testing.T) {
	rawID := os.Getenv("PASEO_CI_SMOKE_ARTIFACT_ID")
	if rawID == "" {
		if os.Getenv("PASEO_CI_SMOKE_SHA") != "" {
			t.Fatal("missing artifact upload output")
		}
		t.Skip("live artifact smoke test is only enabled on the fork's main CI push")
	}
	if os.Getenv("GITHUB_ACTIONS") != "true" || os.Getenv("GITHUB_REPOSITORY") != repoSlug || os.Getenv("GITHUB_EVENT_NAME") != "push" || os.Getenv("GITHUB_REF") != "refs/heads/main" {
		t.Fatal("live artifact smoke test must run on the fork's main push")
	}
	id, err := strconv.ParseInt(rawID, 10, 64)
	sha := os.Getenv("PASEO_CI_SMOKE_SHA")
	digest := strings.TrimPrefix(os.Getenv("PASEO_CI_SMOKE_ARTIFACT_DIGEST"), "sha256:")
	decoded, digestErr := hex.DecodeString(digest)
	if err != nil || id <= 0 || !fullSHA.MatchString(sha) || sha != os.Getenv("GITHUB_SHA") || digestErr != nil || len(decoded) != sha256.Size {
		t.Fatal("invalid trusted CI upload outputs")
	}
	token := strings.TrimSpace(os.Getenv("GH_TOKEN"))
	if token == "" {
		t.Fatal("missing read-only CI token")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	g := newCIGitHub(true)
	// Exercise authenticated REST negotiation even if anonymous access
	// becomes available in the future.
	g.token, g.triedToken = token, true
	c := &ciCandidate{Run: ciRun{HeadSHA: sha}, Artifact: ciArtifact{ID: id, Digest: "sha256:" + strings.ToLower(digest), Expires: time.Now().Add(10 * time.Minute)}}
	// Download once through the same production path, then validate the
	// exact selected archives for Linux and both supported Darwin targets.
	data, err := downloadCIArtifactBytes(ctx, g, c)
	if err != nil {
		t.Fatalf("live artifact download failed: %v", err)
	}
	for _, platform := range [][2]string{{"linux", "amd64"}, {"darwin", "amd64"}, {"darwin", "arm64"}} {
		bin, err := extractCIArtifact(data, c, platform[0], platform[1])
		if err != nil || len(bin) == 0 {
			t.Fatalf("live artifact verification failed for %s/%s: %v", platform[0], platform[1], err)
		}
		t.Logf("Verified exact %s/%s CI executable (%d bytes)", platform[0], platform[1], len(bin))
	}
}

func TestArtifactMissingAuthMessage(t *testing.T) {
	g := &ciGitHub{allowAuth: true, loadToken: func(context.Context) (string, error) { return "", errors.New("gh auth login required") }, http: &http.Client{Transport: updaterTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 403, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
	})}}
	if _, err := g.get(context.Background(), "/actions/artifacts/123/zip", 100, true); err == nil || !strings.Contains(err.Error(), "gh auth login") {
		t.Fatal("missing token unclear")
	}
}

// Run the user-facing update --check path against an exact main build fixture,
// with no network, credentials, or installation side effects.
func TestRunUpdateCheckCLI(t *testing.T) {
	r := fixtureRun(2, shaB)
	routes := routesFor([]ciRun{r}, shaB)
	addRunRoutes(routes, r, fixtureJobs(r), []ciArtifact{fixtureArtifact(r)})
	routes["/commits/"+shaA[:12]] = map[string]any{"sha": shaA}
	routes["/compare/"+shaA+"..."+shaB+"?per_page=1"] = map[string]any{"status": "ahead"}
	g := apiFixture(t, routes)
	oldTransport, oldVersion := http.DefaultTransport, version
	http.DefaultTransport = g.http.Transport
	version = ciVersionPrefix + shaA[:12]
	defer func() { http.DefaultTransport = oldTransport; version = oldVersion }()
	if err := runUpdate([]string{"--check"}); err != nil {
		t.Fatal(err)
	}
	if err := runUpdate([]string{"--check", "unexpected"}); err == nil {
		t.Fatal("unexpected arguments accepted")
	}
}

func TestUpdateRunningHelper(t *testing.T) {
	if os.Getenv("PASEO_TEST_RUNNING_UPDATE") != "yes" {
		return
	}
	fmt.Println("helper ready")
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
}

func TestReplaceRunningExecutable(t *testing.T) {
	// Copy the current test image, start it, replace the path while it remains
	// running, and prove the old process exits without a torn binary.
	source, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "running-test")
	if runtime.GOOS == "windows" {
		dest += ".exe"
	}
	if err := os.WriteFile(dest, data, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, dest, "-test.run=^TestUpdateRunningHelper$")
	cmd.Env = append(os.Environ(), "PASEO_TEST_RUNNING_UPDATE=yes")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || !strings.Contains(line, "helper ready") {
		t.Fatalf("running fixture did not start: %q %v", line, err)
	}
	bin := []byte("a complete replacement")
	err = replaceExecutable(dest, bin)
	got, readErr := os.ReadFile(dest)
	if runtime.GOOS == "windows" && err != nil {
		if readErr != nil || !bytes.Equal(got, data) {
			t.Fatal("Windows failure did not preserve old executable")
		}
		t.Logf("Windows refused renaming a running image; updater safely retained it: %v", err)
	} else if err != nil || readErr != nil || !bytes.Equal(got, bin) {
		t.Fatalf("atomic running replacement failed: %v %v", err, readErr)
	}
	_, _ = io.WriteString(in, "\n")
	_ = in.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}

func TestPrivilegeBoundaryDoesNotInheritCredentials(t *testing.T) {
	t.Setenv("GH_TOKEN", "sentinel-gh-token")
	t.Setenv("GITHUB_TOKEN", "sentinel-github-token")
	t.Setenv("PASEO_PASSWORD", "sentinel-paseo")
	t.Setenv("SSH_AUTH_SOCK", "sentinel-ssh")
	for _, entry := range privilegedInstallEnv() {
		if strings.Contains(entry, "sentinel-") {
			t.Fatal("privileged install subprocess inherited a secret")
		}
	}
}
