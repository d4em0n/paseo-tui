package main

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stencil-hq/tern/sdk/go/tern"
)

// Native picker uses the same ranked rows and command handler as ANSI
// Palette. The item identity incorporates the actual workspace/agent or
// command rather than the displayed row index, which can change on search.
func tspPaletteRow(r paletteRow) (label, detail, id string) {
	switch {
	case r.action != nil:
		return r.action.title, r.action.hint, "action-" + tspID(r.action.key)
	case r.ws != nil:
		if r.agent != nil {
			return r.agent.title, r.ws.title + " · " + r.ws.sub, "agent-" + tspID(r.ws.wsID+":"+r.agent.id)
		}
		return r.ws.title, r.ws.sub, "workspace-" + tspID(r.ws.wsID)
	}
	return r.header, "", ""
}

func tspPalettePicker(m Model) tern.Element {
	p := m.palette
	items := []map[string]any{}
	order := []any{}
	current := []string{}
	selected := ""
	for i, r := range p.rows {
		label, detail, id := tspPaletteRow(r)
		if id == "" {
			if label != "" {
				order = append(order, map[string]any{"group": fmt.Sprintf("group-%d", i), "label": tspClean(label, 256)})
			}
			continue
		}
		icon := "folder"
		if r.action != nil {
			icon = "slash"
		} else if r.agent != nil {
			icon = "message"
		}
		item := map[string]any{"id": id, "label": tspClean(label, 512), "detail": tspClean(detail, 512), "icon": icon}
		if r.ws != nil {
			if v := m.wsViews[r.ws.wsID]; v != nil {
				switch v.bucket {
				case bRunning:
					item["dot"] = "accent"
				case bNeedsInput:
					item["dot"] = "warning"
				case bFailed:
					item["dot"] = "error"
				}
			}
			if r.ws.cur && (r.agent == nil || r.agent.id == m.selectedID) {
				current = append(current, id)
			}
		}
		items = append(items, item)
		order = append(order, id)
		if i == p.sel {
			selected = id
		}
	}
	query := p.input.Value()
	title, placeholder := "Command palette", "Find workspaces, chats, or commands…"
	if p.nativeChats {
		title, placeholder = "Switch chat", "Search projects and conversations…"
	}
	return tspNode("picker", "palette", map[string]any{"size": "md", "title": title, "icon": "folder-open", "query": query, "cursor": tspUTF16Len(query), "placeholder": placeholder, "noun": "chats", "layout": "rows", "preview": "none", "items": items, "order": order, "selected": selected, "current": current, "actions": []map[string]any{{"id": "paseo-picker-close", "label": "Close", "keys": []string{"esc"}}, {"id": "paseo-picker-open", "label": "Open", "keys": []string{"enter"}, "primary": true}}})
}

func tspPickerEvent(m Model, ev tern.Event) (Model, tea.Cmd, bool) {
	if m.overlay != ovPalette || m.palette == nil {
		return m, nil, false
	}
	item := ""
	activate := false
	switch e := ev.(type) {
	case *tern.Select:
		if e.ID != "layer.palette" {
			return m, nil, false
		}
		item = e.Item
	case *tern.Activate:
		if e.ID != "layer.palette" {
			return m, nil, false
		}
		item = e.Item
		activate = true
	case *tern.Action:
		if e.ID != "layer.palette" {
			return m, nil, false
		}
		switch e.Act {
		case "paseo-picker-close", "close":
			n, c := tspKey(m, tea.KeyMsg{Type: tea.KeyEsc})
			return n, c, true
		case "paseo-picker-open":
			n, c := tspKey(m, tea.KeyMsg{Type: tea.KeyEnter})
			return n, c, true
		default:
			return m, nil, true
		}
	default:
		return m, nil, false
	}
	for i, r := range m.palette.rows {
		_, _, id := tspPaletteRow(r)
		if id != "" && id == item {
			m.palette.sel = i
			if activate {
				n, c := tspKey(m, tea.KeyMsg{Type: tea.KeyEnter})
				return n, c, true
			}
			return m, nil, true
		}
	}
	return m, nil, true
}

// A native floating read-only details panel using only the daemon's
// existing last usage report, not invented cache rates / time series.
func tspContextOverlay(m Model, c tern.Caps) tern.Element {
	a := m.current()
	kids := []tern.Element{}
	if a == nil {
		kids = append(kids, tspText("empty", "No chat selected."))
	} else {
		kids = append(kids, tspRoleText("model", a.Provider, "paseo.context-caption", "muted"))
		if u := a.Snap.LastUsage; u != nil {
			tiles := []map[string]any{{"label": "Input", "value": humanTokens(u.InputTokens)}, {"label": "Cached input", "value": humanTokens(u.CachedInputTokens), "tone": "success"}, {"label": "Output", "value": humanTokens(u.OutputTokens)}}
			if c.HasKind("stats") {
				kids = append(kids, tspNode("stats", "tokens", map[string]any{"items": tiles}))
			} else {
				kids = append(kids, tspText("tokens", fmt.Sprintf("Input %s · Cached %s · Output %s", humanTokens(u.InputTokens), humanTokens(u.CachedInputTokens), humanTokens(u.OutputTokens))))
			}
			if u.ContextWindowMaxTokens > 0 {
				level := min(1, max(0, float64(u.ContextWindowUsed)/float64(u.ContextWindowMaxTokens)))
				label := fmt.Sprintf("%d%%", int(level*100))
				if c.HasKind("meter") {
					kids = append(kids, tspNode("row", "context", map[string]any{"align": "center", "gap": "md"}, tspNode("meter", "ring", map[string]any{"style": "ring", "size": "lg", "value": level, "tone": "success", "label": label}), tspNode("col", "usage", map[string]any{"gap": "xs"}, tspText("title", "Context window"), tspRoleText("detail", fmt.Sprintf("%s of %s tokens", humanTokens(u.ContextWindowUsed), humanTokens(u.ContextWindowMaxTokens)), "paseo.context-caption", "muted"))))
				} else {
					kids = append(kids, tspText("context", "Context window: "+label))
				}
			}
			if u.TotalCostUsd > 0 {
				kids = append(kids, tspRoleText("cost", fmt.Sprintf("Reported cost  $%.2f", u.TotalCostUsd), "paseo.context-caption", "muted"))
			}
			kids = append(kids, tspRoleText("source", "Last usage report from Paseo", "paseo.context-caption", "muted"))
		} else {
			kids = append(kids, tspText("empty", "No token usage reported for this chat yet."))
		}
		if v := m.wsViews[m.selWS]; v != nil {
			kids = append(kids, tspRoleText("workspace", strings.TrimSpace(v.ws.DisplayName()+" · "+v.ws.ProjectName()), "paseo.context-caption", "muted"))
		}
	}
	if c.HasKind("overlay") {
		n := tspNode("overlay", "context", map[string]any{"modal": true, "size": "md", "head": "Context & usage", "icon": "gauge"}, tspNode("col", "card", map[string]any{"role": "paseo.context-card", "gap": "md"}, kids...)).Node()
		n.Slots = map[string]tern.Element{"end": tspChip(c, "close", "", "x", "Close context (Esc)", "paseo-modal=esc", "", false)}
		return n
	}
	kids = append(kids, tspChip(c, "close", "Close", "x", "Close context (Esc)", "paseo-modal=esc", "", false))
	return tspCol("context", kids...)
}

// The model/effort chip opens the existing Settings model through native
// picker rows. No new permissions, provider behavior or API operations.
func tspSettingsPicker(m Model) tern.Element {
	st := m.settings
	a := m.agentByID(st.agentID)
	if a == nil {
		return tspText("empty", "Agent is no longer available")
	}
	row := func(id, label, detail, icon string) map[string]any {
		return map[string]any{"id": id, "label": tspClean(label, 512), "detail": tspClean(detail, 512), "icon": icon}
	}
	var items []map[string]any
	current, selected := "", ""
	key, title := "settings", "Agent settings"
	if st.picking {
		key, title = "models", "Choose model"
		for i, idx := range st.matches {
			md := st.models[idx]
			id := "model-" + tspID(md.ID)
			items = append(items, row(id, orDefault(md.Label, md.ID), md.ID, "brain"))
			if currentModel(a) == md.ID {
				current = id
			}
			if i == st.sel {
				selected = id
			}
		}
	} else {
		label := currentModel(a)
		if md := st.modelByID(label); md != nil {
			label = orDefault(md.Label, label)
		}
		items = append(items, row("0", "Model", orDefault(label, "Default"), "brain"))
		thinking := orDefault(deref(a.Snap.ThinkingOptionID), orDefault(a.Thinking, "Auto"))
		items = append(items, row("1", "Reasoning effort", thinking, "brain"))
		mode := deref(a.Snap.CurrentModeID)
		for _, v := range a.Snap.AvailableModes {
			if v.ID == mode {
				mode = orDefault(v.Label, mode)
				break
			}
		}
		items = append(items, row("2", "Mode", orDefault(mode, "Default"), "shield"))
		for i, f := range m.toggles(a) {
			items = append(items, row(fmt.Sprint(i+setFeatures), f.Label, map[bool]string{true: "On", false: "Off"}[f.on()], "check"))
		}
		selected = fmt.Sprint(st.row)
	}
	props := map[string]any{"size": "md", "title": title, "subtitle": tspClean(st.agentName, 256), "icon": "brain", "layout": "rows", "preview": "none", "items": items, "selected": selected, "actions": []map[string]any{{"id": "paseo-settings-close", "label": "Close", "keys": []string{"esc"}}, {"id": "paseo-settings-open", "label": "Select", "keys": []string{"enter"}, "primary": true}}}
	if st.picking {
		props["query"] = st.filter.Value()
		props["cursor"] = tspUTF16Len(st.filter.Value())
		props["current"] = []string{current}
		props["placeholder"] = "Search models…"
	}
	return tspNode("picker", key, props)
}

func tspSettingsPickerEvent(m Model, ev tern.Event) (Model, tea.Cmd, bool) {
	if m.overlay != ovSettings || m.settings == nil {
		return m, nil, false
	}
	st := m.settings
	want := "layer.settings"
	if st.picking {
		want = "layer.models"
	}
	item := ""
	activate := false
	switch e := ev.(type) {
	case *tern.Select:
		if e.ID != want {
			return m, nil, false
		}
		item = e.Item
	case *tern.Activate:
		if e.ID != want {
			return m, nil, false
		}
		item = e.Item
		activate = true
	case *tern.Action:
		if e.ID != want {
			return m, nil, false
		}
		switch e.Act {
		case "paseo-settings-close", "close":
			n, c := tspKey(m, tea.KeyMsg{Type: tea.KeyEsc})
			return n, c, true
		case "paseo-settings-open":
			n, c := tspKey(m, tea.KeyMsg{Type: tea.KeyEnter})
			return n, c, true
		default:
			return m, nil, true
		}
	default:
		return m, nil, false
	}
	a := m.agentByID(st.agentID)
	if a == nil {
		return m, nil, true
	}
	if st.picking {
		for i, idx := range st.matches {
			if item == "model-"+tspID(st.models[idx].ID) {
				st.sel = i
				if activate {
					n, c := tspKey(m, tea.KeyMsg{Type: tea.KeyEnter})
					return n, c, true
				}
				break
			}
		}
	} else {
		for i := 0; i < setFeatures+len(m.toggles(a)); i++ {
			if item == fmt.Sprint(i) {
				st.row = i
				if activate {
					n, c := tspKey(m, tea.KeyMsg{Type: tea.KeyEnter})
					return n, c, true
				}
				break
			}
		}
	}
	return m, nil, true
}

// The folder chip and b offer a genuine conversation navigator rather
// than the all-actions palette. Current workspace agents are included,
// while Ctrl+P still opens the complete original command center.
func (m Model) openNativeSwitch() (tea.Model, tea.Cmd) {
	n, cmd := m.openPalette()
	next := n.(Model)
	next.palette.nativeChats = true
	next.palette.filter()
	return next, cmd
}

func (p *Palette) filterNativeChats() {
	q := strings.ToLower(strings.TrimSpace(p.input.Value()))
	p.rows = p.rows[:0]
	// Keep stable workspace/agent ordering; prefer current workspace on
	// the initial unfiltered view, then recent workspaces. Search looks
	// across the entire catalog rather than just the recent subset.
	for _, current := range []bool{true, false} {
		for i := range p.ws {
			w := &p.ws[i]
			if w.cur != current {
				continue
			}
			var rows []paletteRow
			_, wsMatch := fuzzyScore(q, w.hay)
			if q == "" {
				wsMatch = true
			}
			// Search for exact agent labels or workspace/project matches.
			for j := range w.agents {
				a := &w.agents[j]
				_, am := fuzzyScore(q, strings.ToLower(a.title))
				if q == "" || wsMatch || am {
					rows = append(rows, paletteRow{ws: w, agent: a})
				}
			}
			if len(w.agents) == 0 && wsMatch {
				rows = append(rows, paletteRow{ws: w})
			}
			if len(rows) > 0 {
				header := w.title
				if w.cur {
					header = "Current workspace · " + header
				}
				p.rows = append(p.rows, paletteRow{header: header})
				p.rows = append(p.rows, rows...)
			}
		}
	}
	p.sel = 0
	if !p.selectable(0) {
		p.move(1)
	}
}
