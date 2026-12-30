package main

import (
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

const localUpdateInterval = 2 * time.Second
const maxRestartBinary = 128 << 20
const resumeSelectionEnv = "PASEO_TUI_RESTART_SELECTION"

type installedUpdateMarker struct {
	Version     string `json:"version"`
	SHA256      string `json:"sha256"`
	InstalledAt string `json:"installedAt"`
}

type installedBinary struct {
	digest, label string
	info          os.FileInfo
}

// Only the local installed pathname is watched. No network polling, and no
// attempt to run an unapproved replacement just to discover its version.
type binaryWatcher struct {
	mu              sync.Mutex
	path            string
	runningHash     string
	runningRevision string
	runningTime     time.Time
	lastInfo        os.FileInfo
	candidate       *installedBinary
}

func binaryBuildIdentity(bi *debug.BuildInfo) (revision string, when time.Time, ok bool) {
	if bi == nil || (bi.Path != "github.com/emielvangoor/paseo-tui" && bi.Main.Path != "github.com/emielvangoor/paseo-tui") {
		return "", time.Time{}, false
	}
	for _, setting := range bi.Settings {
		switch setting.Key {
		case "vcs.revision":
			revision = setting.Value
		case "vcs.time":
			when, _ = time.Parse(time.RFC3339, setting.Value)
		case "GOOS":
			if setting.Value != runtime.GOOS {
				return "", time.Time{}, false
			}
		case "GOARCH":
			if setting.Value != runtime.GOARCH {
				return "", time.Time{}, false
			}
		}
	}
	return revision, when, true
}

func sameBinaryStamp(a, b os.FileInfo) bool {
	return a != nil && b != nil && os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime()) && a.Mode() == b.Mode()
}

func binaryFingerprint(path string) (string, os.FileInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > maxRestartBinary {
		return "", nil, fmt.Errorf("invalid replacement executable")
	}
	if runtime.GOOS != "windows" && st.Mode().Perm()&0111 == 0 {
		return "", nil, fmt.Errorf("replacement is not executable")
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, maxRestartBinary+1))
	if err != nil || n != st.Size() {
		return "", nil, fmt.Errorf("replacement changed while reading")
	}
	current, err := os.Stat(path)
	if err != nil || !sameBinaryStamp(st, current) {
		return "", nil, fmt.Errorf("replacement changed while reading")
	}
	return hex.EncodeToString(h.Sum(nil)), st, nil
}

func newBinaryWatcher() *binaryWatcher {
	exe, err := os.Executable()
	if err != nil {
		return nil
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	abs, err := filepath.Abs(exe)
	if err != nil {
		return nil
	}
	w := &binaryWatcher{path: abs}
	if bi, ok := debug.ReadBuildInfo(); ok {
		w.runningRevision, w.runningTime, _ = binaryBuildIdentity(bi)
	}
	// Linux can fingerprint the executable actually running, even when the
	// installed path was replaced immediately after process start.
	runningPath := abs
	if runtime.GOOS == "linux" {
		runningPath = "/proc/self/exe"
	}
	hash, runningInfo, err := binaryFingerprint(runningPath)
	if err != nil && runningPath != abs {
		hash, runningInfo, err = binaryFingerprint(abs)
	}
	if err != nil {
		return nil
	}
	w.runningHash = hash
	w.lastInfo = runningInfo
	return w
}

// A marker is useful for a precise version label, but never trusted unless
// it describes the bytes currently installed. A manual, atomic replacement
// works too by reading the replacement's Go build metadata.
func replacementMarker(path, digest string) string {
	f, err := os.Open(path + ".paseo-update.json")
	if err != nil {
		return ""
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > 4096 {
		return ""
	}
	var marker installedUpdateMarker
	data, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil || len(data) > 4096 || json.Unmarshal(data, &marker) != nil || !strings.EqualFold(marker.SHA256, digest) {
		return ""
	}
	v := strings.TrimSpace(marker.Version)
	if v == "" || len(v) > 80 || titleSafe(v, 80) != v || strings.ContainsAny(v, "\t\r\n ") {
		return ""
	}
	return v
}

func (w *binaryWatcher) inspect() *installedBinary {
	w.mu.Lock()
	defer w.mu.Unlock()
	st, err := os.Stat(w.path)
	if err != nil {
		w.lastInfo, w.candidate = nil, nil
		return nil
	}
	if sameBinaryStamp(st, w.lastInfo) {
		return w.candidate
	}
	w.lastInfo, w.candidate = st, nil
	hash, info, err := binaryFingerprint(w.path)
	if err != nil || hash == w.runningHash {
		return nil
	}
	bi, err := buildinfo.ReadFile(w.path)
	if err != nil {
		return nil
	}
	revision, when, ok := binaryBuildIdentity(bi)
	if !ok {
		return nil
	}
	// Do not offer an older source commit or the same known build. The
	// updater marker may identify a version-changing build from the same
	// source, so accept that only if its verified digest matches.
	label := replacementMarker(w.path, hash)
	if label == version || (label == "" && !when.IsZero() && !w.runningTime.IsZero() && when.Before(w.runningTime)) ||
		(label == "" && revision != "" && revision == w.runningRevision) {
		return nil
	}
	if label == "" {
		if revision != "" {
			label = "build " + titleSafe(revision, 12)
		} else {
			label = "new installed build"
		}
	}
	// The replacement could have changed while reading build metadata.
	current, err := os.Stat(w.path)
	if err != nil || !sameBinaryStamp(info, current) {
		w.lastInfo = nil
		return nil
	}
	w.candidate = &installedBinary{digest: hash, label: label, info: info}
	return w.candidate
}

type localBinaryMsg struct{ candidate *installedBinary }

func localBinaryTick(w *binaryWatcher) tea.Cmd {
	if w == nil {
		return nil
	}
	return tea.Tick(localUpdateInterval, func(time.Time) tea.Msg {
		return localBinaryMsg{candidate: w.inspect()}
	})
}

func replacementStillInstalled(path string, candidate *installedBinary) bool {
	if candidate == nil {
		return false
	}
	digest, info, err := binaryFingerprint(path)
	return err == nil && digest == candidate.digest && sameBinaryStamp(info, candidate.info)
}

// A restart resumes only this pane's selection; never overwrite the shared
// config with another pane's selected agent and never serialize a draft or
// authentication token. The one-shot environment entry is consumed at launch.
type resumeSelection struct {
	Workspace string `json:"workspace"`
	Agent     string `json:"agent"`
	Subagent  string `json:"subagent,omitempty"`
}

func readResumeSelection() *resumeSelection {
	text := os.Getenv(resumeSelectionEnv)
	_ = os.Unsetenv(resumeSelectionEnv)
	if len(text) == 0 || len(text) > 4096 {
		return nil
	}
	var resume resumeSelection
	if json.Unmarshal([]byte(text), &resume) != nil || (resume.Workspace == "" && resume.Agent == "") {
		return nil
	}
	return &resume
}

func resumeEnvironment(resume resumeSelection) []string {
	env := os.Environ()
	prefix := resumeSelectionEnv + "="
	out := make([]string, 0, len(env)+1)
	for _, v := range env {
		if !strings.HasPrefix(v, prefix) {
			out = append(out, v)
		}
	}
	if b, err := json.Marshal(resume); err == nil {
		out = append(out, prefix+string(b))
	}
	return out
}

type restartRequest struct {
	candidate *installedBinary
	resume    resumeSelection
}

type restartGate struct{ pending int }

func (m *Model) beginRestartOperation() bool {
	if m.restartGate == nil {
		return false
	}
	m.restartGate.pending++
	return true
}

func (m *Model) endRestartOperation(tracked bool) {
	if tracked && m.restartGate != nil && m.restartGate.pending > 0 {
		m.restartGate.pending--
	}
}

func (m *Model) restartBlocker() string {
	if m.tspNative && len(m.tspDrafts) != 0 {
		return "finish drafts in your other chats first"
	}
	if m.input.Value() != "" || len(m.attachments) != 0 {
		return "finish your draft first"
	}
	if m.restartGate != nil && m.restartGate.pending != 0 {
		return "waiting for your request"
	}
	if len(m.runningPanes()) != 0 {
		return "close the TUI's editor/file panes first"
	}
	for _, plan := range m.askPlans {
		if plan != nil && !plan.finished {
			return "finish the pending question first"
		}
	}
	if m.resumeSelection != nil {
		return "reopening your workspace"
	}
	return ""
}

func (m *Model) handleLocalBinary(candidate *installedBinary) {
	m.localCandidate = candidate
	if candidate == nil {
		if m.overlay == ovLocalRestart {
			m.overlay = ovNone
		}
		return
	}
	if m.overlay == ovLocalRestart {
		return
	}
	if candidate.digest != m.dismissedRestart && m.overlay == ovNone && m.restartBlocker() == "" {
		m.overlay = ovLocalRestart
	}
}

func (m Model) localRestartNotice() string {
	if m.localCandidate == nil {
		return ""
	}
	if reason := m.restartBlocker(); reason != "" {
		return " Restart available · " + reason
	}
	if m.focus == focusInput {
		return " Update installed · Esc, then R restart"
	}
	return " Update installed · R restart"
}

// Opening the prompt by hand is always possible after declining it. Do not
// clear the dismissal, because only a new binary should prompt automatically.
func (m *Model) openLocalRestart() {
	if m.binaryWatcher == nil || !replacementStillInstalled(m.binaryWatcher.path, m.localCandidate) {
		m.setStatus("No installed update waiting for restart", false)
		return
	}
	if blocker := m.restartBlocker(); blocker != "" {
		m.setStatus("Restart deferred: "+blocker, false)
		return
	}
	m.overlay = ovLocalRestart
}

func (m Model) localRestartView() string {
	label := "a new build"
	if m.localCandidate != nil {
		label = m.localCandidate.label
	}
	txt := sBold.Render("Paseo TUI update installed") + "\n\n" +
		"Restart this pane to use " + label + ".\n\n" +
		"Your workspace and chat will reopen. Other panes and agents keep running.\n\n" +
		sAccent.Render("y restart") + sMuted.Render(" · n / Esc later")
	box := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(cAccent).Padding(1, 3).
		Width(max(20, min(64, m.width-12))).Render(txt)
	return box
}

func (m *Model) postponeLocalRestart() {
	if m.localCandidate != nil {
		m.dismissedRestart = m.localCandidate.digest
	}
	m.overlay = ovNone
	m.setStatus("Restart postponed; R restarts when ready", false)
}

func (m *Model) requestLocalRestart() tea.Cmd {
	if blocker := m.restartBlocker(); blocker != "" {
		m.overlay = ovNone
		m.setStatus("Restart deferred: "+blocker, false)
		return nil
	}
	if m.binaryWatcher == nil || !replacementStillInstalled(m.binaryWatcher.path, m.localCandidate) {
		m.overlay = ovNone
		m.setStatus("Installed build changed; checking again", false)
		return nil
	}
	resume := resumeSelection{Workspace: m.selWS, Agent: m.selectedID}
	if m.selSub != nil {
		resume.Subagent = m.selSub.SubID
	}
	m.restartRequest = &restartRequest{candidate: m.localCandidate, resume: resume}
	m.overlay = ovNone
	// No active embedded editor or in-flight mutation is allowed here.
	// Main waits for this pane's bridge to close after terminal teardown.
	return tea.Quit
}

func (m *Model) restoreAfterRestart() tea.Cmd {
	resume := m.resumeSelection
	if resume == nil || !m.loaded {
		return nil
	}
	if resume.Agent != "" {
		if v := m.wsOfAgent(resume.Agent); v != nil {
			m.resumeSelection = nil
			m.revealWorkspace(v)
			if resume.Subagent != "" {
				m.selWS = v.ws.ID
				return m.openSubTab(tabItem{sub: &subRef{ParentID: resume.Agent, SubID: resume.Subagent}})
			}
			return m.selectWorkspace(v.ws.ID, resume.Agent)
		}
	}
	if resume.Workspace != "" && m.wsKnown {
		if v := m.wsViews[resume.Workspace]; v != nil {
			m.resumeSelection = nil
			m.revealWorkspace(v)
			return m.selectWorkspace(v.ws.ID, "")
		}
	}
	if m.wsKnown {
		m.resumeSelection = nil
		m.setStatus("Previous workspace is unavailable", false)
	}
	return nil
}

func closeBridgeForRestart(br *Bridge) {
	if br == nil {
		return
	}
	br.Close()
	timeout := time.NewTimer(3 * time.Second)
	defer timeout.Stop()
	for {
		select {
		case _, ok := <-br.Events:
			if !ok {
				return
			}
		case <-timeout.C:
			return
		}
	}
}
