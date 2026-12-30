package main

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stencil-hq/tern/sdk/go/tern"
)

func tspTabTestModel(t *testing.T) Model {
	m := historyTestModel(t)
	m.tspNative = true
	w1, w2 := "workspace-1", "workspace-2"
	parent := "agent-a"
	m.agents = []Agent{
		{ID: parent, Name: "Architecture", WorkspaceID: &w1, Status: "idle"},
		{ID: "agent-b", Name: "Review tests", WorkspaceID: &w1, Status: "idle"},
		{ID: "agent-c", Name: "Other workspace", WorkspaceID: &w2, Status: "idle"},
		{ID: "child", Name: "Local child", WorkspaceID: &w1, Snap: Snapshot{ParentAgentID: &parent}},
		{ID: "away-child", Name: "Remote child", WorkspaceID: &w2, Snap: Snapshot{ParentAgentID: &parent}},
	}
	m.wsViews[w1] = &wsView{ws: &Workspace{ID: w1, Name: "Workspace one"}, agents: m.agents[:2]}
	m.wsViews[w2] = &wsView{ws: &Workspace{ID: w2, Name: "Workspace two"}, agents: m.agents[2:3]}
	m.selWS, m.selectedID = w1, parent
	m.watchGen = 1
	m.streamID = parent
	m.connected = true
	m.historyReady = true
	m.focus = focusInput
	m.input.Focus()
	title := "Inspect architecture"
	m.subs[parent] = map[string]*ProviderSub{
		"research": {ID: "research", ParentAgentID: parent, Status: "completed", Title: &title},
		"review":   {ID: "review", ParentAgentID: parent, Status: "running"},
	}
	return m
}

func TestTSPWorkspaceTabsAreScopedAndDraftsNeverCrossChats(t *testing.T) {
	m := tspTabTestModel(t)
	c := tspTestCaps()
	c.Kinds = append(c.Kinds, "tabs", "picker")
	rail := tspTabRail(m, c)
	if rail == nil {
		t.Fatal("missing tab rail")
	}
	nodes := tspFind(rail, "tabs")
	if len(nodes) != 1 {
		t.Fatalf("tabs nodes %v", nodes)
	}
	items := nodes[0].Props["items"].([]map[string]any)
	if len(items) != 2 {
		t.Fatalf("expected two siblings only: %#v", items)
	}
	if nodes[0].Props["active"] != tspScopedTabID(m, tabItem{agentID: "agent-a"}) {
		t.Fatal("wrong active conversation")
	}
	oldA := tspScopedTabID(m, tabItem{agentID: "agent-a"})
	oldB := tspScopedTabID(m, tabItem{agentID: "agent-b"})
	m.input.SetValue("A only 😀")
	m.attachments = []string{"/tmp/a.png"}
	n, _, ok := tspViewEvent(m, &tern.Select{ID: "dock.chat-tabs.tabs", Item: oldB})
	if !ok || n.currentKey() != "agent-b" || n.input.Value() != "" || len(n.attachments) != 0 {
		t.Fatalf("cross-chat draft: %q %q %#v", n.currentKey(), n.input.Value(), n.attachments)
	}
	m = n
	if m.tspDrafts["agent-a"].text != "A only 😀" || m.restartBlocker() == "" || tspProgramState(m) != "working" {
		t.Fatal("inactive draft unprotected")
	}
	m.input.SetValue("B only")
	n, _, _ = tspViewEvent(m, &tern.Select{ID: "dock.chat-tabs.tabs", Item: oldA})
	if n.currentKey() != "agent-b" || n.input.Value() != "B only" {
		t.Fatal("stale tab event switched")
	}
	currentA := tspScopedTabID(m, tabItem{agentID: "agent-a"})
	n, _, _ = tspViewEvent(m, &tern.Select{ID: "dock.chat-tabs.tabs", Item: currentA})
	if n.currentKey() != "agent-a" || n.input.Value() != "A only 😀" || len(n.attachments) != 1 || n.attachments[0] != "/tmp/a.png" {
		t.Fatal("A draft not restored")
	}
	if n.tspDrafts["agent-b"].text != "B only" {
		t.Fatal("B draft lost")
	}
	m = n
	m.selectWorkspace("workspace-2", "agent-c")
	if m.currentKey() != "agent-c" || m.input.Value() != "" || len(m.attachments) != 0 || len(m.tspTabs()) != 1 {
		t.Fatal("workspace isolation failed")
	}
	m.selectWorkspace("workspace-1", "agent-a")
	if m.input.Value() != "A only 😀" || len(m.tspTabs()) != 2 {
		t.Fatal("workspace roundtrip lost draft")
	}
}

func TestTSPSubagentPickerReadOnlyScopeAndParentReturn(t *testing.T) {
	m := tspTabTestModel(t)
	c := tspTestCaps()
	c.Kinds = append(c.Kinds, "tabs", "picker")
	m.input.SetValue("parent draft")
	m.openNativeSubagents()
	rows := m.tspSubPickerRows()
	if len(rows) != 3 {
		t.Fatalf("same workspace local child + 2 provider children expected, got %v", rows)
	}
	for _, e := range rows {
		if e.agent != nil && e.agent.ID == "away-child" {
			t.Fatal("cross-workspace child leaked")
		}
	}
	// Filter and actual native select events, not a direct backend call.
	n, _ := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("research")})
	m = n.(Model)
	rows = m.tspSubPickerRows()
	if len(rows) != 1 || rows[0].sub == nil || rows[0].sub.ID != "research" {
		t.Fatal("filter failed")
	}
	item := tspScopedTabID(m, rows[0].tab())
	m, _, _ = tspViewEvent(m, &tern.Select{ID: "layer.subagents", Item: item})
	m, _, _ = tspViewEvent(m, &tern.Action{ID: "layer.subagents", Act: "paseo-subs-open"})
	if m.selSub == nil || m.selSub.SubID != "research" || m.currentKey() == "agent-a" || m.overlay != ovNone || tspCanEdit(m) || m.input.Value() != "" || len(m.tspTabs()) != 3 {
		t.Fatalf("subagent did not open read-only: %+v", m.selSub)
	}
	if !strings.Contains(m.restartBlocker(), "draft") {
		t.Fatal("hidden parent draft not guarded")
	}
	m, _, _ = tspViewEvent(m, &tern.Action{ID: "dock.chat-tabs.close", Act: "paseo-close-sub", Value: tspID(tspChatToken(m))})
	if m.selSub != nil || m.currentKey() != "agent-a" || m.input.Value() != "parent draft" || len(m.tspTabs()) != 2 {
		t.Fatal("parent return/draft failed")
	}
}

func TestTSPNarrowRailKeepsActiveTabAndShowsScopedOverflow(t *testing.T) {
	m := tspTabTestModel(t)
	m.width = 41
	m.openSubTab(tabItem{sub: &subRef{"agent-a", "research"}})
	tabs := m.tspTabs()
	visible, hidden := tspVisibleTabs(m, tabs, len(m.tspSubentries()))
	found := false
	for _, x := range visible {
		if x.key() == m.currentKey() {
			found = true
		}
	}
	if !found || hidden < 1 || len(visible)+hidden != len(tabs) {
		t.Fatal("narrow rail clipped active tab")
	}
	m.openNativeTabPicker()
	if rows := m.tspSubPickerRows(); len(rows) != len(tabs) {
		t.Fatalf("overflow should list every workspace tab: got %d", len(rows))
	}
	n, _ := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("review tests")})
	m = n.(Model)
	if rows := m.tspSubPickerRows(); len(rows) != 1 || rows[0].agent.ID != "agent-b" {
		t.Fatal("overflow search not scoped")
	}
	m, _, _ = tspViewEvent(m, &tern.Action{ID: "layer.subagents", Act: "paseo-subs-open"})
	if m.currentKey() != "agent-b" || m.selSub != nil || len(m.tspTabs()) != len(tabs) {
		t.Fatal("overflow opened wrong tab or mutated catalog")
	}
}
