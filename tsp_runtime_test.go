package main

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/png"
	"os"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stencil-hq/tern/sdk/go/tern"
)

func tspTestModel(t *testing.T) Model {
	m := historyTestModel(t)
	m.selectedID = "agent-a"
	m.agents = []Agent{{ID: "agent-a", Status: "idle"}}
	m.watchGen = 7
	m.focus = focusInput
	m.input.Focus()
	return m
}
func TestTSPNativeCursorUTF16(t *testing.T) {
	m := tspTestModel(t)
	original := "first 😀 row\nsecond Ω 😀 row\nthird"
	for i := 0; i <= tspUTF16Len(original); i++ {
		if _, ok := tspUTF16Byte(original, i); !ok {
			continue
		}
		if !tspSetDraft(&m, original, i) {
			t.Fatalf("set cursor %d failed", i)
		}
		if got := tspComposerCursor(m); got != i {
			t.Fatalf("cursor %d, want %d", got, i)
		}
	}
}
func TestTSPEditRejectsStaleOrSplitUTF16(t *testing.T) {
	m := tspTestModel(t)
	m.input.SetValue("a😀b")
	id := tspComposerID(m)
	for _, e := range []*tern.Edit{
		{ID: id, Len: 4, From: 2, To: 3, Text: "X", Cursor: 3},
		{ID: id, Len: 99, From: 1, To: 3, Text: "X", Cursor: 2},
		{ID: id, Len: 4, From: 1, To: 3, Text: "X", Cursor: 99},
		{ID: "dock.composer-6", Len: 4, From: 1, To: 3, Text: "X", Cursor: 2},
	} {
		n, _ := tspEdit(m, e)
		if n.input.Value() != "a😀b" {
			t.Fatal("rejected edit mutated draft")
		}
	}
	m, _ = tspEdit(m, &tern.Edit{ID: id, Len: 4, From: 1, To: 3, Text: "Ω", Cursor: 2})
	if m.input.Value() != "aΩb" || tspComposerCursor(m) != 2 {
		t.Fatalf("got %q cursor %d", m.input.Value(), tspComposerCursor(m))
	}
	m.watchGen++
	m, _ = tspEdit(m, &tern.Edit{ID: id, Len: 3, From: 0, To: 3, Text: "stale", Cursor: 5})
	if m.input.Value() != "aΩb" {
		t.Fatal("prior generation edited draft")
	}
}
func TestTSPNativeKeyMapping(t *testing.T) {
	for _, tc := range []struct {
		k    tern.Key
		want string
	}{
		{tern.Key{Name: "c", Ctrl: true}, "ctrl+c"},
		{tern.Key{Name: "tab", Shift: true}, "shift+tab"},
		{tern.Key{Name: "enter", Shift: true}, "alt+enter"},
		{tern.Key{Name: "pageup"}, "pgup"},
		{tern.Key{Name: "page_up"}, "pgup"},
		{tern.Key{Name: "page_down"}, "pgdown"},
		{tern.Key{Name: "q", Text: "Q", Shift: true}, "Q"},
		{tern.Key{Name: "space", Text: " "}, " "},
	} {
		k, ok := tspTeaKey(tc.k)
		if !ok || k.String() != tc.want {
			t.Errorf("%v mapped %v", tc.k, k.String())
		}
	}
	k, ok := tspTeaKey(tern.Key{Name: "paste", Text: "a\n😀"})
	if !ok || !k.Paste || k.Type != tea.KeyRunes || string(k.Runes) != "a\n😀" {
		t.Fatal("bad paste")
	}
}
func TestTSPPasteRequiresUserTokenAndGeneration(t *testing.T) {
	m := tspTestModel(t)
	var p tspPasteState
	var out bytes.Buffer
	packet := func(s string) { m, _ = p.packet(m, tern.Clipboard(s), &out) }
	packet("status=DATA:mime=Lg==;" + base64.StdEncoding.EncodeToString([]byte("text/plain")))
	if out.Len() != 0 {
		t.Fatal("unsolicited clipboard read")
	}
	packet("status=DATA:mime=Lg==:pw=token_abc;" + base64.StdEncoding.EncodeToString([]byte("text/plain")))
	if p.id == "" || !strings.Contains(out.String(), "type=read:id="+p.id) {
		t.Fatal("valid user paste request not issued")
	}
	id := p.id
	m.watchGen++
	packet("status=DATA:id=" + id + ":mime=dGV4dC9wbGFpbg==;" + base64.StdEncoding.EncodeToString([]byte("cross chat")))
	packet("status=DONE:id=" + id + ";")
	if m.input.Value() != "" || p.id != "" {
		t.Fatal("stale clipboard changed new chat")
	}
}

func TestTSPSendDoesNotRehydrateClearedDraft(t *testing.T) {
	m := tspTestModel(t)
	m.connected = true
	m.br = &Bridge{}
	m.input.SetValue("send once")
	e := &tern.Send{ID: tspComposerID(m), Text: "send once"}
	next, cmd := tspSend(m, e)
	if cmd == nil || next.input.Value() != "" {
		t.Fatal("accepted submit did not clear/send")
	}
	next, cmd = tspSend(next, e)
	if cmd != nil || next.input.Value() != "" {
		t.Fatal("duplicated submit resurrected a cleared draft")
	}
}

func TestTSPHostLabelRedactsPairingSecret(t *testing.T) {
	if got := tspHostLabel("https://user:password@example.test:443/pair?token=abc#x"); got != "example.test:443" {
		t.Fatalf("host label leaked: %q", got)
	}
}

func TestTSPPasteControlPacketsWithoutSeparator(t *testing.T) {
	m := tspTestModel(t)
	var p tspPasteState
	var out bytes.Buffer
	packet := func(s string) { m, _ = p.packet(m, tern.Clipboard(s), &out) }
	packet("type=read:status=OK")
	packet("type=read:status=DATA:mime=Lg==:pw=token_abc;" + base64.StdEncoding.EncodeToString([]byte("text/plain")))
	id := p.id
	if id == "" {
		t.Fatal("missing request")
	}
	packet("type=read:status=DONE")
	packet("type=read:status=OK:id=" + id)
	packet("type=read:status=DATA:id=" + id + ":mime=dGV4dC9wbGFpbg==;" + base64.StdEncoding.EncodeToString([]byte("pasted text")))
	packet("type=read:status=DONE:id=" + id)
	if m.input.Value() != "pasted text" {
		t.Fatalf("paste missing: %q", m.input.Value())
	}
}

func TestTSPSelectionFallbackPreservesUntilReplacement(t *testing.T) {
	m := tspTestModel(t)
	m.input.SetValue("original 😀")
	var s tspSelection
	if !s.start(&m, tern.Key{Name: "a", Ctrl: true}) || m.input.Value() != "original 😀" {
		t.Fatal("select-all erased draft")
	}
	if !s.active(m) {
		t.Fatal("not selected")
	}
	k := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("X")}
	if s.apply(&m, k) {
		t.Fatal("replacement key should pass through")
	}
	m, _ = tspKey(m, k)
	if m.input.Value() != "X" {
		t.Fatalf("replacement: %q", m.input.Value())
	}
	s.start(&m, tern.Key{Name: "a", Meta: true})
	m.watchGen++
	if s.apply(&m, k) || m.input.Value() != "X" {
		t.Fatal("stale selection erased another chat")
	}
}

func TestTSPPasteImageBytesAndThumbnail(t *testing.T) {
	m := tspTestModel(t)
	dir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", dir)
	t.Setenv("LOCALAPPDATA", dir)
	var pngBytes bytes.Buffer
	if err := png.Encode(&pngBytes, image.NewRGBA(image.Rect(0, 0, 250, 150))); err != nil {
		t.Fatal(err)
	}
	var p tspPasteState
	var out bytes.Buffer
	packet := func(s string) { m, _ = p.packet(m, tern.Clipboard(s), &out) }
	packet("type=read:status=DATA:mime=Lg==:pw=token_abc;" + base64.StdEncoding.EncodeToString([]byte("image/png text/plain")))
	id := p.id
	packet("type=read:status=OK:id=" + id)
	packet("type=read:status=DATA:id=" + id + ":mime=aW1hZ2UvcG5n;" + base64.StdEncoding.EncodeToString(pngBytes.Bytes()))
	packet("type=read:status=DONE:id=" + id)
	if len(m.attachments) != 1 {
		t.Fatalf("image not attached: %v", m.attachments)
	}
	got, err := os.ReadFile(m.attachments[0])
	if err != nil || !bytes.Equal(got, pngBytes.Bytes()) {
		t.Fatal("image bytes changed")
	}
	thumb := tspThumbnail(m.attachments[0])
	config, err := png.DecodeConfig(bytes.NewReader(thumb))
	if err != nil || config.Width != 200 || config.Height != 120 {
		t.Fatalf("invalid thumb: %v %v", config, err)
	}
}

func TestTSPInlineNodeIdentityGeneration(t *testing.T) {
	m := tspTestModel(t)
	m.timeline.Entries = []*Entry{{Kind: "assistant", Text: "a", sourceStart: 1, sourceEnd: 2}}
	first := tspLastChatNode(m)
	m.watchGen++
	if first == tspLastChatNode(m) || first == "" {
		t.Fatal("native history keys crossed chat generations")
	}
}

func TestTSPProgramStateProtectsDraftAndMutations(t *testing.T) {
	m := tspTestModel(t)
	m.connected = true
	if got := tspProgramState(m); got != "idle" {
		t.Fatalf("idle state = %q", got)
	}
	m.input.SetValue("unsent")
	if got := tspProgramState(m); got != "working" {
		t.Fatalf("unsent draft state = %q", got)
	}
	m.input.SetValue("")
	m.attachments = []string{"/tmp/fixture.png"}
	if got := tspProgramState(m); got != "working" {
		t.Fatalf("attachment state = %q", got)
	}
}
