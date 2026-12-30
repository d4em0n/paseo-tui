package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	tea "github.com/charmbracelet/bubbletea"
	"io"
	"strings"
	"testing"
)

func TestSendReceiptAndDraftRecovery(t *testing.T) {
	m := historyTestModel(t)
	m.selectedID = "agent-a"
	result, _ := m.Update(sendDoneMsg{agentID: "agent-a", queued: true})
	if got := result.(Model).status; !strings.Contains(got, "Queued") {
		t.Fatalf("status = %q", got)
	}
	result, _ = m.Update(sendDoneMsg{agentID: "agent-a", text: "keep my message", images: []string{"image.png"}, err: fmt.Errorf("Not sent: host lacks queue")})
	restored := result.(Model)
	if restored.input.Value() != "keep my message" || len(restored.attachments) != 1 {
		t.Fatal("definitely unsent draft not restored")
	}
	m.input.SetValue("new draft")
	result, _ = m.Update(sendDoneMsg{agentID: "agent-a", text: "previous", err: fmt.Errorf("Not sent: unavailable")})
	if got := result.(Model).input.Value(); got != "new draft" {
		t.Fatalf("overwrote draft: %q", got)
	}
	m.input.Reset()
	result, _ = m.Update(sendDoneMsg{agentID: "different", text: "other chat", err: fmt.Errorf("Not sent: unavailable")})
	if got := result.(Model).input.Value(); got != "" {
		t.Fatalf("cross-chat draft replay: %q", got)
	}
	result, _ = m.Update(sendDoneMsg{agentID: "agent-a", text: "unknown dispatch", err: fmt.Errorf("transport closed")})
	if got := result.(Model).input.Value(); got != "" {
		t.Fatalf("uncertain send replay: %q", got)
	}
}

func TestComposerSendsSteerOrExplicitQueue(t *testing.T) {
	for _, tc := range []struct {
		key   tea.KeyType
		queue bool
	}{{tea.KeyEnter, false}, {tea.KeyCtrlG, true}} {
		m := historyTestModel(t)
		m.selectedID = "agent-a"
		m.agents = []Agent{{ID: "agent-a", Status: "running", Snap: Snapshot{Provider: "codex"}}}
		m.loaded, m.connected, m.focus, m.startupDone = true, true, focusInput, true
		m.input.Focus()
		m.input.SetValue("follow-up")
		r, w := io.Pipe()
		b := &Bridge{stdin: w, pending: map[int]chan bridgeRes{}}
		m.br = b
		requests := make(chan map[string]any, 1)
		go func() {
			scanner := bufio.NewScanner(r)
			if !scanner.Scan() {
				return
			}
			var req map[string]any
			if json.Unmarshal(scanner.Bytes(), &req) != nil {
				return
			}
			requests <- req
			id := int(req["id"].(float64))
			b.mu.Lock()
			ch := b.pending[id]
			delete(b.pending, id)
			b.mu.Unlock()
			data := json.RawMessage(`{}`)
			if tc.queue {
				data = json.RawMessage(`{"deliveryStatus":"queued"}`)
			}
			ch <- bridgeRes{data: data}
		}()
		_, cmd := m.handleKey(tea.KeyMsg{Type: tc.key})
		if cmd == nil {
			r.Close()
			w.Close()
			t.Fatal("composer did not send")
		}
		msg := cmd().(sendDoneMsg)
		req := <-requests
		r.Close()
		w.Close()
		if req["op"] != "send" || req["agentId"] != "agent-a" || req["text"] != "follow-up" {
			t.Fatalf("wrong request: %#v", req)
		}
		if tc.queue && (req["behavior"] != "queue" || !msg.queued) {
			t.Fatalf("queue action: %#v %#v", req, msg)
		}
		if !tc.queue && (req["behavior"] != nil || msg.queued) {
			t.Fatalf("normal action: %#v %#v", req, msg)
		}
	}
}
