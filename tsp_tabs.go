package main

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/stencil-hq/tern/sdk/go/tern"
)

// Native drafts live only in this process and belong to a conversation.
// Never present a sibling's text/images in the currently selected composer.
type tspDraft struct {
	text   string
	cursor int
	images []string
}

func (m Model) tspHasDrafts() bool {
	return m.input.Value() != "" || len(m.attachments) > 0 || len(m.tspDrafts) > 0
}

func (m *Model) tspSwitchDraft(next string) {
	if !m.tspNative || next == m.currentKey() {
		return
	}
	if cur := m.currentKey(); cur != "" && m.selSub == nil {
		if m.input.Value() != "" || len(m.attachments) > 0 {
			if m.tspDrafts == nil {
				m.tspDrafts = map[string]tspDraft{}
			}
			m.tspDrafts[cur] = tspDraft{m.input.Value(), tspComposerCursor(*m), append([]string(nil), m.attachments...)}
		} else {
			delete(m.tspDrafts, cur)
		}
	}
	m.input.Reset()
	m.attachments, m.tspAttachmentBlobs = nil, nil
	m.slash = nil
	m.hist.reset()
	if d, ok := m.tspDrafts[next]; ok {
		delete(m.tspDrafts, next)
		if !tspSetDraft(m, d.text, d.cursor) {
			// Retain text even if an old cursor cannot be represented.
			m.input.SetValue(d.text)
		}
		m.attachments = append([]string(nil), d.images...)
	}
	m.fitInput()
}

// Accept only agents that actually belong to the selected workspace, not
// similarly-named workspaces or a child running in a different workspace.
func (m Model) tspAgentHere(id string) bool {
	v := m.wsViews[m.selWS]
	if v == nil || id == "" {
		return false
	}
	if hasAgent(v, id) {
		return true
	}
	a := m.agentByID(id)
	if a == nil || a.Snap.ArchivedAt != nil {
		return false
	}
	if a.WorkspaceID != nil {
		return *a.WorkspaceID == m.selWS
	}
	return "cwd:"+a.Cwd == m.selWS
}

func (m Model) tspTabHere(t tabItem) bool {
	if t.sub != nil {
		return m.tspAgentHere(t.sub.ParentID) &&
			(m.subs[t.sub.ParentID][t.sub.SubID] != nil || (m.selSub != nil && *m.selSub == *t.sub))
	}
	return m.tspAgentHere(t.agentID)
}

func (m Model) tspTabs() []tabItem {
	var out []tabItem
	seen := map[string]bool{}
	for _, t := range m.tabs() {
		if !seen[t.key()] && m.tspTabHere(t) {
			out = append(out, t)
			seen[t.key()] = true
		}
	}
	return out
}

func (m Model) tspSubentries() []subagentEntry {
	if !m.tspAgentHere(m.selectedID) {
		return nil
	}
	var out []subagentEntry
	for _, e := range m.subagentsOf(m.selectedID) {
		if m.tspTabHere(e.tab()) {
			out = append(out, e)
		}
	}
	return out
}

func (m Model) tspOpenedSub() bool {
	for _, t := range m.subTabs[m.selWS] {
		if t.key() == m.currentKey() {
			return true
		}
	}
	return false
}

func tspScopedTabID(m Model, t tabItem) string {
	return tspID(fmt.Sprintf("%d:%s:%s", m.watchGen, m.selWS, t.key()))
}

func tspTabLabel(m Model, t tabItem) (string, bucket) {
	label := t.key()
	var b bucket
	if t.sub != nil {
		label = t.sub.SubID
		if s := m.subs[t.sub.ParentID][t.sub.SubID]; s != nil {
			b = s.bucket()
			if len(s.ID) <= 24 && !strings.ContainsAny(s.ID, " -") {
				label = s.ID
			} else if title := deref(s.Title); title != "" {
				label = title
			} else {
				label = s.label()
			}
		}
		label = "↳ " + label
	} else if a := m.agentByID(t.agentID); a != nil {
		label, b = agentLabel(*a), agentBucket(a.Snap)
		if childOf(*a) != "" {
			label = "↳ " + label
		}
	}
	return strings.Join(strings.Fields(tspClean(label, 1024)), " "), b
}

func tspBucketTone(b bucket) string {
	switch b {
	case bRunning:
		return "accent"
	case bNeedsInput:
		return "warning"
	case bFailed:
		return "error"
	case bAttention:
		return "success"
	default:
		return "muted"
	}
}

// Tern 1.0.7 scrolls selection changes but may not scroll the current
// tab into view after a pane resize. Bound the rendered tab window around
// the active conversation instead of letting a narrow split clip it. The
// overflow picker contains every tab in this workspace.
func tspVisibleTabs(m Model, tabs []tabItem, subentries int) ([]tabItem, int) {
	if len(tabs) <= 1 {
		return tabs, 0
	}
	px := min(736, max(160, m.width*8-24))
	if subentries > 0 {
		px -= 128
		if m.width >= 90 {
			px -= 48
		}
		if m.width < 46 {
			px += 90
		}
	}
	if m.tspOpenedSub() {
		px -= 32
	}
	px -= 10
	cost := func(t tabItem) int {
		label, _ := tspTabLabel(m, t)
		n := len([]rune(truncate(label, 28)))
		if _, ok := m.tspDrafts[t.key()]; ok {
			n += 8
		}
		return 25 + n*7
	}
	total, active := 0, 0
	for i, t := range tabs {
		total += cost(t)
		if t.key() == m.currentKey() {
			active = i
		}
	}
	if total <= px {
		return tabs, 0
	}
	// Reserve the separate overflow button, then expand from the active tab.
	px -= 62
	left, right, used := active, active+1, cost(tabs[active])
	for {
		if right < len(tabs) && used+cost(tabs[right]) <= px {
			used += cost(tabs[right])
			right++
			continue
		}
		if left > 0 && used+cost(tabs[left-1]) <= px {
			left--
			used += cost(tabs[left])
			continue
		}
		break
	}
	return tabs[left:right], len(tabs) - (right - left)
}

// One calm native tab rail, anchored to the existing dock above the
// composer. Native horizontal overflow keeps the selected tab visible.
func tspTabRail(m Model, c tern.Caps) tern.Element {
	tabs, subentries := m.tspTabs(), m.tspSubentries()
	if len(tabs) <= 1 && len(subentries) == 0 && m.selSub == nil {
		return nil
	}
	children := []tern.Element{}
	visible, hidden := tspVisibleTabs(m, tabs, len(subentries))
	active := ""
	items := []map[string]any{}
	for _, t := range visible {
		id := tspScopedTabID(m, t)
		label, b := tspTabLabel(m, t)
		maxLabel := 28
		if m.width < 60 && len(visible) == 1 {
			maxLabel = 14
		}
		name := truncate(label, maxLabel)
		if _, ok := m.tspDrafts[t.key()]; ok {
			name += " · draft"
		}
		if t.key() == m.currentKey() {
			active = id
		}
		dot := "• "
		if b == bRunning || b == bNeedsInput || b == bFailed {
			dot = "● "
		}
		items = append(items, map[string]any{
			"id": id, "label": []map[string]any{
				{"t": dot, "s": tspBucketTone(b)}, {"t": name},
			},
		})
		if !c.HasKind("tabs") {
			children = append(children, tspChip(c, "tab-"+id, name, "message", label, "paseo-scoped-tab="+id, "", t.key() == m.currentKey()))
		}
	}
	if c.HasKind("tabs") && len(items) > 0 {
		children = append(children, tspNode("tabs", "tabs", map[string]any{"items": items, "active": active, "variant": "segmented", "grow": 1, "role": "paseo.tabs", "title": "Workspace conversations · Tab / Shift+Tab"}))
	}
	if hidden > 0 {
		children = append(children, tspChip(c, "more", fmt.Sprintf("+%d", hidden), "chevron-down", fmt.Sprintf("Show all %d workspace tabs", len(tabs)), "paseo-more-tabs="+tspID(tspChatToken(m)), "", false))
	}
	if len(subentries) > 0 {
		n := len(subentries)
		running := 0
		for _, e := range subentries {
			if e.bucket() == bRunning {
				running++
			}
		}
		label := fmt.Sprintf("%d subagent%s", n, map[bool]string{true: "", false: "s"}[n == 1])
		if running > 0 && m.width >= 90 {
			label = fmt.Sprintf("%d active · %d subagent%s", running, n, map[bool]string{true: "", false: "s"}[n == 1])
		}
		if m.width < 46 {
			label = fmt.Sprint(n)
		}
		children = append(children, tspChip(c, "subagents", label, "users", fmt.Sprintf("Open %d subagents (%d active) · u", n, running), "paseo-subagents="+tspID(tspChatToken(m)), "", false))
	}
	if m.tspOpenedSub() {
		children = append(children, tspChip(c, "close", "", "x", "Return to parent chat · close subagent tab (Ctrl+W)", "paseo-close-sub="+tspID(tspChatToken(m)), "", false))
	}
	return tspNode("row", "chat-tabs", map[string]any{"role": "paseo.tab-rail", "chatPart": "hud", "align": "center", "gap": "xs"}, children...)
}

type tspSubPicker struct {
	workspace, parent string
	generation        uint64
	allTabs           bool
	input             textinput.Model
	selected          string // stable scoped id, not row index
}

func (m Model) tspSubPickerLive() bool {
	p := m.tspSubPicker
	return m.overlay == ovNativeSubs && p != nil && p.workspace == m.selWS &&
		p.parent == m.selectedID && p.generation == m.watchGen
}

func (m Model) tspSubPickerRows() []subagentEntry {
	if !m.tspSubPickerLive() {
		return nil
	}
	q := strings.TrimSpace(strings.ToLower(m.tspSubPicker.input.Value()))
	out := []subagentEntry{}
	entries := m.tspSubentries()
	if m.tspSubPicker.allTabs {
		entries = nil
		for _, t := range m.tspTabs() {
			if t.sub != nil {
				s := m.subs[t.sub.ParentID][t.sub.SubID]
				if s == nil {
					s = &ProviderSub{ID: t.sub.SubID, ParentAgentID: t.sub.ParentID}
				}
				entries = append(entries, subagentEntry{sub: s})
			} else if a := m.agentByID(t.agentID); a != nil {
				entries = append(entries, subagentEntry{agent: a})
			}
		}
	}
	for _, e := range entries {
		if q == "" || strings.Contains(strings.ToLower(e.label()), q) {
			out = append(out, e)
		}
	}
	return out
}

func (m *Model) openNativeSubagents() {
	if !m.tspAgentHere(m.selectedID) {
		return
	}
	in := textinput.New()
	in.CharLimit = 256
	m.tspSubPicker = &tspSubPicker{workspace: m.selWS, parent: m.selectedID, generation: m.watchGen, input: in}
	m.overlay = ovNativeSubs
	m.focus = focusList
	m.input.Blur()
	m.tspSubPicker.input.Focus()
}

func (m *Model) openNativeTabPicker() {
	m.openNativeSubagents()
	if m.tspSubPicker != nil && m.tspSubPickerLive() {
		m.tspSubPicker.allTabs = true
		for _, t := range m.tspTabs() {
			if t.key() == m.currentKey() {
				m.tspSubPicker.selected = tspScopedTabID(*m, t)
				break
			}
		}
	}
}

func (m Model) tspSubPickSelected(rows []subagentEntry) int {
	if len(rows) == 0 {
		return -1
	}
	for i, e := range rows {
		if tspScopedTabID(m, e.tab()) == m.tspSubPicker.selected {
			return i
		}
	}
	return 0
}

func (m *Model) tspSubPickerKey(k tea.KeyMsg) tea.Cmd {
	if !m.tspSubPickerLive() || k.String() == "esc" {
		m.overlay, m.tspSubPicker = ovNone, nil
		return nil
	}
	rows := m.tspSubPickerRows()
	i := m.tspSubPickSelected(rows)
	switch k.String() {
	case "enter":
		if i < 0 {
			return nil
		}
		t := rows[i].tab()
		allTabs := m.tspSubPicker.allTabs
		m.overlay, m.tspSubPicker = ovNone, nil
		if m.tspTabHere(t) {
			if allTabs {
				return m.selectItem(t)
			}
			return m.openSubTab(t)
		}
	case "up", "shift+tab", "ctrl+p":
		if i >= 0 {
			m.tspSubPicker.selected = tspScopedTabID(*m, rows[(i+len(rows)-1)%len(rows)].tab())
		}
	case "down", "tab", "ctrl+n":
		if i >= 0 {
			m.tspSubPicker.selected = tspScopedTabID(*m, rows[(i+1)%len(rows)].tab())
		}
	default:
		var cmd tea.Cmd
		m.tspSubPicker.input, cmd = m.tspSubPicker.input.Update(k)
		m.tspSubPicker.selected = ""
		return cmd
	}
	return nil
}

func tspSubagentsPicker(m Model) tern.Element {
	rows := m.tspSubPickerRows()
	items := []map[string]any{}
	current := []string{}
	selected := ""
	if m.tspSubPickerLive() {
		sel := m.tspSubPickSelected(rows)
		for i, e := range rows {
			t := e.tab()
			id := tspScopedTabID(m, t)
			label := e.label()
			if e.depth > 0 {
				label = "↳ " + label
			}
			detail, icon := "Separate Paseo chat", "message"
			if m.tspSubPicker.allTabs {
				detail = "Workspace conversation"
			}
			if e.sub != nil {
				detail, icon = "Provider subagent · read-only transcript", "users"
			}
			items = append(items, map[string]any{"id": id, "label": tspClean(label, 512), "detail": detail, "icon": icon, "dot": tspBucketTone(e.bucket())})
			if (!m.tspSubPicker.allTabs && m.hasTab(t.key())) || (m.tspSubPicker.allTabs && t.key() == m.currentKey()) {
				current = append(current, id)
			}
			if i == sel {
				selected = id
			}
		}
	}
	query, cursor := "", 0
	if m.tspSubPickerLive() {
		query = m.tspSubPicker.input.Value()
		cursor = tspUTF16Len(string([]rune(query)[:min(m.tspSubPicker.input.Position(), len([]rune(query)))]))
	}
	title, icon, noun, placeholder := "Subagents", "users", "subagents", "Find a subagent…"
	if m.tspSubPickerLive() && m.tspSubPicker.allTabs {
		title, icon, noun, placeholder = "Workspace tabs", "message", "chats", "Find a workspace chat…"
	}
	return tspNode("picker", "subagents", map[string]any{
		"title": title, "icon": icon, "size": "md", "noun": noun, "layout": "rows", "preview": "none",
		"query": query, "cursor": cursor, "placeholder": placeholder, "items": items, "current": current, "selected": selected,
		"actions": []map[string]any{{"id": "paseo-subs-close", "label": "Close", "keys": []string{"esc"}}, {"id": "paseo-subs-open", "label": "Open tab", "keys": []string{"enter"}, "primary": true}},
	})
}

func tspTabEvent(m Model, ev tern.Event) (Model, tea.Cmd, bool) {
	pick := ""
	switch e := ev.(type) {
	case *tern.Select:
		if e.ID == "dock.chat-tabs.tabs" {
			pick = e.Item
		}
	case *tern.Action:
		if e.Act == "paseo-scoped-tab" && strings.HasPrefix(e.ID, "dock.chat-tabs.") {
			pick, _ = e.Value.(string)
		}
	}
	if pick != "" {
		if m.overlay == ovNone {
			for _, t := range m.tspTabs() {
				if pick == tspScopedTabID(m, t) {
					cmd := m.selectItem(t)
					return m, cmd, true
				}
			}
		}
		return m, nil, true
	}
	if !m.tspSubPickerLive() {
		return m, nil, false
	}
	item := ""
	activate := false
	switch e := ev.(type) {
	case *tern.Select:
		if e.ID != "layer.subagents" {
			return m, nil, false
		}
		item = e.Item
	case *tern.Activate:
		if e.ID != "layer.subagents" {
			return m, nil, false
		}
		item, activate = e.Item, true
	case *tern.Action:
		if e.ID != "layer.subagents" {
			return m, nil, false
		}
		switch e.Act {
		case "paseo-subs-close", "close":
			cmd := m.tspSubPickerKey(tea.KeyMsg{Type: tea.KeyEsc})
			return m, cmd, true
		case "paseo-subs-open":
			cmd := m.tspSubPickerKey(tea.KeyMsg{Type: tea.KeyEnter})
			return m, cmd, true
		default:
			return m, nil, true
		}
	default:
		return m, nil, false
	}
	for _, e := range m.tspSubPickerRows() {
		if item == tspScopedTabID(m, e.tab()) {
			m.tspSubPicker.selected = item
			if activate {
				cmd := m.tspSubPickerKey(tea.KeyMsg{Type: tea.KeyEnter})
				return m, cmd, true
			}
			break
		}
	}
	return m, nil, true
}
