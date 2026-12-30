package main

import (
	"github.com/stencil-hq/tern/sdk/go/tern"
	"strings"
	"testing"
)

func tspTestCaps() tern.Caps {
	return tern.Caps{Kinds: []string{"row", "col", "text", "button", "scroll", "editor", "message", "md", "tool", "diff", "code", "overlay", "attachment"}}
}
func tspFind(el tern.Element, kind string) []tern.Node {
	if el == nil {
		return nil
	}
	n := el.Node()
	var out []tern.Node
	if n.Kind == kind {
		out = append(out, n)
	}
	for _, c := range n.Children {
		out = append(out, tspFind(c, kind)...)
	}
	return out
}
func TestTSPNativeMarkdownNoExecutionOrImageFetch(t *testing.T) {
	s := "![img](https://outside.example/a.png) [bad](javascript:alert(1))\n[ref]: file:///secret\n```mermaid\nflowchart TD\nA --> B\n```\n\x1b]8;;evil\x1b\\link"
	n := tspMD(tspTestCaps(), "text", s, linkContext{}, false).Node()
	got := n.Props["text"].(string)
	if n.Props["run"] != false || strings.Contains(got, "![") || strings.Contains(got, "[bad](javascript:") || strings.Contains(got, "\x1b") || !strings.Contains(got, "```mermaid\nflowchart TD\nA --> B\n```") {
		t.Fatalf("unsafe markdown: %#v", n)
	}
}
func TestTSPNativeToolAndMemo(t *testing.T) {
	cap := tspTestCaps()
	e := &Entry{Kind: "tool", Tool: &ToolEntry{Name: "edit", Status: "failed", Detail: ToolDetail{FilePath: "foo.go", UnifiedDiff: "@@ -1 +1 @@\n-a\n+b"}}}
	a := tspEntry(cap, e, "one", linkContext{}, false)
	b := tspEntry(cap, e, "one", linkContext{}, false)
	if a != b {
		t.Fatal("no memo reuse")
	}
	n := a.Node()
	if n.Kind != "tool" || n.Props["status"] != "error" || len(tspFind(a, "diff")) != 1 || len(tspFind(a, "text")) != 0 {
		t.Fatalf("unexpected native node %#v", n)
	}
	if n.Props["targetKind"] != "text" {
		t.Fatal("remote path must not be a local file target")
	}
	e.rev++
	if tspEntry(cap, e, "one", linkContext{}, false) == a {
		t.Fatal("memo reused stale revision")
	}
}
func TestTSPNativeViewAndStaleAction(t *testing.T) {
	m := NewModel(BridgeConfig{HostLabel: "fixture"})
	m.width = 120
	m.height = 45
	m.timeline.Entries = []*Entry{{Kind: "assistant", Text: "Native Markdown"}, {Kind: "reasoning", Text: "Reasoning"}}
	v := tspView(m, tspTestCaps())
	if len(tspFind(v.Main, "md")) != 2 || len(tspFind(v.Main, "tool")) != 1 || len(tspFind(v.Dock, "editor")) != 1 {
		t.Fatal("missing semantic nodes")
	}
	for _, n := range tspFind(v.Dock, "button") {
		if n.Props["key"] == "send" {
			p := n.Props["actions"].(map[string]any)
			if !strings.HasPrefix(p["click"].(string), "paseo-send=") {
				t.Fatal("wrong native action")
			}
		}
	}
	m.input.SetValue("draft")
	next, cmd, handled := tspViewEvent(m, &tern.Action{Act: "paseo-send", Value: tspID("different-agent")})
	if !handled || cmd != nil || next.input.Value() != "draft" {
		t.Fatal("stale action affected current draft")
	}
}

func TestTSPRejectsActionFromEarlierVisit(t *testing.T) {
	m := NewModel(BridgeConfig{HostLabel: "fixture"})
	m.selectedID = "A"
	m.watchGen = 1
	stale := tspID(tspChatToken(m))
	m.watchGen = 3 // same agent after A→B→A, not the same composer generation
	m.input.SetValue("keep draft")
	next, cmd, handled := tspViewEvent(m, &tern.Action{Act: "paseo-send", Value: stale})
	if !handled || cmd != nil || next.input.Value() != "keep draft" {
		t.Fatal("earlier generation mutation reached current chat")
	}
}
