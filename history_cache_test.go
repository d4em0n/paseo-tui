package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func message(n int, text string) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{"type": "user_message", "messageId": fmt.Sprintf("m%d", n), "text": text})
	return raw
}

func historyTestModel(t *testing.T) Model {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("XDG_STATE_HOME", dir)
	t.Setenv("APPDATA", dir)
	t.Setenv("HOME", dir)
	m := NewModel(BridgeConfig{HostLabel: "test-history-cache"})
	m.width, m.height = 100, 30
	m.layout()
	return m
}

func TestTranscriptCacheRestoresContentCursorAndScroll(t *testing.T) {
	m := historyTestModel(t)
	m.switchTranscript("A")
	m.watchGen = 1
	var items []json.RawMessage
	var pos []timelinePosition
	for i := 1; i <= 30; i++ {
		items = append(items, message(i, strings.Repeat(fmt.Sprintf("A-%d ", i), 12)))
		pos = append(pos, timelinePosition{Start: uint64(i), End: uint64(i)})
	}
	m.handleBridge(BridgeMsg{Type: "history", AgentID: "A", WatchGen: 1, Items: items, Positions: pos, Cursor: &timelineCursor{"epoch-A", 30}, Start: &timelineCursor{"epoch-A", 1}, HasOlder: true})
	m.follow = false
	m.vp.SetYOffset(5)
	offset := m.vp.YOffset
	timeline := m.timeline
	rendered := m.render.cache[m.timeline.Entries[0]].out
	m.switchTranscript("B")
	m.watchGen = 2
	m.handleBridge(BridgeMsg{Type: "history", AgentID: "B", WatchGen: 2, Items: []json.RawMessage{message(1, "B data")}, Cursor: &timelineCursor{"epoch-B", 1}})
	m.switchTranscript("A")
	m.watchGen = 3
	if m.timeline != timeline || m.historyCursor.Seq != 30 || !m.historyReady || !m.historyHasOlder || m.follow || m.vp.YOffset != offset {
		t.Fatalf("cache failed restore: cursor %v follow %v offset %d want %d", m.historyCursor, m.follow, m.vp.YOffset, offset)
	}
	if m.render.cache[m.timeline.Entries[0]].out != rendered {
		t.Fatal("render cache was not kept")
	}
	// An A response from generation 1 (not just a different chat) cannot clear A3.
	m.handleBridge(BridgeMsg{Type: "history", AgentID: "A", WatchGen: 1, Items: []json.RawMessage{message(99, "old")}})
	m.handleBridge(BridgeMsg{Type: "history", AgentID: "B", WatchGen: 2})
	m.handleBridge(BridgeMsg{Type: "timeline_status", AgentID: "A", WatchGen: 3, Error: "Transport closed"})
	if m.timeline != timeline || m.historyError == "" || !m.historyRefreshing {
		t.Fatal("stale reply or failure replaced history")
	}
	m.handleBridge(BridgeMsg{Type: "timeline_ready", AgentID: "A", WatchGen: 3, Cursor: &timelineCursor{"epoch-A", 30}})
	if m.timeline != timeline || m.historyRefreshing || m.historyError != "" {
		t.Fatal("freshness reply modified the view")
	}
}

func TestOlderPagePreservesViewportAndRejectsStaleGeneration(t *testing.T) {
	m := historyTestModel(t)
	m.switchTranscript("A")
	m.watchGen = 3
	var items []json.RawMessage
	var positions []timelinePosition
	for i := 25; i <= 48; i++ {
		items = append(items, message(i, strings.Repeat("recent ", 5)))
		positions = append(positions, timelinePosition{uint64(i), uint64(i)})
	}
	start := &timelineCursor{"e", 25}
	m.applyHistoryPage(BridgeMsg{Items: items, Positions: positions, Cursor: &timelineCursor{"e", 48}, Start: start, HasOlder: true})
	m.follow = false
	m.vp.GotoTop()
	m.historyOlderLoading = true
	oldLines := len(m.vpLines)
	page := olderHistoryMsg{gen: 2, requested: *start, items: []json.RawMessage{message(24, "older")}, positions: []timelinePosition{{24, 24}}, start: &timelineCursor{"e", 24}, hasOlder: true}
	m.applyOlderHistory(page)
	if len(m.timeline.Entries) != 24 || !m.historyOlderLoading {
		t.Fatal("stale older response applied")
	}
	page.gen = 3
	m.applyOlderHistory(page)
	if len(m.timeline.Entries) != 25 || m.timeline.Entries[0].Text != "older" || m.historyStart.Seq != 24 || m.historyOlderLoading {
		t.Fatal("older history not inserted")
	}
	expected := len(m.vpLines) - oldLines
	if m.vp.YOffset != expected {
		t.Fatalf("scroll jumped: got %d expected %d", m.vp.YOffset, expected)
	}
}

func TestTranscriptLRUAndLiveBound(t *testing.T) {
	m := historyTestModel(t)
	for i := 0; i < historyCacheCount+5; i++ {
		key := fmt.Sprintf("agent-%d", i)
		m.switchTranscript(key)
		m.applyHistoryPage(BridgeMsg{Items: []json.RawMessage{message(i, "cached")}})
	}
	if len(m.transcriptCache) > historyCacheCount {
		t.Fatal("unbounded inactive cache")
	}
	if _, ok := m.transcriptCache["agent-0"]; ok {
		t.Fatal("least-recent transcript not evicted")
	}
	tl := NewTimeline()
	for i := 1; i <= historyViewEntries+10; i++ {
		tl.ApplyPosition(message(i, "data"), timelinePosition{uint64(i), uint64(i)})
	}
	removed := tl.trimHead(historyViewEntries, historyViewBytes)
	if len(removed) != 10 || len(tl.Entries) != historyViewEntries || tl.Entries[0].sourceStart != 11 {
		t.Fatal("unbounded live transcript or wrong retained start")
	}
	if text := appendLiveText(strings.Repeat("a", maxLiveText-1), "🙂abcdef"); !strings.HasSuffix(text, liveTruncation) || len(text) > maxLiveText+len(liveTruncation) {
		t.Fatal("text limit did not respect UTF-8 boundary")
	}
}

func TestPrependMergesExistingLongRunningToolWithoutDuplicate(t *testing.T) {
	old := NewTimeline()
	current := NewTimeline()
	tool := func(status string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"type":"tool_call","callId":"same","name":"run","status":"%s"}`, status))
	}
	old.ApplyPosition(tool("running"), timelinePosition{1, 1})
	old.ApplyPosition(message(2, "before"), timelinePosition{2, 2})
	current.ApplyPosition(message(25, "later"), timelinePosition{25, 25})
	current.ApplyPosition(tool("completed"), timelinePosition{26, 26})
	current.prepend(old)
	if len(current.Entries) != 3 || current.Entries[0].Tool.Status != "completed" || current.Entries[0].sourceStart != 1 || current.Entries[0].sourceEnd != 26 {
		t.Fatal("older page duplicated or rewound a long running tool")
	}
}
