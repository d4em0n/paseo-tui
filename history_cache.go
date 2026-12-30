package main

import (
	"encoding/json"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

const (
	historyCacheCount  = 8
	historyCacheBytes  = 48 << 20
	historyViewBytes   = 16 << 20
	historyViewEntries = 2000
)

type timelineCursor struct {
	Epoch string `json:"epoch"`
	Seq   uint64 `json:"seq"`
}
type timelinePosition struct {
	Start uint64 `json:"start"`
	End   uint64 `json:"end"`
}
type cachedTranscript struct {
	timeline             *Timeline
	render               map[*Entry]cached
	hints                bool
	cursor, start        *timelineCursor
	older, ready, follow bool
	offset               int
	bytes                int
}
type olderHistoryMsg struct {
	br        *Bridge
	gen       uint64
	requested timelineCursor
	items     []json.RawMessage
	positions []timelinePosition
	start     *timelineCursor
	hasOlder  bool
	err       error
}

func (m *Model) rememberTranscript() {
	if m.streamID == "" || m.timeline == nil || !m.historyReady {
		return
	}
	if m.transcriptCache == nil {
		m.transcriptCache = make(map[string]cachedTranscript)
	}
	m.forgetTranscript(m.streamID)
	size := m.timeline.retainedBytes()
	for _, c := range m.render.cache {
		size += len(c.out)
	}
	if size > historyCacheBytes {
		return
	}
	m.transcriptCache[m.streamID] = cachedTranscript{
		timeline: m.timeline, render: m.render.cache, hints: m.render.Hints,
		cursor: m.historyCursor, start: m.historyStart, older: m.historyHasOlder,
		ready: m.historyReady, follow: m.follow, offset: m.vp.YOffset, bytes: size,
	}
	m.transcriptLRU = append(m.transcriptLRU, m.streamID)
	m.transcriptBytes += size
	for len(m.transcriptLRU) > historyCacheCount || m.transcriptBytes > historyCacheBytes {
		m.forgetTranscript(m.transcriptLRU[0])
	}
}

func (m *Model) forgetTranscript(key string) {
	if c, ok := m.transcriptCache[key]; ok {
		m.transcriptBytes -= c.bytes
		delete(m.transcriptCache, key)
	}
	for i, k := range m.transcriptLRU {
		if k == key {
			m.transcriptLRU = append(m.transcriptLRU[:i], m.transcriptLRU[i+1:]...)
			break
		}
	}
}

// Switch immediately to the cached view. Restored entries retain their rendered
// text (the renderer verifies revision, width and style on each cache hit).
func (m *Model) switchTranscript(key string) {
	if m.streamID == key {
		return
	}
	m.rememberTranscript()
	m.streamID = key
	m.timeline = NewTimeline()
	m.render.Reset()
	m.historyCursor, m.historyStart = nil, nil
	m.historyHasOlder, m.historyReady, m.historyOlderLoading = false, false, false
	m.follow = true
	offset := 0
	if c, ok := m.transcriptCache[key]; ok {
		m.forgetTranscript(key)
		m.timeline = c.timeline
		if c.hints == m.render.Hints {
			m.render.cache = c.render
		}
		m.historyCursor, m.historyStart = c.cursor, c.start
		m.historyHasOlder, m.historyReady, m.follow = c.older, c.ready, c.follow
		offset = c.offset
	}
	m.detailsScroll = 0
	m.historyError = ""
	m.historyRefreshing = key != ""
	m.layout()
	if !m.follow {
		m.vp.SetYOffset(offset)
	}
}

// Build one projected page. Positions are optional for the bundled demo bridge.
func timelineFromPage(items []json.RawMessage, positions []timelinePosition) *Timeline {
	t := NewTimeline()
	for i, item := range items {
		var pos timelinePosition
		if i < len(positions) {
			pos = positions[i]
		}
		t.ApplyPosition(item, pos)
	}
	return t
}

func (m *Model) acceptsTimeline(b BridgeMsg) bool {
	return b.AgentID == m.streamID && b.WatchGen == m.watchGen && m.selSub == nil
}

func (m *Model) applyHistoryPage(b BridgeMsg) {
	previousOffset, follow := m.vp.YOffset, m.follow
	anchor := ""
	if !follow && previousOffset < len(m.vpLines) {
		anchor = m.vpLines[previousOffset]
	}
	m.timeline = timelineFromPage(b.Items, b.Positions)
	m.render.Reset()
	m.historyCursor, m.historyStart = b.Cursor, b.Start
	m.historyHasOlder, m.historyReady, m.historyRefreshing, m.historyOlderLoading = b.HasOlder, true, false, false
	m.historyError = ""
	m.refreshViewport()
	if !follow {
		// Keep the first visible line when the refreshed tail still overlaps.
		best, distance := previousOffset, len(m.vpLines)+1
		if strings.TrimSpace(anchor) != "" {
			for i, line := range m.vpLines {
				if line != anchor {
					continue
				}
				d := i - previousOffset
				if d < 0 {
					d = -d
				}
				if d < distance {
					best, distance = i, d
				}
			}
		}
		m.vp.SetYOffset(best)
	}
}

// PageUp (or a wheel-up at history start) fetches one older bounded page,
// while the adjacent page and cursor prevent stale responses from being spliced.
func (m *Model) loadOlder() tea.Cmd {
	if m.selSub != nil || !m.historyHasOlder || m.historyStart == nil || m.historyOlderLoading || m.historyRefreshing || m.br == nil || !m.connected {
		return nil
	}
	if len(m.timeline.Entries) >= historyViewEntries || m.timeline.retainedBytes() >= historyViewBytes {
		m.setStatus("History window full; Ctrl+R returns to the latest messages.", false)
		return nil
	}
	m.historyOlderLoading = true
	m.follow = false
	m.refreshViewport()
	m.vp.GotoTop()
	br, gen, start, id := m.br, m.watchGen, *m.historyStart, m.streamID
	return func() tea.Msg {
		data, err := br.Call("older", map[string]any{"agentId": id, "watchGen": gen, "start": start}, 25*time.Second)
		var result struct {
			Items     []json.RawMessage  `json:"items"`
			Positions []timelinePosition `json:"positions"`
			Start     *timelineCursor    `json:"start"`
			HasOlder  bool               `json:"hasOlder"`
		}
		if err == nil {
			err = json.Unmarshal(data, &result)
		}
		return olderHistoryMsg{br: br, gen: gen, requested: start, items: result.Items, positions: result.Positions, start: result.Start, hasOlder: result.HasOlder, err: err}
	}
}

func (m *Model) applyOlderHistory(msg olderHistoryMsg) {
	if m.br != msg.br || m.watchGen != msg.gen || !m.historyOlderLoading {
		return
	}
	m.historyOlderLoading = false
	if m.historyStart == nil || *m.historyStart != msg.requested {
		m.refreshViewport()
		return
	}
	if msg.err != nil {
		m.setStatus("Load older messages: "+msg.err.Error(), true)
		m.refreshViewport()
		return
	}
	if msg.start != nil && (msg.start.Epoch != msg.requested.Epoch || msg.start.Seq >= msg.requested.Seq) {
		m.setStatus("Older messages changed; try again.", true)
		m.refreshViewport()
		return
	}
	oldLines, oldOffset := len(m.vpLines), m.vp.YOffset
	older := timelineFromPage(msg.items, msg.positions)
	if len(older.Entries)+len(m.timeline.Entries) > historyViewEntries || older.retainedBytes()+m.timeline.retainedBytes() > historyViewBytes {
		m.setStatus("History window full; Ctrl+R returns to the latest messages.", false)
		m.refreshViewport()
		return
	}
	m.timeline.prepend(older)
	if len(m.render.cache) > len(m.timeline.Entries) {
		keep := make(map[*Entry]cached, len(m.timeline.Entries))
		for _, e := range m.timeline.Entries {
			if c, ok := m.render.cache[e]; ok {
				keep[e] = c
			}
		}
		m.render.cache = keep
	}
	if msg.start != nil {
		m.historyStart = msg.start
	}
	m.historyHasOlder = msg.hasOlder
	m.follow = false
	m.refreshViewport()
	// No jump when rows are inserted above the previously visible content.
	m.vp.SetYOffset(max(0, oldOffset+len(m.vpLines)-oldLines))
}

// Bound live accumulation and the render cache even if the user keeps the
// same agent open for days. Older rows remain available from the daemon.
func (m *Model) boundTranscript() {
	if m.timeline == nil {
		return
	}
	removed := m.timeline.trimHead(historyViewEntries, historyViewBytes)
	if len(removed) == 0 {
		return
	}
	for _, e := range removed {
		delete(m.render.cache, e)
	}
	if m.historyCursor != nil {
		for _, e := range m.timeline.Entries {
			if e.sourceStart == 0 {
				continue
			}
			m.historyStart = &timelineCursor{Epoch: m.historyCursor.Epoch, Seq: e.sourceStart}
			m.historyHasOlder = true
			break
		}
	}
}

func (m *Model) historyPrefix() string {
	if !m.historyHasOlder {
		return ""
	}
	text := "Earlier messages · PgUp or scroll up to load"
	if m.historyOlderLoading {
		text = "Loading earlier messages…"
	}
	return sMuted.Render("  "+text) + "\n\n"
}

func entryRetainedBytes(e *Entry) int {
	n := 128 + len(e.Kind) + len(e.Text) + len(e.MessageID) + len(e.ForkedOf) + len(e.Level)
	for _, t := range e.Todos {
		n += len(t.Text) + len(t.Status) + len(t.ActiveForm) + 32
	}
	if t := e.Tool; t != nil {
		d := t.Detail
		n += len(t.CallID) + len(t.Name) + len(t.Status) + len(t.Error) + 256
		for _, s := range []string{d.Type, d.Command, d.Output, d.FilePath, d.Content, d.UnifiedDiff, d.OldString, d.NewString, d.Query, d.ToolName, d.URL, d.Label, d.Text, d.Description, d.SubAgent, d.Log, d.Worktree, d.Branch} {
			n += len(s)
		}
		for _, s := range d.FilePaths {
			n += len(s) + 16
		}
	}
	return n
}

func (t *Timeline) retainedBytes() int {
	n := 0
	for _, e := range t.Entries {
		n += entryRetainedBytes(e)
	}
	return n
}

func (t *Timeline) rebuildCalls() {
	t.byCall = map[string]*Entry{}
	for _, e := range t.Entries {
		if e.Tool != nil && e.Tool.CallID != "" {
			t.byCall[e.Tool.CallID] = e
		}
	}
}

func (t *Timeline) trimHead(maxEntries, maxBytes int) []*Entry {
	size := t.retainedBytes()
	n := 0
	for len(t.Entries)-n > 1 && (len(t.Entries)-n > maxEntries || size > maxBytes) {
		size -= entryRetainedBytes(t.Entries[n])
		n++
	}
	if n == 0 {
		return nil
	}
	removed := append([]*Entry(nil), t.Entries[:n]...)
	t.Entries = append([]*Entry(nil), t.Entries[n:]...)
	t.rebuildCalls()
	return removed
}

// An older page can contain a tool call whose latest update was streamed into
// our recent page. Keep one tool, use its latest state, and restore its earlier
// placement. The same is true of the single todo card.
func (t *Timeline) prepend(older *Timeline) {
	used := map[*Entry]bool{}
	prefix := make([]*Entry, 0, len(older.Entries))
	for _, e := range older.Entries {
		var existing *Entry
		if e.Tool != nil && e.Tool.CallID != "" {
			existing = t.byCall[e.Tool.CallID]
		}
		if e.Kind == "todo" {
			for _, candidate := range t.Entries {
				if candidate.Kind == "todo" {
					existing = candidate
					break
				}
			}
		}
		if existing != nil {
			used[existing] = true
			// Snapshot can carry a newer lifecycle update than the selected page.
			if existing.sourceEnd >= e.sourceEnd {
				existing.sourceStart = e.sourceStart
				e = existing
			}
		}
		prefix = append(prefix, e)
	}
	for _, e := range t.Entries {
		if !used[e] {
			prefix = append(prefix, e)
		}
	}
	t.Entries = prefix
	t.rebuildCalls()
}

const maxLiveText = 1 << 20
const liveTruncation = "\n…[terminal text limit reached]"

func appendLiveText(current, next string) string {
	if strings.HasSuffix(current, liveTruncation) {
		return current
	}
	if len(current)+len(next) <= maxLiveText {
		return current + next
	}
	remaining := max(0, maxLiveText-len(current))
	if remaining > len(next) {
		remaining = len(next)
	}
	for remaining > 0 && remaining < len(next) && next[remaining]&0xc0 == 0x80 {
		remaining--
	}
	return current + next[:remaining] + liveTruncation
}

func timelinePositionAt(pos timelinePosition, e *Entry) {
	if pos.Start != 0 && (e.sourceStart == 0 || pos.Start < e.sourceStart) {
		e.sourceStart = pos.Start
	}
	if pos.End > e.sourceEnd {
		e.sourceEnd = pos.End
	}
}

func watchFields(gen uint64, id string, cursor *timelineCursor) map[string]any {
	fields := map[string]any{"agentId": id, "watchGen": gen}
	if cursor != nil {
		fields["cursor"] = cursor
	}
	return fields
}

type watchRequestErr struct {
	br  *Bridge
	gen uint64
	err error
}
