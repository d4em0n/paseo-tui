package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// A controlled NDJSON bridge transport: execute the real Bridge.Call and
// Model watch command, then control precisely when the daemon responds.
type subFakeWire struct{ requests chan map[string]any }

func (w *subFakeWire) Write(p []byte) (int, error) {
	var req map[string]any
	if err := json.Unmarshal(p, &req); err != nil {
		return 0, err
	}
	w.requests <- req
	return len(p), nil
}
func (*subFakeWire) Close() error { return nil }

type subFakeBridge struct {
	br   *Bridge
	wire *subFakeWire
}

func newSubFakeBridge() subFakeBridge {
	w := &subFakeWire{make(chan map[string]any, 32)}
	return subFakeBridge{&Bridge{stdin: w, pending: map[int]chan bridgeRes{}, Events: make(chan BridgeMsg, 32)}, w}
}
func (f subFakeBridge) resolve(req map[string]any, data any) {
	raw, _ := json.Marshal(data)
	id := int(req["id"].(float64))
	f.br.mu.Lock()
	ch := f.br.pending[id]
	delete(f.br.pending, id)
	f.br.mu.Unlock()
	ch <- bridgeRes{data: raw}
}
func (f subFakeBridge) execute(t *testing.T, cmd tea.Cmd) (map[string]any, <-chan tea.Msg) {
	t.Helper()
	done := make(chan tea.Msg, 4)
	batchStarted := make(chan struct{}, 1)
	if cmd == nil {
		t.Fatal("snapshot command missing")
	}
	go func() {
		msg := cmd()
		if batch, ok := msg.(tea.BatchMsg); ok {
			batchStarted <- struct{}{}
			for _, c := range batch {
				go func(c tea.Cmd) { done <- c() }(c)
			}
		} else {
			done <- msg
		}
	}()
	// If this was a watch batch, consume its unwatch request as well as
	// the snapshot request in either arrival order. Do not leave a pending
	// fake Call until its timeout or leak it into the next fixture.
	timeout := time.After(2 * time.Second)
	var snapshot map[string]any
	batch, unwatched := false, false
	for {
		select {
		case <-batchStarted:
			batch = true
		case req := <-f.wire.requests:
			if req["op"] == "subagentTimeline" {
				snapshot = req
				select {
				case <-batchStarted:
					batch = true
				default:
				}
			} else if req["op"] == "unwatch" {
				f.resolve(req, map[string]any{})
				unwatched = true
			} else {
				t.Fatalf("unexpected bridge op: %v", req)
			}
		case <-timeout:
			t.Fatal("subagent snapshot request not issued")
		}
		if snapshot != nil && (!batch || unwatched) {
			return snapshot, done
		}
	}
}

func (f subFakeBridge) snapshot(t *testing.T, req map[string]any, done <-chan tea.Msg, data any) tea.Msg {
	t.Helper()
	f.resolve(req, data)
	timeout := time.After(2 * time.Second)
	for {
		select {
		case req := <-f.wire.requests:
			if req["op"] != "unwatch" {
				t.Fatalf("unexpected bridge op: %v", req)
			}
			f.resolve(req, map[string]any{})
		case msg := <-done:
			if msg != nil {
				return msg
			}
		case <-timeout:
			t.Fatal("snapshot did not resolve")
		}
	}
}
func childRow(seq uint64, text string) map[string]any {
	// Distinct chunks can share a messageId and identical content.
	return map[string]any{"seq": seq, "item": map[string]any{"type": "assistant_message", "messageId": "child-reply", "text": text}}
}
func childPage(epoch string, end uint64, rows ...map[string]any) map[string]any {
	return map[string]any{"epoch": epoch, "endCursor": map[string]any{"epoch": epoch, "seq": end}, "rows": rows}
}
func childLive(m *Model, id, epoch string, seq uint64, text string) tea.Cmd {
	row := childRow(seq, text)
	payload, _ := json.Marshal(map[string]any{"kind": "timeline", "parentAgentId": "agent-a", "subagentId": id, "epoch": epoch, "seq": seq, "item": row["item"]})
	return m.handleBridge(BridgeMsg{Type: "subagent_update", Payload: payload})
}
func childText(m Model) string {
	var text strings.Builder
	for _, entry := range m.timeline.Entries {
		text.WriteString(entry.Text)
	}
	return text.String()
}
func applySubTestMessage(m *Model, msg tea.Msg) tea.Cmd {
	n, cmd := m.update(msg)
	*m = n.(Model)
	return cmd
}

func TestProviderChildDelayedSnapshotKeepsLiveWithoutDuplicate(t *testing.T) {
	m := tspTabTestModel(t)
	f := newSubFakeBridge()
	m.br = f.br
	ref := subRef{"agent-a", "research"}
	req, done := f.execute(t, m.openSubTab(tabItem{sub: &ref}))
	// Both events arrive before the older server snapshot completes.
	childLive(&m, "research", "epoch-1", 2, "[overlap]")
	childLive(&m, "research", "epoch-1", 3, "[live-new]")
	msg := f.snapshot(t, req, done, childPage("epoch-1", 2, childRow(1, "[old]"), childRow(2, "[overlap]")))
	applySubTestMessage(&m, msg)
	if got := childText(m); got != "[old][overlap][live-new]" {
		t.Fatalf("delayed snapshot lost or duplicated child output: %q", got)
	}
	// A repeated packet from the observation is not a new chunk.
	childLive(&m, "research", "epoch-1", 3, "[live-new]")
	// Equal-content chunks with different sequences remain distinct.
	childLive(&m, "research", "epoch-1", 4, "[repeat]")
	childLive(&m, "research", "epoch-1", 5, "[repeat]")
	if got := childText(m); got != "[old][overlap][live-new][repeat][repeat]" {
		t.Fatalf("sequence dedup lost or duplicated a legitimate chunk: %q", got)
	}
}

func TestProviderChildSnapshotRejectsStaleWatchAndWrongChild(t *testing.T) {
	m := tspTabTestModel(t)
	f := newSubFakeBridge()
	m.br = f.br
	ref := subRef{"agent-a", "research"}
	oldReq, oldDone := f.execute(t, m.openSubTab(tabItem{sub: &ref}))
	childLive(&m, "research", "epoch-1", 2, "[old-buffer]")
	// Switch to a sibling chat in the same workspace and back, before the
	// old child snapshot returns. Only the new watch may install history.
	m.selectTab("agent-b")
	newReq, newDone := f.execute(t, m.openSubTab(tabItem{sub: &ref}))
	childLive(&m, "review", "epoch-1", 4, "[wrong-child]")
	childLive(&m, "research", "epoch-1", 3, "[new-live]")
	stale := f.snapshot(t, oldReq, oldDone, childPage("epoch-1", 2, childRow(1, "[stale]"), childRow(2, "[old-buffer]")))
	applySubTestMessage(&m, stale)
	if got := childText(m); got != "" {
		t.Fatalf("stale response installed: %q", got)
	}
	msg := f.snapshot(t, newReq, newDone, childPage("epoch-1", 2, childRow(1, "[fresh]"), childRow(2, "[base]")))
	applySubTestMessage(&m, msg)
	if got := childText(m); got != "[fresh][base][new-live]" {
		t.Fatalf("current watch corrupted: %q", got)
	}
	// Reopening the child restores cached projected content while its new
	// snapshot is pending, then replaces it without duplicated chunks.
	m.selectTab("agent-b")
	nextReq, nextDone := f.execute(t, m.openSubTab(tabItem{sub: &ref}))
	if got := childText(m); got != "[fresh][base][new-live]" {
		t.Fatalf("child cache lost: %q", got)
	}
	childLive(&m, "research", "epoch-1", 3, "[new-live]")
	applySubTestMessage(&m, f.snapshot(t, nextReq, nextDone, childPage("epoch-1", 3, childRow(1, "[fresh]"), childRow(2, "[base]"), childRow(3, "[new-live]"))))
	if got := childText(m); got != "[fresh][base][new-live]" {
		t.Fatalf("cache replay duplicated: %q", got)
	}
}

func TestProviderChildProjectionAndEpochReset(t *testing.T) {
	m := tspTabTestModel(t)
	f := newSubFakeBridge()
	m.br = f.br
	ref := subRef{"agent-a", "research"}
	req, done := f.execute(t, m.openSubTab(tabItem{sub: &ref}))
	childLive(&m, "research", "old", 2, "[overlap]")
	childLive(&m, "research", "old", 3, "[overlap-2]")
	childLive(&m, "research", "old", 4, "[live]")
	// A projected row represents canonical sequences 1..3.
	row := childRow(1, "[old][overlap][overlap-2]")
	row["seqStart"], row["seqEnd"] = 1, 3
	applySubTestMessage(&m, f.snapshot(t, req, done, childPage("old", 3, row)))
	if got := childText(m); got != "[old][overlap][overlap-2][live]" {
		t.Fatalf("projected span duplicated: %q", got)
	}
	// A live event from another epoch requires a new snapshot, never an
	// append into the old generation. Simulate a stale response, too.
	cmd := childLive(&m, "research", "new", 1, "[reset]")
	resetReq, resetDone := f.execute(t, cmd)
	childLive(&m, "research", "new", 2, "[after-reset]")
	retry := applySubTestMessage(&m, f.snapshot(t, resetReq, resetDone, childPage("old", 4, childRow(4, "[old-tail]"))))
	if got := childText(m); !strings.Contains(got, "[old]") || strings.Contains(got, "[reset]") {
		t.Fatalf("mixed epochs: %q", got)
	}
	freshReq, freshDone := f.execute(t, retry)
	childLive(&m, "research", "new", 3, "[live-new]")
	applySubTestMessage(&m, f.snapshot(t, freshReq, freshDone, childPage("new", 2, childRow(1, "[reset]"), childRow(2, "[after-reset]"))))
	if got := childText(m); got != "[reset][after-reset][live-new]" {
		t.Fatalf("epoch reset corrupted transcript: %q", got)
	}
	// A unique older live sequence arriving after a later one is recovered
	// by the persisted projection instead of discarded or appended out of order.
	childLive(&m, "research", "new", 5, "[fifth]")
	reorder := childLive(&m, "research", "new", 4, "[fourth]")
	reorderReq, reorderDone := f.execute(t, reorder)
	applySubTestMessage(&m, f.snapshot(t, reorderReq, reorderDone, childPage("new", 5, childRow(1, "[reset]"), childRow(2, "[after-reset]"), childRow(3, "[live-new]"), childRow(4, "[fourth]"), childRow(5, "[fifth]"))))
	if got := childText(m); got != "[reset][after-reset][live-new][fourth][fifth]" {
		t.Fatalf("late ordered chunk lost: %q", got)
	}
}

func TestProviderChildPendingBufferBoundAndFetchFailure(t *testing.T) {
	m := tspTabTestModel(t)
	f := newSubFakeBridge()
	m.br = f.br
	ref := subRef{"agent-a", "research"}
	req, done := f.execute(t, m.openSubTab(tabItem{sub: &ref}))
	for i := 0; i <= maxSubPendingRows; i++ {
		childLive(&m, "research", "epoch", uint64(i+1), "x")
	}
	if !m.subSync.overflow || len(m.subSync.buffer) > maxSubPendingRows || m.subSync.bytes > maxSubPendingBytes {
		t.Fatal("live buffer exceeded cap")
	}
	retry := applySubTestMessage(&m, f.snapshot(t, req, done, childPage("epoch", 1, childRow(1, "[old]"))))
	if retry == nil {
		t.Fatal("overflow silently discarded live items")
	}
	fresh, finished := f.execute(t, retry)
	applySubTestMessage(&m, f.snapshot(t, fresh, finished, childPage("epoch", uint64(maxSubPendingRows+1), childRow(uint64(maxSubPendingRows+1), "[recovered]"))))
	if got := childText(m); got != "[recovered]" {
		t.Fatalf("overflow refresh failed: %q", got)
	}
	// A fetch may fail while events are in flight. Preserve coherent new
	// live content from the same epoch in the restored cache.
	m.selectTab("agent-b")
	req, done = f.execute(t, m.openSubTab(tabItem{sub: &ref}))
	childLive(&m, "research", "epoch", uint64(maxSubPendingRows+2), "[kept-on-error]")
	applySubTestMessage(&m, f.snapshot(t, req, done, map[string]any{"error": "temporary failure"}))
	if got := childText(m); got != "[recovered][kept-on-error]" {
		t.Fatalf("fetch error lost safe live output: %q", got)
	}
	if m.historyRefreshing {
		t.Fatal("failed snapshot left loading")
	}
}
