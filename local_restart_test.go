package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func restartFixture(t *testing.T) (string, *installedBinary) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dummy-paseo-tui")
	if err := os.WriteFile(path, []byte("fixture candidate"), 0755); err != nil {
		t.Fatal(err)
	}
	hash, info, err := binaryFingerprint(path)
	if err != nil {
		t.Fatal(err)
	}
	return path, &installedBinary{digest: hash, label: "dev-d4em0n-123456789abc", info: info}
}

func TestLocalRestartDefersDraftAndPendingSend(t *testing.T) {
	m := historyTestModel(t)
	path, c := restartFixture(t)
	m.binaryWatcher = &binaryWatcher{path: path}
	m.input.SetValue("unsent draft")
	m.attachments = []string{"fixture.png"}
	m.handleLocalBinary(c)
	if m.overlay != ovNone || m.input.Value() != "unsent draft" || !strings.Contains(m.localRestartNotice(), "draft") {
		t.Fatal("local update interrupted a draft")
	}
	m.input.Reset()
	m.attachments = nil
	tracked := m.beginRestartOperation()
	m.handleLocalBinary(c)
	if m.overlay != ovNone || !strings.Contains(m.localRestartNotice(), "request") {
		t.Fatal("local update interrupted an outstanding send")
	}
	m.endRestartOperation(tracked)
	m.handleLocalBinary(c)
	if m.overlay != ovLocalRestart {
		t.Fatal("safe pane did not display restart popup")
	}
	// Enter does not consent; an explicit y is required in case an input
	// event was already queued before the popup appeared.
	next, cmd := m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(Model)
	if cmd != nil || m.restartRequest != nil || m.overlay != ovLocalRestart {
		t.Fatal("Enter unexpectedly restarted the app")
	}
	next, cmd = m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	m = next.(Model)
	if cmd != nil || m.overlay != ovNone || m.dismissedRestart != c.digest {
		t.Fatal("declining did not dismiss the candidate")
	}
	m.handleLocalBinary(c)
	if m.overlay != ovNone {
		t.Fatal("same declined replacement prompted again")
	}
	fresh := *c
	fresh.digest += "-new"
	m.handleLocalBinary(&fresh)
	if m.overlay != ovLocalRestart {
		t.Fatal("a different replacement did not prompt")
	}
}

func TestLocalRestartConsentAndRevalidation(t *testing.T) {
	m := historyTestModel(t)
	path, c := restartFixture(t)
	m.binaryWatcher = &binaryWatcher{path: path}
	m.selWS = "workspace-a"
	m.selectedID = "agent-a"
	m.selSub = &subRef{ParentID: "agent-a", SubID: "sub-a"}
	m.handleLocalBinary(c)
	next, cmd := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	m = next.(Model)
	if cmd == nil || m.restartRequest == nil {
		t.Fatal("consent did not request a graceful quit")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatal("restart did not begin with terminal teardown")
	}
	resume := m.restartRequest.resume
	if resume.Workspace != "workspace-a" || resume.Agent != "agent-a" || resume.Subagent != "sub-a" {
		t.Fatalf("resume selection lost: %+v", resume)
	}
	m.restartRequest = nil
	// Replacement changed since the prompt: do not restart a different file.
	if err := os.WriteFile(path, []byte("another binary"), 0755); err != nil {
		t.Fatal(err)
	}
	m.handleLocalBinary(c)
	next, cmd = m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	if cmd != nil || next.(Model).restartRequest != nil {
		t.Fatal("accepted an unapproved replacement")
	}
}

func TestRestartOperationTracksActualSendAndMutation(t *testing.T) {
	m := historyTestModel(t)
	m.selectedID = "test-agent"
	cmd := m.sendMessage("test-agent", "unsent", nil, false)
	if m.restartGate.pending != 1 {
		t.Fatal("send not marked pending")
	}
	next, _ := m.Update(cmd())
	m = next.(Model)
	if m.restartGate.pending != 0 || m.input.Value() != "unsent" {
		t.Fatal("send receipt did not unblock and restore its definite refusal")
	}
	cmd = m.call("Archived", "archive", map[string]any{"agentId": "test-agent"})
	if m.restartGate.pending != 1 {
		t.Fatal("mutation not marked pending")
	}
	next, _ = m.Update(cmd())
	if next.(Model).restartGate.pending != 0 {
		t.Fatal("mutation receipt did not clear gate")
	}
}

func TestMarkerMustMatchInstalledBytes(t *testing.T) {
	path, c := restartFixture(t)
	marker := installedUpdateMarker{Version: "dev-d4em0n-123456789abc", SHA256: c.digest, InstalledAt: time.Now().Format(time.RFC3339Nano)}
	b, _ := json.Marshal(marker)
	if err := os.WriteFile(path+".paseo-update.json", b, 0600); err != nil {
		t.Fatal(err)
	}
	if replacementMarker(path, c.digest) != marker.Version {
		t.Fatal("valid marker not recognized")
	}
	if replacementMarker(path, strings.Repeat("0", 64)) != "" {
		t.Fatal("stale marker trusted")
	}
	if err := os.WriteFile(path, []byte("a script is not a Paseo executable"), 0755); err != nil {
		t.Fatal(err)
	}
	w := &binaryWatcher{path: path, runningHash: c.digest, lastInfo: c.info}
	if w.inspect() != nil {
		t.Fatal("non-Paseo replacement offered")
	}
	h := sha256.Sum256([]byte("fixture candidate"))
	w.runningHash = hex.EncodeToString(h[:])
	if err := os.WriteFile(path, []byte("fixture candidate"), 0755); err != nil {
		t.Fatal(err)
	}
	w.lastInfo = nil
	if w.inspect() != nil {
		t.Fatal("unchanged bytes offered")
	}
}

func TestResumeEnvironmentIsOneShot(t *testing.T) {
	resume := resumeSelection{Workspace: "w", Agent: "a", Subagent: "s"}
	t.Setenv(resumeSelectionEnv, "old value")
	env := resumeEnvironment(resume)
	found := 0
	for _, value := range env {
		if strings.HasPrefix(value, resumeSelectionEnv+"=") {
			found++
			t.Setenv(resumeSelectionEnv, strings.TrimPrefix(value, resumeSelectionEnv+"="))
		}
	}
	if found != 1 {
		t.Fatal("duplicate restart environment")
	}
	got := readResumeSelection()
	if got == nil || *got != resume || os.Getenv(resumeSelectionEnv) != "" || readResumeSelection() != nil {
		t.Fatal("resume environment not consumed")
	}
}

func TestPostponedUpdateCanBeReopenedFromShortcutAndPalette(t *testing.T) {
	m := historyTestModel(t)
	path, c := restartFixture(t)
	m.binaryWatcher = &binaryWatcher{path: path}
	m.handleLocalBinary(c)
	m.postponeLocalRestart()
	m.handleLocalBinary(c)
	if m.overlay != ovNone || !strings.Contains(m.localRestartNotice(), "R restart") {
		t.Fatal("decline hid the discoverable manual restart or prompted again")
	}
	p := NewPalette(&m)
	found := false
	for _, a := range p.actions {
		if a.key == "R" && a.title == "Restart to update" {
			found = true
		}
	}
	if !found {
		t.Fatal("command center did not expose installed restart")
	}
	m.input.SetValue("draft")
	next, _ := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'R'}})
	m = next.(Model)
	if m.overlay != ovNone || !strings.Contains(m.status, "finish your draft") || m.input.Value() != "draft" {
		t.Fatal("manual restart bypassed draft gate")
	}
	m.input.Reset()
	next, _ = m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'R'}})
	m = next.(Model)
	if m.overlay != ovLocalRestart {
		t.Fatal("manual R did not reopen dismissed restart")
	}
	m.postponeLocalRestart()
	m.localCandidate = nil
	for _, a := range NewPalette(&m).actions {
		if a.key == "R" {
			t.Fatal("restart shown without installed update")
		}
	}
}
