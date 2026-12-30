package main

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/stencil-hq/tern/sdk/go/tern"
)

func tspNode(kind, key string, p map[string]any, kids ...tern.Element) tern.Element {
	if p == nil {
		p = map[string]any{}
	}
	p["key"] = key
	return tern.Node{Kind: kind, Props: p, Children: kids}
}
func tspText(key, s string) tern.Element {
	return tspNode("text", key, map[string]any{"text": tspClean(s, 65536)})
}
func tspClean(s string, limit int) string {
	if len(s) > limit {
		s = s[:limit]
		s = strings.ToValidUTF8(s, "�")
		s += "\n… output truncated"
	}
	s = ansi.Strip(strings.ToValidUTF8(s, "�"))
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
}
func tspID(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
func tspDecode(s any) string {
	v, ok := s.(string)
	if !ok {
		return ""
	}
	b, e := base64.RawURLEncoding.DecodeString(v)
	if e != nil {
		return ""
	}
	return string(b)
}
func tspButton(c tern.Caps, key, label, action string, disabled bool) tern.Element {
	if !c.HasKind("button") {
		return tspText(key, label)
	}
	variant := "quiet"
	if key == "send" {
		variant = "primary"
	}
	if key == "stop" {
		variant = "danger"
	}
	return tspNode("button", key, map[string]any{"text": tspClean(label, 1024), "actions": map[string]any{"click": action}, "disabled": disabled, "variant": variant})
}

// Native icon/chip controls delegate all mutations to the existing Model.
func tspChip(c tern.Caps, key, label, icon, title, action, part string, disabled bool) tern.Element {
	if !c.HasKind("button") {
		return tspText(key, label)
	}
	props := map[string]any{"text": tspClean(label, 256), "icon": icon, "title": title, "aria": title, "actions": map[string]any{"click": action}, "disabled": disabled, "variant": "quiet", "size": "sm", "role": "paseo.chip"}
	if part != "" {
		props["composerPart"] = part
	}
	if key == "model" {
		props["role"] = "paseo.model"
	}
	if key == "send" {
		props["role"] = "paseo.send"
		props["size"] = "md"
	}
	return tspNode("button", key, props)
}

func tspRoleText(key, text, role, tone string) tern.Element {
	return tspNode("text", key, map[string]any{"text": tspClean(text, 4096), "role": role, "tone": tone})
}
func tspLabel(key, s string) tern.Element {
	return tspNode("text", key, map[string]any{"text": tspClean(s, 1024), "tone": "accent"})
}
func tspCol(key string, kids ...tern.Element) tern.Element {
	return tspNode("col", key, map[string]any{"gap": "sm"}, kids...)
}
func tspScroll(c tern.Caps, key string, kids ...tern.Element) tern.Element {
	if !c.HasKind("scroll") {
		return tspCol(key, kids...)
	}
	return tspNode("scroll", key, map[string]any{"grow": 1, "shrink": 1, "min": map[string]any{"h": 0}, "max": map[string]any{"h": 1}, "gap": "sm", "stick": "end", "noun": []string{"message", "messages"}}, kids...)
}

// Native Markdown accepts image destinations as loadable resources. Untrusted
// transcript images are not authorized reads or network fetches; keep their
// source visible, while retaining fenced Mermaid/code blocks as native Markdown.
var tspMDRef = regexp.MustCompile(`^\s*\[[^]]+\]:`)
var tspMDLink = regexp.MustCompile(`\[([^]\n]+)\]\(([^)\n]+)\)`)

func tspMarkdown(s string, ctx linkContext) string {
	s = tspClean(s, 65536)
	// Disable inline HTML and all image constructs. Preserve fenced code.
	var out strings.Builder
	fence := ""
	for i, line := range strings.Split(s, "\n") {
		if i > 0 {
			out.WriteByte('\n')
		}
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "```") || strings.HasPrefix(trim, "~~~") {
			if fence == "" {
				fence = trim[:3]
			} else if strings.HasPrefix(trim, fence) {
				fence = ""
			}
			out.WriteString(line)
			continue
		}
		if fence != "" {
			out.WriteString(line)
			continue
		}
		// Reference-style destinations and raw HTML must not enable active content.
		line = strings.ReplaceAll(line, "![", "Image: [")
		line = strings.ReplaceAll(line, "<", "&lt;")
		if tspMDRef.MatchString(line) {
			line = strings.ReplaceAll(line, "[", "\\[")
		}
		// Explicit Markdown destinations are limited to safe HTTP(S) or validated
		// same-host file targets. Unknown schemes remain inert text.
		line = tspMDLink.ReplaceAllStringFunc(line, func(s string) string {
			a := tspMDLink.FindStringSubmatch(s)
			href := ctx.href(strings.TrimSpace(a[2]), true)
			if href == "" {
				return a[1] + " (" + a[2] + ")"
			}
			return "[" + a[1] + "](" + href + ")"
		})
		out.WriteString(line)
	}
	return out.String()
}

type tspMemoKey struct {
	entry                                                       *Entry
	rev                                                         int
	cwd                                                         string
	files, stream, md, tool, diff, code, message, section, card bool
	key                                                         string
}
type tspMemoVal struct {
	node  tern.Element
	bytes int
}

var tspMemos = struct {
	sync.Mutex
	items map[tspMemoKey]tspMemoVal
	order []tspMemoKey
	bytes int
}{items: map[tspMemoKey]tspMemoVal{}}

func tspEntry(c tern.Caps, e *Entry, key string, ctx linkContext, stream bool) tern.Element {
	k := tspMemoKey{e, e.rev, ctx.cwd, ctx.files, stream, c.HasKind("md"), c.HasKind("tool"), c.HasKind("diff"), c.HasKind("code"), c.HasKind("message"), c.HasKind("section"), c.HasKind("card"), key}
	tspMemos.Lock()
	defer tspMemos.Unlock()
	if v, ok := tspMemos.items[k]; ok {
		return v.node
	}
	node := tern.Memo(tspEntryBuild(c, e, key, ctx, stream))
	n := entryRetainedBytes(e) + 256
	if n > 4<<20 {
		return node
	}
	for len(tspMemos.order) > 0 && (len(tspMemos.order) >= 512 || tspMemos.bytes+n > 8<<20) {
		old := tspMemos.order[0]
		tspMemos.order = tspMemos.order[1:]
		tspMemos.bytes -= tspMemos.items[old].bytes
		delete(tspMemos.items, old)
	}
	tspMemos.items[k] = tspMemoVal{node, n}
	tspMemos.order = append(tspMemos.order, k)
	tspMemos.bytes += n
	return node
}
func tspMD(c tern.Caps, key, s string, ctx linkContext, stream bool) tern.Element {
	if !c.HasKind("md") {
		return tspText(key, s)
	}
	return tspNode("md", key, map[string]any{"text": tspMarkdown(s, ctx), "stream": stream, "run": false})
}
func tspDiffCounts(s string) (plus, minus int) {
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") {
			plus++
		}
		if strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---") {
			minus++
		}
	}
	return
}
func tspEntryBuild(c tern.Caps, e *Entry, key string, ctx linkContext, stream bool) tern.Element {
	switch e.Kind {
	case "user":
		if c.HasKind("message") {
			return tspNode("message", key, map[string]any{"side": "end", "variant": "bubble", "tone": "neutral", "chatPart": "prompt", "role": "omp.user"}, tspMD(c, "body", e.Text, ctx, false))
		}
		if c.HasKind("card") {
			return tspNode("card", key, map[string]any{"tone": "neutral", "chatPart": "prompt", "role": "omp.user"}, tspMD(c, "body", e.Text, ctx, false))
		}
		return tspCol(key, tspLabel("who", "You"), tspMD(c, "body", e.Text, ctx, false))
	case "assistant":
		return tspNode("col", key, map[string]any{"chatPart": "reply", "role": "omp.assistant"}, tspMD(c, "body", e.Text, ctx, stream))
	case "reasoning":
		if c.HasKind("section") {
			return tspNode("col", key, map[string]any{"chatPart": "reply", "role": "paseo.thought"}, tspNode("section", "thought", map[string]any{"head": "Thinking", "chatPart": "thought", "collapsible": true, "collapsed": true, "live": stream}, tspMD(c, "body", e.Text, ctx, stream)))
		}
		if c.HasKind("tool") {
			return tspNode("tool", key, map[string]any{"name": "think", "title": "Thinking", "frame": "inline", "status": "done", "collapsible": true, "collapsed": true, "chatPart": "reply"}, tspMD(c, "body", e.Text, ctx, false))
		}
		return tspCol(key, tspLabel("title", "Thinking"), tspText("body", e.Text))
	case "tool":
		if e.Tool == nil {
			return tspText(key, e.Text)
		}
		t := e.Tool
		d := t.Detail
		target, kind := d.Command, "command"
		if target == "" {
			target, kind = d.FilePath, "text"
			if href := ctx.href(d.FilePath, true); href != "" {
				target, kind = d.FilePath, "path"
			}
		}
		if target == "" {
			target, kind = d.Query, "query"
		}
		if target == "" {
			target, kind = d.URL, "text"
		}
		status := "done"
		switch strings.ToLower(t.Status) {
		case "pending", "running", "in_progress", "started":
			status = "running"
		case "failed", "error", "cancelled", "canceled":
			status = "error"
		}
		if t.Error != "" {
			status = "error"
		}
		kids := []tern.Element{}
		var richTarget any = tspClean(target, 4096)
		if kind == "path" {
			if href := ctx.href(d.FilePath, true); href != "" {
				label := d.FilePath
				if filepath.IsAbs(d.FilePath) && filepath.IsAbs(ctx.cwd) {
					if rel, err := filepath.Rel(ctx.cwd, d.FilePath); err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
						label = rel
					}
				}
				richTarget = []map[string]any{{"t": tspClean(label, 4096), "s": "path", "href": href}}
			}
		}
		if d.UnifiedDiff != "" && c.HasKind("diff") {
			kids = append(kids, tspNode("diff", "diff", map[string]any{"text": tspClean(d.UnifiedDiff, 32768), "path": ""}))
		} else if d.UnifiedDiff != "" {
			kids = append(kids, tspText("diff", d.UnifiedDiff))
		}
		for _, x := range []struct{ k, v string }{{"output", d.Output}, {"content", d.Content}, {"log", d.Log}, {"text", d.Text}, {"description", d.Description}, {"error", t.Error}} {
			if x.v == "" {
				continue
			}
			if c.HasKind("code") {
				kids = append(kids, tspNode("code", x.k, map[string]any{"text": tspClean(x.v, 32768)}))
			} else {
				kids = append(kids, tspText(x.k, x.v))
			}
		}
		if c.HasKind("tool") {
			name := tspClean(t.Name, 256)
			if name == "" {
				name = "Tool"
			}
			frame := "inline"
			props := map[string]any{"name": strings.ToLower(name), "title": name, "target": richTarget, "targetKind": kind, "status": status, "frame": frame, "collapsible": len(kids) > 0, "collapsed": true, "role": "paseo.tool"}
			// Completed work stays compact. Native diff remains one click
			// away; the header gives actual additions/deletions immediately.
			if d.UnifiedDiff != "" {
				plus, minus := tspDiffCounts(d.UnifiedDiff)
				props["meta"] = []string{fmt.Sprintf("+%d −%d", plus, minus)} // native work-fold parser recognizes plain +N −N metadata
			}
			if status == "error" {
				props["frame"] = "card"
				props["preview"] = map[string]any{"lines": 3}
			}
			return tspNode("tool", key, props, kids...)
		}
		return tspCol(key, append([]tern.Element{tspLabel("title", t.Name+" "+target)}, kids...)...)
	case "todo":
		kids := []tern.Element{tspLabel("title", "Tasks")}
		for i, t := range e.Todos {
			mark := "○ "
			if t.Completed || t.Status == "completed" {
				mark = "✓ "
			}
			kids = append(kids, tspText(fmt.Sprint(i), mark+t.Text))
		}
		return tspCol(key, kids...)
	default:
		return tspText(key, e.Text)
	}
}

// Pairing URLs can contain authentication material. Display only their host.
func tspHostLabel(s string) string {
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil || u.Host == "" {
			return "configured host"
		}
		return u.Host
	}
	if strings.ContainsAny(s, "/?#@") {
		return "configured host"
	}
	return s
}

func tspChatToken(m Model) string { return fmt.Sprintf("%d:%s", m.watchGen, m.currentKey()) }

// Entries live directly in the native chat's main region; this lets Tern
// apply its Reader/Spine/Console themes, work folding and own scrollback.
func tspEntryKey(m Model, e *Entry, i int) string {
	key := fmt.Sprintf("entry-%d-%d", e.sourceStart, i)
	if e.sourceStart > 0 || e.sourceEnd > 0 {
		key = fmt.Sprintf("entry-%d", e.sourceStart)
	} else if e.Tool != nil && e.Tool.CallID != "" {
		key = "tool-" + tspID(e.Tool.CallID)
	} else if e.MessageID != "" {
		key = e.Kind + "-" + tspID(e.MessageID)
	}
	return fmt.Sprintf("g%d-%s", m.watchGen, key)
}

func tspRows(m Model, c tern.Caps) []tern.Element {
	a := m.current()
	ctx := linkContext{files: m.fileLinks, tern: true}
	if a != nil {
		ctx.cwd = a.Cwd
	}
	rows := []tern.Element{}
	if m.historyHasOlder || m.historyOlderLoading {
		rows = append(rows, tspNode("row", "older", map[string]any{"align": "center", "role": "paseo.older", "gap": "sm"}, tspChip(c, "load", "Load earlier messages", "history", "Load earlier messages", "paseo-older="+tspID(tspChatToken(m)), "", m.historyOlderLoading)))
	}
	if m.historyError != "" {
		rows = append(rows, tspRoleText("history-error", m.historyError, "paseo.notice", "error"))
	}
	if m.timeline != nil {
		for i, e := range m.timeline.Entries {
			if e == nil {
				continue
			}
			rows = append(rows, tspEntry(c, e, tspEntryKey(m, e, i), ctx, a != nil && a.Status == "running" && i == len(m.timeline.Entries)-1))
		}
	}
	if len(rows) == 0 {
		title, detail := "Paseo", "Pick a workspace or start a new chat."
		if a != nil {
			title, detail = agentLabel(*a), "Your conversation starts here."
		}
		if m.historyRefreshing {
			detail = "Loading conversation…"
		}
		rows = append(rows, tspNode("col", "welcome", map[string]any{"chatPart": "welcome", "role": "paseo.welcome", "gap": "sm"}, tspNode("text", "title", map[string]any{"text": tspClean(title, 256), "role": "paseo.welcome-title"}), tspRoleText("detail", detail, "paseo.welcome-copy", "muted"), tspChip(c, "choose", "Choose a chat", "folder", "Choose workspace or chat (b)", "paseo-switch", "", false)))
	}
	return rows
}

func tspView(m Model, c tern.Caps) tern.View {
	a := m.current()
	dock := []tern.Element{}
	identity := tspID(tspChatToken(m))
	// Status belongs outside the composer; don't repeat a successful
	// attachment as a full sentence over its visible thumbnail.
	if m.status != "" && (m.isErr || time.Since(m.statusT) < 8*time.Second) && !strings.HasPrefix(m.status, "Attached ") && m.status != "Sending…" {
		tone := "muted"
		if m.isErr {
			tone = "error"
		}
		dock = append(dock, tspRoleText("status", m.status, "paseo.status-note", tone))
	}
	if a != nil && m.selSub == nil && len(m.perms[a.ID]) > 0 {
		dock = append(dock, tspNode("row", "pending", map[string]any{"role": "paseo.pending", "align": "center", "gap": "sm"}, tspRoleText("note", "Your agent needs permission", "paseo.meta", "warning"), tspNode("col", "fill", map[string]any{"grow": 1}), tspButton(c, "review", "Review request", "paseo-review="+identity, false)))
	}
	rail := tspTabRail(m, c)
	if rail != nil {
		dock = append(dock, rail)
	}
	children := []tern.Element{}
	var attachments []tern.Element
	for i, f := range m.attachments {
		// Separate chat generation in the id; stale remove clicks cannot
		// dismiss an attachment in a newly selected conversation.
		k := fmt.Sprintf("att-%d-%s", i, tspID(tspChatToken(m)+":"+f))
		if c.HasKind("attachment") {
			props := map[string]any{"name": tspClean(filepath.Base(f), 1024), "path": f, "variant": "pill", "removable": true, "role": "paseo.attachment"}
			if blob := m.tspAttachmentBlobs[f]; blob != "" {
				props["blob"] = blob
				props["variant"] = "chip"
			}
			attachments = append(attachments, tspNode("attachment", k, props))
		} else {
			attachments = append(attachments, tspChip(c, k, filepath.Base(f), "x", "Remove attachment", "paseo-remove="+tspID(f), "", false))
		}
	}
	if len(attachments) > 0 {
		children = append(children, tspNode("row", "attachments", map[string]any{"composerPart": "attachments", "gap": "sm", "wrap": true, "align": "start"}, attachments...))
	}
	sendable := a != nil && m.selSub == nil && m.connected && m.br != nil && m.overlay == ovNone
	prompt := "Choose a chat to begin…"
	if m.selSub != nil {
		prompt = "Read-only subagent transcript · return to parent to send"
	} else if a != nil {
		prompt = "Ask anything, or steer your agent…"
	}
	if c.HasKind("editor") {
		children = append(children, tspNode("row", "line", map[string]any{"role": "omp.composer.line", "align": "start"}, tspNode("editor", tspComposerKey(m), map[string]any{"text": m.input.Value(), "cursor": tspComposerCursor(m), "grow": 1, "placeholder": prompt, "readonly": a == nil || m.selSub != nil || m.overlay != ovNone, "sendable": sendable, "maxLines": 8, "role": "paseo.editor"})))
	} else {
		children = append(children, tspText("composer", m.input.Value()))
	}
	// Native chat composer — the terminal supplies the elevated rounded
	// container, fold behavior, responsive model slot and theme styling.
	var bar []tern.Element
	bar = append(bar, tspChip(c, "new", "", "plus", "New chat (n)", "paseo-new", "extras", !m.connected))
	if a != nil && m.selSub == nil {
		model := a.Provider
		if parts := strings.SplitN(model, "/", 2); len(parts) == 2 {
			model = parts[1]
		}
		if model == "" {
			model = "Agent"
		}
		if a.Thinking != "" && a.Thinking != "none" && a.Thinking != "auto" {
			model += " · " + a.Thinking
		}
		bar = append(bar, tspChip(c, "model", model, "brain", "Model and effort (m)", "paseo-settings="+identity, "model", !sendable))
	}
	workspace := "Choose chat"
	if v := m.wsViews[m.selWS]; v != nil {
		workspace = v.ws.DisplayName()
	}
	if rail == nil && a != nil && a.Name != "" && a.Name != workspace {
		workspace = a.Name
	}
	bar = append(bar, tspChip(c, "workspace", workspace, "folder", "Switch workspace or chat (b)", "paseo-switch", "extras", false))
	bar = append(bar, tspNode("text", "fill", map[string]any{"text": "", "grow": 1}))
	if a != nil && m.selSub == nil && a.Snap.LastUsage != nil && a.Snap.LastUsage.ContextWindowMaxTokens > 0 {
		u := a.Snap.LastUsage
		bar = append(bar, tspChip(c, "context", fmt.Sprintf("%d%%", u.ContextWindowUsed*100/u.ContextWindowMaxTokens), "gauge", "Context and usage", "paseo-context="+identity, "usage", false))
	}
	if !m.connected {
		bar = append(bar, tspNode("text", "connection", map[string]any{"text": "Offline", "role": "paseo.meta", "tone": "warning", "title": "Disconnected from " + tspHostLabel(m.cfg.HostLabel)}))
	}
	hasDraft := strings.TrimSpace(m.input.Value()) != "" || len(m.attachments) > 0
	working := a != nil && m.selSub == nil && (a.Status == "running" || a.Status == "working")
	if working {
		bar = append(bar, tspChip(c, "stop", "", "stop", "Stop turn (s)", "paseo-stop="+identity, "extras", !sendable))
	}
	// Queue stays available by click and Ctrl+G, but does not compete
	// visually with the primary action when there's no draft.
	if hasDraft {
		bar = append(bar, tspChip(c, "queue", "", "clock", "Queue without interrupting (Ctrl+G)", "paseo-queue="+identity, "extras", !sendable))
	}
	bar = append(bar, tspChip(c, "send", "", "arrow-up", "Send or steer (Enter)", "paseo-send="+identity, "", !sendable || !hasDraft))
	children = append(children, tspNode("row", "bar", map[string]any{"role": "omp.composer.bar", "composerPart": "bar", "hostChips": []string{}, "align": "center", "gap": "xs"}, bar...))
	dock = append(dock, tspNode("col", "compose", map[string]any{"role": "omp.editor", "composerPart": "composer", "markdown": true, "foldUnfocused": false}, children...))
	view := tern.View{Main: tern.Nodes(tspRows(m, c)), Dock: tern.Nodes(dock)}
	if m.overlay != ovNone {
		view.Layer = tern.Nodes([]tern.Element{tspOverlay(m, c)})
	}
	return view
}

// A permission confirmation action is valid only for the exact dialog
// that presented it, not a later dialog selected while an event was queued.
func tspModalToken(m Model) string {
	if m.overlay == ovLocalRestart && m.localCandidate != nil {
		return m.localCandidate.digest
	}
	if m.overlay == ovConfirm && m.conf != nil {
		sum := sha256.Sum256([]byte(fmt.Sprintf("%p:%s", m.conf, m.conf.text)))
		return fmt.Sprintf("%x", sum[:12])
	}
	return fmt.Sprint(m.overlay)
}
func tspOverlay(m Model, c tern.Caps) tern.Element {
	title := "Paseo"
	kids := []tern.Element{}
	key := "modal"
	switch m.overlay {
	case ovConfirm:
		title = "Confirm"
		if m.conf != nil {
			kids = append(kids, tspText("question", m.conf.text), tspButton(c, "yes", "Confirm / allow", "paseo-modal=y:"+tspModalToken(m), false), tspButton(c, "no", "Deny / cancel", "paseo-modal=n:"+tspModalToken(m), false))
		}
	case ovPalette:
		if c.HasKind("picker") && m.palette != nil {
			return tspPalettePicker(m)
		}
		title = "Choose a chat or command"
		if p := m.palette; p != nil {
			kids = append(kids, tspText("query", "Search: "+p.input.Value()+"▏"))
			for i, r := range p.rows {
				if i > 100 {
					break
				}
				if r.header != "" {
					kids = append(kids, tspLabel(fmt.Sprint(i), r.header))
					continue
				}
				label, _, _ := tspPaletteRow(r)
				kids = append(kids, tspButton(c, fmt.Sprint(i), label, fmt.Sprintf("paseo-palette=%d", i), false))
			}
		}
	case ovNativeSubs:
		if c.HasKind("picker") {
			return tspSubagentsPicker(m)
		}
		title = "Subagents"
		for _, e := range m.tspSubPickerRows() {
			id := tspScopedTabID(m, e.tab())
			kids = append(kids, tspButton(c, "sub-"+id, e.label(), "paseo-sub-pick="+id, false))
		}
	case ovNativeContext:
		return tspContextOverlay(m, c)
	case ovLocalRestart:
		title = "Update installed"
		label := "a new build"
		if m.localCandidate != nil {
			label = m.localCandidate.label
		}
		kids = append(kids, tspText("body", "Restart this pane to use "+label+".\nYour workspace and chat will reopen. Other panes and agents keep running."), tspButton(c, "restart", "Restart", "paseo-modal=y:"+tspModalToken(m), false), tspButton(c, "later", "Later", "paseo-modal=n:"+tspModalToken(m), false))
	case ovQuestion:
		title = "Answer agent"
		kids = append(kids, tspText("body", m.questionView()))
	case ovNew:
		title = "New chat"
		if m.form != nil {
			kids = append(kids, tspText("body", m.form.View(m)))
		}
	case ovHelp:
		title = "Keyboard shortcuts"
		kids = append(kids, tspText("body", m.helpBox()))
	case ovSubs:
		title = "Subagents"
		if m.subList != nil {
			kids = append(kids, tspText("body", m.subList.View(m)))
		}
	case ovSettings:
		if c.HasKind("picker") && m.settings != nil {
			return tspSettingsPicker(m)
		}
		title = "Agent settings"
		kids = append(kids, tspText("body", m.settingsView()))
	case ovMenu:
		title = "Actions"
		kids = append(kids, tspText("body", m.menuView()))
	case ovProject:
		title = "Project"
		kids = append(kids, tspText("body", m.projectFormView()))
	case ovRename:
		title = "Rename"
		kids = append(kids, tspText("body", m.renameView()))
	case ovUsage:
		title = "Usage"
		kids = append(kids, tspText("body", m.usageView()))
	case ovHistory:
		title = "History"
		kids = append(kids, tspText("body", m.historyView()))
	case ovPrefs:
		title = "Preferences"
		kids = append(kids, tspText("body", m.prefsView()))
	case ovPane:
		title = "Terminal tools"
		kids = append(kids, tspText("body", "Use the terminal interface for this action."))
	}
	if c.HasKind("overlay") {
		n := tspNode("overlay", key, map[string]any{"modal": true, "size": "md", "head": title}, tspScroll(c, "content", kids...)).Node()
		n.Slots = map[string]tern.Element{"end": tspChip(c, "dismiss", "", "x", "Close (Esc)", "paseo-modal=esc", "", false)}
		return n
	}
	kids = append([]tern.Element{tspLabel("heading", title)}, kids...)
	kids = append(kids, tspButton(c, "dismiss", "Close · Esc", "paseo-modal=esc", false))
	return tspCol(key, kids...)
}
func tspViewEvent(m Model, ev tern.Event) (Model, tea.Cmd, bool) {
	if n, cmd, ok := tspTabEvent(m, ev); ok {
		return n, cmd, true
	}
	if n, cmd, ok := tspSettingsPickerEvent(m, ev); ok {
		return n, cmd, true
	}
	if n, cmd, ok := tspPickerEvent(m, ev); ok {
		return n, cmd, true
	}
	a, ok := ev.(*tern.Action)
	if !ok {
		return m, nil, false
	}
	if a.Act == "remove" && m.overlay == ovNone {
		for i, path := range m.attachments {
			if a.ID == fmt.Sprintf("dock.compose.attachments.att-%d-%s", i, tspID(tspChatToken(m)+":"+path)) {
				m.attachments = append(m.attachments[:i:i], m.attachments[i+1:]...)
				return m, nil, true
			}
		}
		return m, nil, true
	}
	if !strings.HasPrefix(a.Act, "paseo-") {
		return m, nil, false
	}
	key := func(k tea.KeyMsg) (Model, tea.Cmd, bool) { n, cmd := tspKey(m, k); return n, cmd, true }
	runes := func(s string) (Model, tea.Cmd, bool) { return key(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}) }
	value := tspDecode(a.Value)
	switch a.Act {
	case "paseo-modal":
		if m.overlay == ovNone {
			return m, nil, true
		}
		v, _ := a.Value.(string)
		if v != "esc" {
			choice, token, ok := strings.Cut(v, ":")
			if !ok || token != tspModalToken(m) {
				return m, nil, true
			}
			v = choice
		}
		if v == "esc" {
			return key(tea.KeyMsg{Type: tea.KeyEsc})
		}
		if (m.overlay == ovConfirm || m.overlay == ovLocalRestart) && (v == "y" || v == "n") {
			return runes(v)
		}
	case "paseo-sub-pick":
		if m.tspSubPickerLive() {
			if id, ok := a.Value.(string); ok {
				for _, e := range m.tspSubPickerRows() {
					if id == tspScopedTabID(m, e.tab()) {
						m.tspSubPicker.selected = id
						cmd := m.tspSubPickerKey(tea.KeyMsg{Type: tea.KeyEnter})
						return m, cmd, true
					}
				}
			}
		}
		return m, nil, true
	case "paseo-palette":
		if m.overlay != ovPalette || m.palette == nil {
			return m, nil, true
		}
		s, _ := a.Value.(string)
		i, e := strconv.Atoi(s)
		if e != nil || i < 0 || i >= len(m.palette.rows) {
			return m, nil, true
		}
		r := m.palette.rows[i]
		if r.ws == nil && r.action == nil {
			return m, nil, true
		}
		m.palette.sel = i
		return key(tea.KeyMsg{Type: tea.KeyEnter})
	default:
		if m.overlay != ovNone {
			return m, nil, true
		}
		switch a.Act {
		case "paseo-search":
			return key(tea.KeyMsg{Type: tea.KeyCtrlP})
		case "paseo-switch":
			n, c := m.openNativeSwitch()
			return n.(Model), c, true
		case "paseo-sidebar":
			m.focus = focusList
			m.input.Blur()
			return runes("b")
		case "paseo-settings":
			if value != tspChatToken(m) {
				return m, nil, true
			}
			m.focus = focusList
			m.input.Blur()
			return runes("m")
		case "paseo-context":
			if value != tspChatToken(m) || m.current() == nil {
				return m, nil, true
			}
			m.overlay = ovNativeContext
			return m, nil, true
		case "paseo-more-tabs":
			if a.ID == "dock.chat-tabs.more" && value == tspChatToken(m) {
				m.openNativeTabPicker()
			}
			return m, nil, true
		case "paseo-subagents":
			if a.ID == "dock.chat-tabs.subagents" && value == tspChatToken(m) {
				m.openNativeSubagents()
			}
			return m, nil, true
		case "paseo-close-sub":
			if a.ID == "dock.chat-tabs.close" && value == tspChatToken(m) {
				cmd := m.closeSubTab()
				return m, cmd, true
			}
			return m, nil, true
		case "paseo-new":
			m.focus = focusList
			m.input.Blur()
			return runes("n")
		case "paseo-project":
			for _, r := range m.rows {
				if r.kind == rowProject && r.key == value {
					m.setCollapsed(value, !m.state.Collapsed[value])
					return m, nil, true
				}
			}
		case "paseo-ws":
			if v := m.wsViews[value]; v != nil {
				m.revealWorkspace(v)
				cmd := m.selectWorkspace(value, "")
				return m, cmd, true
			}
		case "paseo-tab":
			for _, t := range m.tabs() {
				if t.key() == value {
					cmd := m.selectItem(t)
					return m, cmd, true
				}
			}
		case "paseo-older":
			if value == tspChatToken(m) {
				cmd := m.loadOlder()
				return m, cmd, true
			}
		case "paseo-review":
			if ag := m.current(); ag != nil && value == tspChatToken(m) && len(m.perms[ag.ID]) > 0 {
				model, cmd := m.openPending(ag)
				return model.(Model), cmd, true
			}
		case "paseo-remove":
			for i, path := range m.attachments {
				if path == value {
					m.attachments = append(m.attachments[:i:i], m.attachments[i+1:]...)
					return m, nil, true
				}
			}
		case "paseo-send", "paseo-queue", "paseo-stop":
			if m.currentKey() == "" || value != tspChatToken(m) || m.selSub != nil {
				return m, nil, true
			}
			if a.Act == "paseo-stop" {
				m.focus = focusList
				m.input.Blur()
				return runes("s")
			}
			if !m.connected || m.br == nil {
				return m, nil, true
			}
			m.focus = focusInput
			m.input.Focus()
			if a.Act == "paseo-queue" {
				return key(tea.KeyMsg{Type: tea.KeyCtrlG})
			}
			return key(tea.KeyMsg{Type: tea.KeyEnter})
		}
	}
	return m, nil, true
}
