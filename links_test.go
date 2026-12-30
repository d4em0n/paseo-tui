package main

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

var osc8Pattern = regexp.MustCompile("\x1b]8;;([^\x1b]*)\x1b\\\\")

func hyperlinks(t *testing.T, output string) []string {
	t.Helper()
	var all []string
	for _, line := range strings.Split(output, "\n") {
		open := false
		for _, m := range osc8Pattern.FindAllStringSubmatch(line, -1) {
			if m[1] == "" {
				if !open {
					t.Fatalf("unexpected close in %q", line)
				}
				open = false
			} else {
				if open {
					t.Fatalf("nested hyperlink in %q", line)
				}
				open = true
				all = append(all, m[1])
			}
		}
		if open {
			t.Fatalf("unterminated hyperlink in %q", line)
		}
	}
	return all
}
func wantFileURL(p string) string {
	p = filepath.ToSlash(p)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}
func hasHref(t *testing.T, output, want string) {
	t.Helper()
	for _, h := range hyperlinks(t, output) {
		if h == want {
			return
		}
	}
	t.Fatalf("link %q missing in %q (links %q)", want, output, hyperlinks(t, output))
}

func TestNativeLinkTargets(t *testing.T) {
	c := linkContext{cwd: t.TempDir(), files: true}
	if err := os.WriteFile(filepath.Join(c.cwd, "my file.go"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ input, path string }{
		{"src/hello.go:42:9", "src/hello.go"},
		{"src/日本語 space.go", "src/日本語 space.go"},
		{"my file.go", "my file.go"},
		{"src/a#L42", "src/a"},
		{"src/a?#% b.go", "src/a?#% b.go"},
	} {
		want := wantFileURL(filepath.Join(c.cwd, filepath.FromSlash(tc.path)))
		if got := c.href(tc.input, true); got != want {
			t.Errorf("%q got %q, want %q", tc.input, got, want)
		}
	}
	for _, input := range []string{"javascript:alert(1)", "command://run", "ftp://host/file", "file://another-host/etc/passwd", "file:///tmp/%0aevil", "https://example.com/%1b]52", "https://example.com/foo\nbar", "https://user:pass@example.com/", "//remote/share", "\x1b]8;;file:///bogus", ""} {
		if got := c.href(input, true); got != "" {
			t.Errorf("unsafe %q produced %q", input, got)
		}
	}
	if got := webHref("https://example.com/a b?q=a b"); got != "https://example.com/a%20b?q=a%20b" {
		t.Fatalf("bad URL: %q", got)
	}
	for _, s := range []string{"unix:///tmp/paseo.sock", "127.0.0.1:6767", "tcp://127.0.0.1:6767", "[::1]:6767", "localhost:6767", "6767"} {
		if !sameHostEndpoint(s, false) {
			t.Errorf("local endpoint denied %s", s)
		}
	}
	for _, s := range []string{"ssh://localhost:22", "relay://localhost", "192.0.2.1:6767", "https://localhost:6767", "wss://example.com:6767", "0.0.0.0:6767"} {
		if sameHostEndpoint(s, false) {
			t.Errorf("remote endpoint accepted %s", s)
		}
	}
	host, err := os.Hostname()
	if err == nil && !daemonFileLinks("tcp://127.0.0.1:6767", host, false) {
		t.Fatal("same-host handshake rejected")
	}
	if daemonFileLinks("tcp://127.0.0.1:6767", "another-host", false) || daemonFileLinks("tcp://127.0.0.1:6767", "", false) {
		t.Fatal("possible tunnel treated as local")
	}
	c.files = false
	if c.href("src/file.go", true) != "" || c.href("file:///tmp/foo", true) != "" {
		t.Fatal("remote path was linked")
	}
	if c.href("https://example.com/a", true) == "" {
		t.Fatal("remote web link disabled")
	}
}

func TestMarkdownAndToolLinksPreserveRendering(t *testing.T) {
	r := NewRenderer(true)
	r.SetWidth(80)
	c := linkContext{cwd: t.TempDir(), files: true}
	r.links = c
	path := "src/日本語 space.go"
	e := &Entry{Kind: "assistant", Text: "Read [the file](<src/日本語%20space.go:17>) and [documentation](https://example.com/a(b)). See `src/main.go:42:2`."}
	plain := r.renderEntry(e)
	out := r.entry(e)
	hasHref(t, out, wantFileURL(filepath.Join(c.cwd, filepath.FromSlash(path))))
	hasHref(t, out, "https://example.com/a(b)")
	hasHref(t, out, wantFileURL(filepath.Join(c.cwd, "src", "main.go")))
	if ansi.Strip(plain) != ansi.Strip(out) {
		t.Fatalf("display changed\n%q\n%q", plain, out)
	}
	if !strings.Contains(out, osc8Open("https://example.com/a(b)")) {
		t.Fatal("missing native web OSC8")
	}
	// Switching to a different chat cannot reuse a stale working directory.
	r.links.cwd = t.TempDir()
	out = r.entry(e)
	hasHref(t, out, wantFileURL(filepath.Join(r.links.cwd, "src", "main.go")))
	if strings.Contains(out, wantFileURL(filepath.Join(c.cwd, "src", "main.go"))) {
		t.Fatal("old cwd retained")
	}
	r.links = linkContext{cwd: c.cwd, files: false}
	out = r.entry(e)
	if strings.Contains(out, "\x1b]8;;file:") {
		t.Fatal("remote link was generated")
	}
	hasHref(t, out, "https://example.com/a(b)")

	r.links = c
	r.SetWidth(35)
	tool := &Entry{Kind: "tool", Tool: &ToolEntry{Status: "completed", Name: "Read", Detail: ToolDetail{Type: "read", FilePath: "src/long long long long filename.go:47:2"}}}
	out = r.entry(tool)
	hasHref(t, out, wantFileURL(filepath.Join(c.cwd, "src", "long long long long filename.go")))
	if ansi.StringWidth(out) > 35 {
		t.Fatalf("linked tool heading overflow %q", out)
	}
}

func TestWrappedLinksAndSelection(t *testing.T) {
	r := NewRenderer(true)
	r.SetWidth(24)
	r.links = linkContext{cwd: t.TempDir(), files: true}
	path := "src/long-long-long-long-long-long-long-filename.go"
	e := &Entry{Kind: "assistant", Text: "See `" + path + "` and https://example.com/long-long-long-long-long-long"}
	out := r.entry(e)
	want := wantFileURL(filepath.Join(r.links.cwd, filepath.FromSlash(path)))
	hasHref(t, out, want)
	hasHref(t, out, "https://example.com/long-long-long-long-long-long")
	if ansi.Strip(r.renderEntry(e)) != ansi.Strip(out) {
		t.Fatal("wrapped label changed")
	}
	for _, line := range strings.Split(out, "\n") {
		if ansi.StringWidth(line) > 24 {
			t.Fatalf("line width %d exceeds viewport: %q", ansi.StringWidth(line), line)
		}
	}

	m := historyTestModel(t)
	line := osc8Open("https://example.com") + "example" + osc8Close
	m.vp.SetContent(line)
	m.vpLines = []string{line}
	m.sel = selection{active: true, anchor: textPos{0, 0}, head: textPos{0, 6}}
	if got := m.selectedText(); got != "example" {
		t.Fatalf("clipboard contains hyperlink codes: %q", got)
	}
	// The actual viewport (including Lip Gloss wrapping) preserves links.
	m.sel = selection{}
	hasHref(t, m.viewportView(), "https://example.com")
	m.sel = selection{active: true, anchor: textPos{0, 1}, head: textPos{0, 4}}
	// Selected portions may not be linked, but no OSC8 state may leak.
	_ = hyperlinks(t, m.viewportView())
}

func TestSanitizeUntrustedControlAndUnknownLink(t *testing.T) {
	c := linkContext{cwd: t.TempDir(), files: true}
	evil := "pre\x1b]8;;javascript:alert(1)\x1b\\evil\x1b]8;;\x1b\\\x1b]52;c;dGVzdA==\x07\x1b[2J\rpost"
	out := c.decorate(evil, &Entry{Kind: "user", Text: evil})
	if strings.Contains(out, "\x1b]") || strings.Contains(out, "\x1b[2J") || strings.Contains(out, "\r") || ansi.Strip(out) != "preevilpost" {
		t.Fatalf("untrusted OSC/control passed through: %q", out)
	}
	r := NewRenderer(true)
	r.SetWidth(80)
	r.links = c
	out = r.entry(&Entry{Kind: "assistant", Text: "[bad](javascript:alert(1)) [bad2](file://remote/etc/passwd) [bad3](https://example.com/%1b) [real](https://example.com/path)"})
	for _, h := range hyperlinks(t, out) {
		if h != "https://example.com/path" {
			t.Fatalf("unexpected link: %q", h)
		}
	}
}

// A/B/A exercises the actual model cache, including renderer reuse, not just
// resolving a relative path in two isolated renderers.
func TestCachedChatLinksRetainAgentDirectory(t *testing.T) {
	m := historyTestModel(t)
	m.fileLinks = true
	m.agents = []Agent{{ID: "A", Cwd: t.TempDir()}, {ID: "B", Cwd: t.TempDir()}}
	open := func(id string) {
		m.selectedID = id
		m.switchTranscript(id)
	}
	populate := func() {
		m.applyHistoryPage(BridgeMsg{Items: []json.RawMessage{
			json.RawMessage(`{"type":"tool_call","name":"Read","status":"completed","callId":"c1","detail":{"type":"read","filePath":"src/same.go"}}`),
		}})
	}
	a := wantFileURL(filepath.Join(m.agents[0].Cwd, "src", "same.go"))
	b := wantFileURL(filepath.Join(m.agents[1].Cwd, "src", "same.go"))
	open("A")
	populate()
	hasHref(t, strings.Join(m.vpLines, "\n"), a)
	cached := m.render.cache[m.timeline.Entries[0]].out
	open("B")
	populate()
	out := strings.Join(m.vpLines, "\n")
	hasHref(t, out, b)
	if strings.Contains(out, a) {
		t.Fatal("A's file target leaked into B")
	}
	open("A")
	out = strings.Join(m.vpLines, "\n")
	hasHref(t, out, a)
	if strings.Contains(out, b) || m.render.cache[m.timeline.Entries[0]].out != cached {
		t.Fatal("cached A link was changed or replaced by B")
	}
}

func TestDiagnosticLineRangesAndTernFileReferences(t *testing.T) {
	// Use a deterministic POSIX path to test Tern's scheme-less syntax.
	// The ordinary file URI tests below run on Windows too.
	c := linkContext{cwd: t.TempDir(), files: true}
	for _, path := range []string{"debug/work-shmlock-l3/serial.log", "debug/work-shmlock-h3/serial.log", "serial.log", "my space.log"} {
		p := filepath.Join(c.cwd, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		input, base, location string
	}{
		{"debug/work-shmlock-l3/serial.log:487-592", "debug/work-shmlock-l3/serial.log", ":487-592"},
		{"debug/work-shmlock-h3/serial.log:512-617", "debug/work-shmlock-h3/serial.log", ":512-617"},
		{"serial.log:487-592", "serial.log", ":487-592"},
		{"serial.log#L487-L592", "serial.log", "#L487-L592"},
		{"serial.log:487:8", "serial.log", ":487:8"},
		{"serial.log:487", "serial.log", ":487"},
		{"serial.log#L487C8", "serial.log", ":487:8"},
		{"my space.log:487-592", "my space.log", ":487-592"},
	}
	for _, test := range cases {
		abs := filepath.Join(c.cwd, filepath.FromSlash(test.base))
		fallback := wantFileURL(abs)
		if got := c.href(test.input, true); got != fallback {
			t.Errorf("non-Tern %s = %q, want %s", test.input, got, fallback)
		}
		tern := c
		tern.tern = true
		expected := fallback
		if os.PathSeparator == '/' && !strings.Contains(abs, " ") {
			expected = abs + test.location
		}
		if got := tern.href(test.input, true); got != expected {
			t.Errorf("Tern %s = %q, want %s", test.input, got, expected)
		}
		// Validate actual OSC8 output, not just target generation.
		r := NewRenderer(true)
		r.SetWidth(140)
		r.links = tern
		out := r.entry(&Entry{Kind: "assistant", Text: "See `" + test.input + "`."})
		hasHref(t, out, expected)
	}
	// The file URI's fragment can contain the same line range.
	uri := wantFileURL(filepath.Join(c.cwd, "serial.log"))
	tern := c
	tern.tern = true
	expected := uri
	if os.PathSeparator == '/' && !strings.Contains(c.cwd, " ") {
		expected = filepath.Join(c.cwd, "serial.log") + "#L487-L592"
	}
	if got := tern.href(uri+"#L487-L592", true); got != expected {
		t.Errorf("file URI fragment %q = %q, want %q", uri, got, expected)
	}
	// A real literal file name is authoritative even if it resembles a line
	// range. Windows does not allow literal colons in file names.
	names := []string{"literal#L487-L592.log", "literal.log#L487-L592"}
	if os.PathSeparator == '/' {
		names = append(names, "literal.log:487-592")
	}
	for _, name := range names {
		abs := filepath.Join(c.cwd, name)
		if err := os.WriteFile(abs, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if got := tern.href(name, true); got != wantFileURL(abs) {
			t.Errorf("literal file %s misinterpreted as range: %q", name, got)
		}
	}
	tern.files = false
	if got := tern.href("serial.log:487-592", true); got != "" {
		t.Fatalf("remote range produced local link %q", got)
	}
}
