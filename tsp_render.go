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
func tspRoleText(key, text, role, tone string) tern.Element {
	return tspNode("text", key, map[string]any{"text": tspClean(text, 4096), "role": role, "tone": tone})
}
func tspNavButton(c tern.Caps, key, label, action, role string, selected bool) tern.Element {
	if !c.HasKind("button") {
		return tspRoleText(key, label, role, "neutral")
	}
	return tspNode("button", key, map[string]any{"text": tspClean(label, 256), "actions": map[string]any{"click": action}, "variant": "quiet", "size": "sm", "role": role, "on": selected})
}
func tspToneForStatus(status string) string {
	switch strings.ToLower(status) {
	case "running", "working", "in_progress":
		return "accent"
	case "needs_input", "attention", "waiting":
		return "warning"
	case "failed", "error", "cancelled", "canceled":
		return "error"
	default:
		return "muted"
	}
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

func tspTranscript(m Model, c tern.Caps, kids ...tern.Element) tern.Element {
	if !c.HasKind("scroll") {
		return tspCol(tspTranscriptKey(m), kids...)
	}
	return tspNode("scroll", tspTranscriptKey(m), map[string]any{"role": "paseo.transcript", "grow": 1, "shrink": 1, "min": map[string]any{"h": 0}, "max": map[string]any{"h": 1}, "gap": "md", "stick": "end", "pinned": m.follow, "report": true, "noun": []string{"message", "messages"}}, kids...)
}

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
			return tspNode("message", key, map[string]any{"side": "end", "variant": "bubble", "tone": "neutral", "chatPart": "prompt", "role": "paseo.prompt"}, tspMD(c, "body", e.Text, ctx, false))
		}
		if c.HasKind("card") {
			return tspNode("card", key, map[string]any{"tone": "neutral", "chatPart": "prompt", "role": "paseo.prompt"}, tspMD(c, "body", e.Text, ctx, false))
		}
		return tspCol(key, tspLabel("who", "You"), tspMD(c, "body", e.Text, ctx, false))
	case "assistant":
		return tspNode("col", key, map[string]any{"chatPart": "reply", "role": "paseo.reply"}, tspMD(c, "body", e.Text, ctx, stream))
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
			props := map[string]any{"name": strings.ToLower(name), "title": name, "target": richTarget, "targetKind": kind, "status": status, "frame": frame, "collapsible": len(kids) > 0, "collapsed": true, "chatPart": "reply", "role": "paseo.tool"}
			// Completed work stays compact. Native diff remains one click
			// away; the header gives actual additions/deletions immediately.
			if d.UnifiedDiff != "" {
				plus, minus := tspDiffCounts(d.UnifiedDiff)
				props["meta"] = []any{[]map[string]any{{"t": fmt.Sprintf("+%d", plus), "s": "ins"}, {"t": " "}, {"t": fmt.Sprintf("−%d", minus), "s": "del"}}}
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
func tspSidebar(m Model, c tern.Caps) tern.Element {
	heading := tspNode("row", "navhead", map[string]any{"gap": "xs", "align": "center"},
		tspRoleText("heading", "Workspaces", "paseo.sidebar-title", "muted"),
		tspNode("col", "space", map[string]any{"grow": 1}),
		tspNavButton(c, "search", "Search", "paseo-search", "paseo.quiet", false),
	)
	var kids []tern.Element
	for i, r := range m.rows {
		key := fmt.Sprintf("r%d-%s", i, tspID(r.key))
		switch r.kind {
		case rowProject:
			prefix := "▾ "
			if m.state != nil && m.state.Collapsed[r.key] {
				prefix = "▸ "
			}
			kids = append(kids, tspNavButton(c, key, prefix+r.label, "paseo-project="+tspID(r.key), "paseo.project", false))
		case rowWorkspace:
			if r.ws == nil {
				continue
			}
			selected := r.key == m.selWS
			label := r.ws.ws.DisplayName()
			status := ""
			switch r.ws.bucket {
			case bRunning:
				status = " · working"
			case bNeedsInput:
				status = " · review"
			case bFailed:
				status = " · failed"
			}
			kids = append(kids, tspNavButton(c, key, label+status, "paseo-ws="+tspID(r.key), "paseo.workspace", selected))
		case rowSection:
			kids = append(kids, tspRoleText(key, r.label, "paseo.sidebar-title", "muted"))
		default:
			if r.label != "" {
				kids = append(kids, tspRoleText(key, r.label, "paseo.sidebar-title", "muted"))
			}
		}
	}
	list := tspNode("scroll", "list", map[string]any{"role": "paseo.scroll", "grow": 1, "shrink": 1, "min": map[string]any{"h": 0}, "max": map[string]any{"h": 1}, "gap": "xs"}, kids...)
	return tspNode("col", "sidebar", map[string]any{"role": "paseo.sidebar", "basis": 0.21, "shrink": 0, "max": map[string]any{"w": "28ch", "h": 1}, "gap": "sm", "min": map[string]any{"w": "18ch", "h": 0}}, heading, list)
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
func tspView(m Model, c tern.Caps) tern.View {
	a := m.current()
	ctx := linkContext{files: m.fileLinks, tern: true}
	if a != nil {
		ctx.cwd = a.Cwd
	}
	showSide := (m.state == nil || !m.state.HideSidebar) && m.width >= 100
	title := "Paseo"
	if v := m.wsViews[m.selWS]; v != nil {
		title = v.ws.ProjectName() + " / " + v.ws.DisplayName()
	}
	tabItems := m.tabs()
	if a != nil && len(tabItems) <= 1 && a.Name != "" {
		// The workspace title already often equals the chat name.
		if v := m.wsViews[m.selWS]; v != nil && a.Name != v.ws.DisplayName() {
			title = v.ws.ProjectName() + " / " + a.Name
		}
	}
	var controls []tern.Element
	if !showSide {
		controls = append(controls, tspNavButton(c, "sidebar", "Workspaces", "paseo-search", "paseo.quiet", false))
	}
	controls = append(controls, tspRoleText("title", title, "paseo.heading", "neutral"), tspNode("col", "spacer", map[string]any{"grow": 1}))
	if m.width >= 100 {
		toggle := "Show list"
		if showSide {
			toggle = "Hide list"
		}
		controls = append(controls, tspNavButton(c, "toggle", toggle, "paseo-sidebar", "paseo.quiet", false))
	}
	// Existing new chat action remains available without a separate sidebar menu.
	newChat := tspNavButton(c, "new", "＋ Chat", "paseo-new", "paseo.quiet", false).Node()
	newChat.Props["disabled"] = !m.connected
	controls = append(controls, newChat)
	header := tspNode("row", "header", map[string]any{"role": "paseo.header", "gap": "sm", "align": "center", "wrap": true}, controls...)
	var tabs []tern.Element
	if len(tabItems) > 1 {
		for _, t := range tabItems {
			label := t.key()
			if ag := m.agentByID(t.agentID); ag != nil {
				label = agentLabel(*ag)
			}
			if t.sub != nil {
				label = "Subagent " + t.sub.SubID
			}
			tabs = append(tabs, tspNavButton(c, tspID(t.key()), label, "paseo-tab="+tspID(t.key()), "paseo.tab", t.key() == m.currentKey()))
		}
	}
	tabbar := tspNode("row", "tabs", map[string]any{"role": "paseo.tabs", "gap": "xs", "wrap": true}, tabs...)
	rows := []tern.Element{}
	if m.historyHasOlder || m.historyOlderLoading {
		rows = append(rows, tspButton(c, "older", "Load older messages", "paseo-older="+tspID(tspChatToken(m)), m.historyOlderLoading))
	}
	if m.historyError != "" {
		rows = append(rows, tspText("history-error", m.historyError))
	}
	if m.timeline != nil {
		var work []tern.Element
		firstWorkKey := ""
		actionCount := 0
		flushWork := func() {
			if len(work) == 0 {
				return
			}
			if len(work) > 1 && c.HasKind("section") {
				label := fmt.Sprintf("Work · %d actions", actionCount)
				if actionCount == 0 {
					label = "Thinking"
				}
				rows = append(rows, tspNode("section", "work-"+firstWorkKey, map[string]any{"head": label, "role": "paseo.work", "collapsible": true, "collapsed": false}, work...))
			} else {
				rows = append(rows, work...)
			}
			work = nil
			firstWorkKey = ""
			actionCount = 0
		}
		for i, e := range m.timeline.Entries {
			if e == nil {
				continue
			}
			key := fmt.Sprintf("entry-%d-%d", e.sourceStart, i)
			if e.sourceStart > 0 || e.sourceEnd > 0 {
				key = fmt.Sprintf("entry-%d", e.sourceStart)
			} else if e.Tool != nil && e.Tool.CallID != "" {
				key = "tool-" + tspID(e.Tool.CallID)
			} else if e.MessageID != "" {
				key = e.Kind + "-" + tspID(e.MessageID)
			}
			node := tspEntry(c, e, key, ctx, a != nil && a.Status == "running" && i == len(m.timeline.Entries)-1)
			if e.Kind == "reasoning" || e.Kind == "tool" {
				if firstWorkKey == "" {
					firstWorkKey = key
				}
				work = append(work, node)
				if e.Kind == "tool" {
					actionCount++
				}
			} else {
				flushWork()
				rows = append(rows, node)
			}
		}
		flushWork()
	}
	if len(rows) == 0 {
		msg := "Select a workspace to begin"
		if a != nil {
			msg = "No messages yet"
		}
		if m.historyRefreshing {
			msg = "Loading conversation…"
		}
		rows = append(rows, tspText("empty", msg))
	}
	body := tspNode("col", "conversation", map[string]any{"role": "paseo.conversation", "grow": 1, "shrink": 1, "gap": "sm", "min": map[string]any{"h": 0, "w": 0}, "max": map[string]any{"h": 1}}, header, tabbar, tspTranscript(m, c, rows...))
	layout := []tern.Element{body}
	if showSide {
		layout = append([]tern.Element{tspSidebar(m, c)}, layout...)
	}
	main := tspNode("row", "layout", map[string]any{"role": "paseo.layout", "align": "stretch", "gap": "md", "grow": 1, "basis": 1, "shrink": 1, "min": map[string]any{"h": 0}, "max": map[string]any{"h": 1}}, layout...)
	dock := []tern.Element{}
	if m.status != "" && (m.isErr || time.Since(m.statusT) < 8*time.Second) {
		tone := "muted"
		if m.isErr {
			tone = "error"
		}
		dock = append(dock, tspRoleText("status", m.status, "paseo.dock-status", tone))
	}
	if a != nil && len(m.perms[a.ID]) > 0 {
		dock = append(dock, tspButton(c, "review", "Review pending request", "paseo-review="+tspID(tspChatToken(m)), false))
	}
	var attachments []tern.Element
	for i, f := range m.attachments {
		file := tspText("file", filepath.Base(f))
		if c.HasKind("attachment") {
			props := map[string]any{"name": tspClean(filepath.Base(f), 1024), "path": f, "variant": "pill"}
			if blob := m.tspAttachmentBlobs[f]; blob != "" {
				props["blob"] = blob
				props["variant"] = "chip"
			}
			file = tspNode("attachment", "file", props)
		}
		attachments = append(attachments, tspNode("col", fmt.Sprint("attach-", i), map[string]any{"gap": "xs"}, file, tspNavButton(c, "remove", "Remove", "paseo-remove="+tspID(f), "paseo.quiet", false)))
	}
	if len(attachments) > 0 {
		dock = append(dock, tspNode("row", "attachments", map[string]any{"role": "paseo.attachments", "composerPart": "attachments", "gap": "sm", "wrap": true, "align": "start"}, attachments...))
	}
	sendable := a != nil && m.selSub == nil && m.connected && m.br != nil && m.overlay == ovNone
	if c.HasKind("editor") {
		dock = append(dock, tspNode("editor", tspComposerKey(m), map[string]any{"text": m.input.Value(), "cursor": tspComposerCursor(m), "role": "paseo.editor", "placeholder": "Ask or steer your agent…", "readonly": a == nil || m.selSub != nil || m.overlay != ovNone, "sendable": sendable, "markdown": true, "variant": "well", "maxLines": 8}))
	} else {
		dock = append(dock, tspText("composer", m.input.Value()))
	}
	identity := tspID(tspChatToken(m))
	status := "Not connected · " + tspHostLabel(m.cfg.HostLabel)
	tone := "warning"
	if m.connected {
		status = "Connected"
		tone = "muted"
		if a != nil {
			status = a.Status
			tone = tspToneForStatus(status)
		}
	}
	meta := []tern.Element{}
	if a != nil {
		if a.Provider != "" {
			meta = append(meta, tspNode("text", "model", map[string]any{"text": tspClean(a.Provider, 256), "composerPart": "model", "tone": "muted", "role": "paseo.meta"}))
		}
		if a.Thinking != "" && a.Thinking != "none" {
			meta = append(meta, tspNode("text", "effort", map[string]any{"text": tspClean(a.Thinking, 64), "composerPart": "effort", "tone": "muted", "role": "paseo.meta"}))
		}
		if u := a.Snap.LastUsage; u != nil && u.ContextWindowMaxTokens > 0 {
			meta = append(meta, tspNode("text", "usage", map[string]any{"text": fmt.Sprintf("ctx %d%%", u.ContextWindowUsed*100/u.ContextWindowMaxTokens), "composerPart": "usage", "tone": "muted", "role": "paseo.meta"}))
		}
	}
	meta = append(meta, tspRoleText("state", status, "paseo.meta", tone), tspNode("col", "fill", map[string]any{"grow": 1}))
	if a != nil && (a.Status == "running" || a.Status == "working") {
		meta = append(meta, tspButton(c, "stop", "Stop", "paseo-stop="+identity, !sendable))
	}
	meta = append(meta, tspButton(c, "queue", "Queue", "paseo-queue="+identity, !sendable || (strings.TrimSpace(m.input.Value()) == "" && len(m.attachments) == 0)), tspButton(c, "send", "Send ↵", "paseo-send="+identity, !sendable || (strings.TrimSpace(m.input.Value()) == "" && len(m.attachments) == 0)))
	dock = append(dock, tspNode("row", "actions", map[string]any{"role": "paseo.composer-bar", "composerPart": "bar", "gap": "sm", "align": "center", "wrap": true}, meta...))
	compose := tspNode("col", "compose", map[string]any{"role": "paseo.composer", "composerPart": "composer", "markdown": true, "foldUnfocused": false, "gap": "xs"}, dock...)
	railKids := []tern.Element{}
	if showSide && c.HasKind("spacer") {
		// Same basis/bounds as the real sidebar above: the composer follows
		// the conversation's center rather than the whole terminal pane.
		railKids = append(railKids, tspNode("spacer", "navspace", map[string]any{"basis": 0.21, "shrink": 0, "min": map[string]any{"w": "18ch"}, "max": map[string]any{"w": "28ch"}}))
	}
	railKids = append(railKids, tspNode("col", "body", map[string]any{"role": "paseo.dock-body", "grow": 1, "shrink": 1, "min": map[string]any{"w": 0}}, compose))
	rail := tspNode("row", "rail", map[string]any{"role": "paseo.dock-rail", "gap": "md", "align": "start"}, railKids...)
	view := tern.View{Main: tern.Nodes([]tern.Element{main}), Dock: tern.Nodes([]tern.Element{rail})}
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
		title = "Workspaces & commands"
		if p := m.palette; p != nil {
			kids = append(kids, tspText("query", "Search: "+p.input.Value()+"▏"))
			for i, r := range p.rows {
				if i > 100 {
					break
				}
				label := r.header
				switch {
				case r.action != nil:
					label = r.action.title
				case r.ws != nil:
					label = r.ws.title
					if r.agent != nil {
						label += " / " + r.agent.title
					}
				}
				if i == p.sel {
					label = "● " + label
				}
				if r.ws != nil || r.action != nil {
					kids = append(kids, tspButton(c, fmt.Sprint(i), label, fmt.Sprintf("paseo-palette=%d", i), false))
				} else {
					kids = append(kids, tspLabel(fmt.Sprint(i), label))
				}
			}
		}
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
	kids = append([]tern.Element{tspLabel("heading", title)}, kids...)
	kids = append(kids, tspButton(c, "dismiss", "Close · Esc", "paseo-modal=esc", false))
	if c.HasKind("overlay") {
		return tspNode("overlay", key, map[string]any{"modal": true, "size": "lg"}, tspScroll(c, "content", kids...))
	}
	return tspCol(key, kids...)
}
func tspViewEvent(m Model, ev tern.Event) (Model, tea.Cmd, bool) {
	a, ok := ev.(*tern.Action)
	if !ok {
		return m, nil, false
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
		case "paseo-sidebar":
			m.focus = focusList
			m.input.Blur()
			return runes("b")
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
