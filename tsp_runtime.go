package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stencil-hq/tern/sdk/go/tern"
)

const tspMaxDraftBytes = 1 << 20

// Native TSP screen's main region itself scrolls. Constrain our app row
// inside that region so only conversation/workspace lists scroll, regardless
// of pane dimensions or streaming transcript size. Scoped to our roles.
const tspLayoutCSS = `
[data-role='paseo.older'] { justify-content:center; }
[data-role='omp.user'] .sf-msg-body { background-color:var(--l2) !important; }
[data-role='omp.composer.bar'] [data-role='paseo.model'] { border:1px solid var(--well-line) !important; border-radius:18px !important; min-width:0; flex-shrink:1; color:var(--t1); padding:0 8px; }
[data-role='paseo.reply'] :is(h1,h2,h3) { color:var(--t1); }
[data-role='paseo.welcome'] { align-items:center; padding:28px 0; }
[data-role='paseo.welcome-title'] { font-size:1.8em; font-weight:650; color:var(--t1); }
[data-role='paseo.welcome-copy'] { color:var(--t3); font-size:0.95em; }
[data-role='paseo.status-note'] { text-align:center; color:var(--t3); font-size:0.9em; }
[data-role='paseo.pending'] { max-width:736px; margin:auto; padding:6px 10px; border-radius:12px; }
[data-role='omp.composer.bar'] { align-items:center; }
[data-role='omp.composer.bar'] [data-role='paseo.chip'] { min-width:0; flex-shrink:1; font-weight:500; border-radius:14px !important; color:var(--t3); }
[data-role='omp.composer.bar'] .sf-btn-label { min-width:0; overflow:hidden; text-overflow:ellipsis; white-space:nowrap; }
[data-role='omp.composer.bar'] [data-role='paseo.send'] { flex-shrink:0; border-radius:50% !important; width:32px; height:32px; min-width:32px; padding:0; background-color:var(--l2) !important; color:var(--t1) !important; }
[data-role='omp.composer.bar'] [data-role='paseo.send']:disabled { opacity:.45; }
[data-role='paseo.editor'] { border:none !important; background:transparent !important; font-family:inherit; }
[data-role='paseo.tool'] { color:var(--t3); }
[data-role='paseo.thought'] { color:var(--t3); font-style:italic; }
[data-role='paseo.context-card'] { padding:16px; gap:12px; }
[data-role='paseo.context-caption'] { color:var(--t3); font-size:.9em; }
[data-role='paseo.tab-rail'] { width:100%; min-width:0; max-width:736px; margin:0 auto; padding:2px 4px; gap:7px; align-items:center; justify-content:flex-start; }
[data-role='paseo.tabs'] { min-width:0; max-width:100%; overflow-x:auto; scrollbar-width:none; scroll-padding:5px; flex:0 1 auto !important; border:0 !important; border-radius:12px !important; padding:2px !important; gap:2px; background:var(--l1) !important; box-shadow:inset 0 0 0 1px var(--well-line); }
[data-role='paseo.tabs'] .sf-tab { flex-shrink:0; white-space:nowrap; border:0 !important; border-radius:9px !important; height:24px; padding:0 9px; font-size:12px; }
[data-role='paseo.tabs'] .sf-tab.on { background:var(--l2) !important; box-shadow:0 1px 3px rgba(0,0,0,.09), inset 0 0 0 1px var(--well-line); color:var(--t1); }
[data-role='paseo.tabs'] .sf-tab .sf-t-muted { font-size:.85em; }
[data-role='paseo.tab-rail'] [data-role='paseo.chip'] { min-width:0; flex-shrink:0; border-radius:14px !important; color:var(--t3); background:var(--l1); }
[data-role='paseo.tab-rail'] .sf-btn-label { white-space:nowrap; overflow:hidden; text-overflow:ellipsis; }

`

// The bridge, commands and draft/send policy belong to Model. Native mode
// changes rendering and input only; it never creates a second bridge watcher.
type tspRuntime struct {
	ctx            context.Context
	session        *tern.Session
	surface        *tern.Surface
	epoch          int
	focusID        string
	scrollGen      uint64
	scrollAnchor   string
	reportedStatus string
	reportedTitle  string
	paste          tspPasteState
	previews       map[string]bool
	selectAll      tspSelection
	err            error
}

type tspInputMsg struct {
	input tern.Input
	err   error
}
type tspProgramModel struct {
	model Model
	rt    *tspRuntime
}

func (r *tspRuntime) open() error {
	r.epoch++
	r.focusID = ""
	var err error
	r.surface, err = r.session.Open(tern.SurfaceOptions{
		ID: fmt.Sprintf("paseo-%d", r.epoch), Mode: tern.Inline, Chat: true,
		Title: "Paseo TUI", Role: "paseo.session", Font: tern.FontSans, Discard: true,
	})
	if err != nil {
		return err
	}
	return r.surface.Stylesheet("layout", tspLayoutCSS)
}

// The SDK exclusively owns terminal I/O. Bubble Tea is retained as the
// existing Model's command scheduler, without its input or rendering loops.
func runTSPProgram(m Model) (tea.Model, bool, error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s, err := tern.Connect(ctx, tern.Options{App: "paseo-tui", Version: version,
		Features: []string{tern.FeatureEdit, tern.FeatureSend}})
	if err != nil {
		return m, false, err
	}
	defer s.Close()
	caps := s.Caps()
	// At minimum require native containers, text, buttons and the editor. We
	// cannot draw a usable composer with a partially implemented TSP server.
	for _, kind := range []string{"col", "row", "text", "button", "editor", "scroll"} {
		if !caps.HasKind(kind) {
			return m, false, fmt.Errorf("TSP terminal lacks %s", kind)
		}
	}
	if !caps.HasFeature(tern.TermFeatureStyles) {
		return m, false, fmt.Errorf("TSP terminal lacks scoped layout styles")
	}
	// Enhanced paste is initiated by the terminal only after a real user
	// paste/drop. Never issue an unsolicited clipboard read. All writes
	// use os.Stdout (the SDK's same file handle) and complete OSC packets.
	_, _ = os.Stdout.WriteString("\x1b[?5522h")
	defer os.Stdout.WriteString("\x1b[?5522l")
	r := &tspRuntime{ctx: ctx, session: s}
	if err := r.open(); err != nil {
		return m, false, err
	}
	m.tspNative = true
	defer os.Stdout.WriteString("\x1b]7501;state=clear:app=paseo-tui\x1b\\")
	p := tea.NewProgram(tspProgramModel{m, r}, tea.WithInput(nil),
		tea.WithOutput(io.Discard), tea.WithoutRenderer(), tea.WithContext(ctx))
	final, err := p.Run()
	result, ok := final.(tspProgramModel)
	if !ok {
		return m, true, err
	}
	if err == nil {
		err = r.err
	}
	if err != nil {
		result.model.shutdown()
	}
	return result.model, true, err
}

func (r *tspRuntime) next() tea.Cmd {
	return func() tea.Msg {
		i, e := r.session.Next(r.ctx)
		return tspInputMsg{i, e}
	}
}
func (w tspProgramModel) Init() tea.Cmd {
	// No Bubble Tea window-size message is generated for a discarded output.
	// The resize event from Tern updates this geometry; only Model's internal
	// layout uses cells, native layout itself uses the terminal's actual size.
	return tea.Batch(w.model.Init(), w.rt.next(), func() tea.Msg {
		return tea.WindowSizeMsg{Width: max(40, w.rt.session.Caps().Cols), Height: 40}
	})
}
func (w tspProgramModel) View() string { return "" }
func (w tspProgramModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	r := w.rt
	var cmd, next tea.Cmd
	if im, ok := msg.(tspInputMsg); ok {
		if im.err != nil {
			if !errors.Is(im.err, context.Canceled) {
				r.err = im.err
			}
			w.model.shutdown()
			return w, tea.Quit
		}
		next = r.next()
		switch ev := im.input.(type) {
		case tern.Clipboard:
			r.paste.replace = r.selectAll.active(w.model)
			oldID := r.paste.id
			w.model, cmd = r.paste.packet(w.model, ev, os.Stdout)
			if oldID != "" && r.paste.id == "" {
				r.selectAll.clear(&w.model)
			}
		case tern.Key:
			if r.selectAll.start(&w.model, ev) {
				break
			}
			if k, ok := tspTeaKey(ev); ok {
				if handled := r.selectAll.apply(&w.model, k); handled {
					break
				}
				if by := tspNativeScroll(w.model, k); by != "" && r.session.Caps().HasKind("scroll") {
					if err := r.scrollChat(w.model, by); err != nil {
						r.err = err
						return w, tea.Quit
					}
				} else {
					w.model, cmd = tspKey(w.model, k)
				}
			}
		case tern.Event:
			if ev.Surface() != "" && ev.Surface() != r.surface.ID() {
				return w, next
			}
			switch e := ev.(type) {
			case *tern.Resize:
				w.model, cmd = tspModelUpdate(w.model, tea.WindowSizeMsg{Width: max(40, e.Cols), Height: w.model.height})
			case *tern.Gone:
				// When Tern discards a surface (e.g. remote client reattaches),
				// recreate only that surface. The bridge and model stay live.
				if r.surface.Closed() {
					if err := r.open(); err != nil {
						r.err = err
						return w, tea.Quit
					}
				}
			case *tern.ErrorEvent:
				// A rejected frame cannot be reconciled against the SDK's sent
				// tree. Reopen once, then stop rather than loop on unsupported UI.
				if r.epoch > 1 {
					r.err = fmt.Errorf("TSP rejected native view: %s", titleSafe(e.Msg, 160))
					return w, tea.Quit
				}
				_ = r.surface.Remove()
				if err := r.open(); err != nil {
					r.err = err
					return w, tea.Quit
				}
			case *tern.Edit:
				r.selectAll.clear(&w.model)
				w.model, cmd = tspEdit(w.model, e)
			case *tern.Send:
				r.selectAll.clear(&w.model)
				w.model, cmd = tspSend(w.model, e)
			case *tern.Focus:
				if e.ID == tspComposerID(w.model) && tspCanEdit(w.model) {
					w.model.focus = focusInput
					cmd = w.model.input.Focus()
					r.focusID = e.ID
				} else if e.ID == "" && w.model.overlay == ovNone && w.model.focus == focusInput {
					w.model, cmd = tspKey(w.model, tea.KeyMsg{Type: tea.KeyEsc})
					r.focusID = ""
				}
			default:

				if m, c, used := tspViewEvent(w.model, ev); used {
					w.model, cmd = m, c
				}
			}
		}
	} else if preview, ok := msg.(tspThumbnailMsg); ok {
		if preview.blob != "" && r.previews[preview.path] {
			if w.model.tspAttachmentBlobs == nil {
				w.model.tspAttachmentBlobs = map[string]string{}
			}
			for _, path := range w.model.attachments {
				if path == preview.path {
					w.model.tspAttachmentBlobs[path] = preview.blob
					break
				}
			}
		}
	} else {
		w.model, cmd = tspModelUpdate(w.model, msg)
	}
	if !r.selectAll.active(w.model) {
		r.selectAll.clear(&w.model)
	}
	cmd = tea.Batch(cmd, r.thumbnails(&w.model))
	if r.surface.Closed() {
		if err := r.open(); err != nil {
			r.err = err
			return w, tea.Quit
		}
	}
	if err := r.surface.Render(tspView(w.model, r.session.Caps())); err != nil {
		r.err = err
		return w, tea.Quit
	}
	if r.scrollGen != w.model.watchGen {
		r.scrollAnchor = ""
		if tail := tspLastChatNode(w.model); tail != "" {
			r.scrollGen = w.model.watchGen
			if err := r.surface.Reveal(tail, "end"); err != nil {
				r.err = err
				return w, tea.Quit
			}
		}
	}

	focus := ""
	if w.model.focus == focusInput && tspCanEdit(w.model) {
		focus = tspComposerID(w.model)
	}
	if focus != r.focusID {
		// A render may itself be waiting for credit. Focus is queued by the
		// SDK behind the render; never queue a focus request for every tick.
		if err := r.surface.Focus(focus); err != nil {
			r.err = err
			return w, tea.Quit
		}
		r.focusID = focus
	}
	r.reportSelected(w.model)
	return w, tea.Batch(cmd, next)
}

func tspModelUpdate(m Model, msg tea.Msg) (Model, tea.Cmd) {
	v, c := m.Update(msg)
	if n, ok := v.(Model); ok {
		return n, c
	}
	return m, c
}
func tspKey(m Model, k tea.KeyMsg) (Model, tea.Cmd) { return tspModelUpdate(m, k) }

// Match the default transcript shortcuts, but move the actual native
// scroll region instead of the invisible ANSI viewport.
// Inline chat main scrolls with the host. The native protocol reveal op
// targets direct transcript nodes (scroll op itself ignores inline main).
func tspChatNodes(m Model) []string {
	var nodes []string
	if m.historyHasOlder || m.historyOlderLoading {
		nodes = append(nodes, "main.older")
	}
	if m.timeline != nil {
		for i, e := range m.timeline.Entries {
			if e != nil {
				nodes = append(nodes, "main."+tspEntryKey(m, e, i))
			}
		}
	}
	return nodes
}
func tspLastChatNode(m Model) string {
	nodes := tspChatNodes(m)
	if len(nodes) == 0 {
		return ""
	}
	return nodes[len(nodes)-1]
}
func (r *tspRuntime) scrollChat(m Model, by string) error {
	nodes := tspChatNodes(m)
	if len(nodes) == 0 {
		return nil
	}
	i := len(nodes) - 1
	for n, k := range nodes {
		if k == r.scrollAnchor {
			i = n
			break
		}
	}
	switch by {
	case "line-up":
		i--
	case "line-down":
		i++
	case "page-up":
		i -= max(2, m.height/8)
	case "page-down":
		i += max(2, m.height/8)
	case "start":
		i = 0
	case "end":
		i = len(nodes) - 1
	}
	i = min(max(0, i), len(nodes)-1)
	r.scrollAnchor = nodes[i]
	at := "start"
	if by == "end" || i == len(nodes)-1 {
		at = "end"
		r.scrollAnchor = ""
	}
	return r.surface.Reveal(nodes[i], at)
}
func tspNativeScroll(m Model, k tea.KeyMsg) string {
	if m.overlay != ovNone {
		return ""
	}
	switch k.String() {
	case "pgup", "ctrl+u":
		return "page-up"
	case "pgdown", "ctrl+d":
		return "page-down"
	}
	if m.focus == focusInput {
		return ""
	}
	switch k.String() {
	case "K":
		return "line-up"
	case "J":
		return "line-down"
	case "g", "home":
		return "start"
	case "G", "end":
		return "end"
	}
	return ""
}

func tspTeaKey(k tern.Key) (tea.KeyMsg, bool) {
	if k.Meta {
		return tea.KeyMsg{}, false
	}
	if k.Name == "paste" {
		return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k.Text), Paste: true}, true
	}
	if k.Ctrl {
		if len(k.Name) == 1 && k.Name[0] >= 'a' && k.Name[0] <= 'z' {
			return tea.KeyMsg{Type: tea.KeyType(k.Name[0] - 'a' + 1), Alt: k.Alt}, true
		}
		if k.Name == "left" {
			return tea.KeyMsg{Type: tea.KeyCtrlLeft}, true
		}
		if k.Name == "right" {
			return tea.KeyMsg{Type: tea.KeyCtrlRight}, true
		}
		if k.Name == "home" {
			return tea.KeyMsg{Type: tea.KeyCtrlHome}, true
		}
		if k.Name == "end" {
			return tea.KeyMsg{Type: tea.KeyCtrlEnd}, true
		}
		return tea.KeyMsg{}, false
	}
	var t tea.KeyType
	switch k.Name {
	case "enter", "return":
		t = tea.KeyEnter
		if k.Shift {
			return tea.KeyMsg{Type: tea.KeyEnter, Alt: true}, true
		}
	case "escape", "esc":
		t = tea.KeyEsc
	case "backspace":
		t = tea.KeyBackspace
	case "delete":
		t = tea.KeyDelete
	case "tab":
		t = tea.KeyTab
		if k.Shift {
			t = tea.KeyShiftTab
		}
	case "up":
		t = tea.KeyUp
	case "down":
		t = tea.KeyDown
	case "left":
		t = tea.KeyLeft
	case "right":
		t = tea.KeyRight
	case "home":
		t = tea.KeyHome
	case "end":
		t = tea.KeyEnd
	case "page_up", "pageup", "pgup":
		t = tea.KeyPgUp
	case "page_down", "pagedown", "pgdown":
		t = tea.KeyPgDown
	default:
		s := k.Text
		if s == "" && utf8.RuneCountInString(k.Name) == 1 {
			s = k.Name
		}
		if s == "" {
			return tea.KeyMsg{}, false
		}
		if s == " " {
			return tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}, Alt: k.Alt}, true
		}
		return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s), Alt: k.Alt}, true
	}
	return tea.KeyMsg{Type: t, Alt: k.Alt}, true
}

// watchGen changes on every transcript switch/reconnect, not just when an
// agent ID changes; delayed A->B->A events must not edit or send a new draft.
func tspComposerKey(m Model) string { return fmt.Sprintf("composer-%d", m.watchGen) }
func tspComposerID(m Model) string  { return "dock.compose.line." + tspComposerKey(m) }
func tspCanEdit(m Model) bool       { return m.current() != nil && m.selSub == nil && m.overlay == ovNone }

func tspUTF16Len(s string) int {
	n := 0
	for _, r := range s {
		n++
		if r > 0xffff {
			n++
		}
	}
	return n
}
func tspUTF16Byte(s string, n int) (int, bool) {
	if n < 0 {
		return 0, false
	}
	for i, r := range s {
		if n == 0 {
			return i, true
		}
		n--
		if r > 0xffff {
			n--
		}
		if n < 0 {
			return 0, false
		}
	}
	return len(s), n == 0
}
func tspComposerCursor(m Model) int {
	lines := strings.Split(m.input.Value(), "\n")
	row := min(max(0, m.input.Line()), len(lines)-1)
	info := m.input.LineInfo()
	col := info.StartColumn + info.ColumnOffset
	r := []rune(lines[row])
	return tspUTF16Len(strings.Join(lines[:row], "\n")) + func() int {
		n := tspUTF16Len(string(r[:min(max(0, col), len(r))]))
		if row > 0 {
			n++
		}
		return n
	}()
}

func tspSetDraft(m *Model, value string, cursor int) bool {
	pos, ok := tspUTF16Byte(value, cursor)
	if !ok || len(value) > tspMaxDraftBytes || !utf8.ValidString(value) {
		return false
	}
	// Bubbles sanitizes controls/tabs. Reject rather than silently alter a
	// native edit so stale offsets never change unrelated draft content.
	for _, r := range value {
		if r < ' ' && r != '\n' || r == 0x7f {
			return false
		}
	}
	before := m.input.Value()
	m.input.SetHeight(composerMaxLines)
	if before != value {
		m.input.SetValue(value)
	}
	if m.input.Value() != value {
		m.input.SetValue(before)
		m.fitInput()
		return false
	}
	row := strings.Count(value[:pos], "\n")
	col := utf8.RuneCountInString(value[strings.LastIndex(value[:pos], "\n")+1 : pos])
	// SetValue puts the caret at the end. CursorUp/Down may navigate
	// softwrapped lines; bound the number of iterations by draft size.
	for steps := 0; m.input.Line() != row && steps <= len(value)+1; steps++ {
		if m.input.Line() > row {
			m.input.CursorUp()
		} else {
			m.input.CursorDown()
		}
	}
	m.input.SetCursor(col)
	m.fitInput()
	return true
}
func tspEdit(m Model, e *tern.Edit) (Model, tea.Cmd) {
	if e.ID != tspComposerID(m) || !tspCanEdit(m) {
		return m, nil
	}
	old := m.input.Value()
	a, okA := tspUTF16Byte(old, e.From)
	b, okB := tspUTF16Byte(old, e.To)
	if e.Len != tspUTF16Len(old) || !okA || !okB || a > b || len(old)-(b-a)+len(e.Text) > tspMaxDraftBytes {
		return m, nil
	}
	if !tspSetDraft(&m, old[:a]+e.Text+old[b:], e.Cursor) {
		return m, nil
	}
	m.focus = focusInput
	return m, tea.Batch(m.input.Focus(), m.refreshSlash())
}
func tspSend(m Model, e *tern.Send) (Model, tea.Cmd) {
	if e.ID != tspComposerID(m) || !tspCanEdit(m) || !m.connected || m.br == nil {
		return m, nil
	}
	// Native submit is for the currently displayed draft. Never refill a
	// cleared draft from a delayed/duplicated event: that could dispatch
	// the same mutation twice. External text must first become an edit.
	if m.input.Value() != e.Text {
		m.setStatus("Not sent: composer changed; review your draft", true)
		return m, nil
	}
	m.focus = focusInput
	return tspKey(m, tea.KeyMsg{Type: tea.KeyEnter})
}

// Reflect the selected agent and protect unsent local work using Tern's
// program-close guard. Never claim another background agent's status.
func (r *tspRuntime) reportSelected(m Model) {
	if m.prefs.Behavior.TerminalTitle {
		title := m.windowTitle()
		if title != r.reportedTitle {
			r.reportedTitle = title
			_, _ = os.Stdout.WriteString("\x1b]2;" + titleSafe(title, 110) + "\x07")
		}
	}
	state := tspProgramState(m)
	if state != r.reportedStatus {
		r.reportedStatus = state
		_, _ = os.Stdout.WriteString("\x1b]7501;state=" + state + ":app=paseo-tui\x1b\\")
	}
}

// A local draft or mutation is still work even when the selected agent is
// idle. Exclude automatic session restoration, which is safe to cancel.
func tspProgramState(m Model) string {
	state := "idle"
	if a := m.current(); a != nil && m.connected {
		switch {
		case len(m.perms[a.ID]) > 0:
			state = "blocked"
		case a.Status == "running" || a.Status == "working":
			state = "working"
		case a.Status == "error" || a.Status == "failed":
			state = "error"
		}
	}
	if state != "blocked" && (m.tspHasDrafts() || m.restartGate != nil && m.restartGate.pending > 0) {
		return "working"
	}
	if state == "idle" {
		for _, plan := range m.askPlans {
			if plan != nil && !plan.finished {
				return "blocked"
			}
		}
	}
	return state
}
