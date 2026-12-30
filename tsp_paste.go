package main

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stencil-hq/tern/sdk/go/tern"
)

const tspPasteLimit = 16 << 20

// OSC 5522 user-paste capability is scoped to a single request, selection
// and short time window. Never persist or log the one-time password.
type tspPasteState struct {
	serial     uint64
	id, mime   string
	generation uint64
	expires    time.Time
	data       []byte
	replace    bool
}

func (p *tspPasteState) clear() {
	p.id, p.mime = "", ""
	p.data = nil
	p.expires = time.Time{}
}
func tspSafePasteToken(s string) bool {
	if s == "" || len(s) > 256 {
		return false
	}
	for _, r := range s {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789+/-_=", r) {
			return false
		}
	}
	return true
}
func (p *tspPasteState) packet(m Model, b tern.Clipboard, out io.Writer) (Model, tea.Cmd) {
	head, body, _ := strings.Cut(string(b), ";")
	if len(head) > 4096 || len(body) > base64.StdEncoding.EncodedLen(tspPasteLimit) {
		p.clear()
		return m, nil
	}
	fields := map[string]string{}
	for _, v := range strings.Split(head, ":") {
		if k, v, ok := strings.Cut(v, "="); ok {
			fields[k] = v
		}
	}
	if p.id != "" && (m.watchGen != p.generation || time.Now().After(p.expires) || !tspCanEdit(m)) {
		p.clear()
	}
	if !tspCanEdit(m) {
		return m, nil
	}
	if fields["id"] == "" && fields["status"] == "DATA" && fields["mime"] == "Lg==" && tspSafePasteToken(fields["pw"]) {
		if len(body) > 8192 {
			return m, nil
		}
		types, err := base64.StdEncoding.DecodeString(body)
		if err != nil {
			return m, nil
		}
		mime := pickImageType(strings.Fields(string(types)))
		if mime == "" {
			for _, t := range strings.Fields(string(types)) {
				if t == "text/plain" {
					mime = t
					break
				}
			}
		}
		if mime == "" {
			return m, nil
		}
		p.clear()
		p.serial++
		p.id = fmt.Sprintf("paseo-paste-%d", p.serial)
		p.mime = mime
		p.generation = m.watchGen
		p.expires = time.Now().Add(15 * time.Second)
		req := "\x1b]5522;type=read:id=" + p.id + ":pw=" + fields["pw"] + ":name=" + base64.StdEncoding.EncodeToString([]byte("Paseo TUI")) + ";" + base64.StdEncoding.EncodeToString([]byte(mime)) + "\x1b\\"
		if _, err := io.WriteString(out, req); err != nil {
			p.clear()
			m.setStatus("Paste unavailable", true)
		}
		return m, nil
	}
	if p.id == "" || fields["id"] != p.id {
		return m, nil
	}
	switch fields["status"] {
	case "OK":
		return m, nil
	case "DATA":
		mime, err := base64.StdEncoding.DecodeString(fields["mime"])
		if err != nil || string(mime) != p.mime || base64.StdEncoding.DecodedLen(len(body)) > tspPasteLimit-len(p.data)+2 {
			p.clear()
			m.setStatus("Paste too large or invalid", true)
			return m, nil
		}
		data, err := base64.StdEncoding.DecodeString(body)
		if err != nil || len(data) > tspPasteLimit-len(p.data) {
			p.clear()
			m.setStatus("Paste too large or invalid", true)
			return m, nil
		}
		p.data = append(p.data, data...)
	case "DONE":
		mime, data := p.mime, p.data
		p.clear()
		if len(data) == 0 {
			return m, nil
		}
		m.focus = focusInput
		m.input.Focus()
		if mime == "text/plain" {
			if p.replace && len(imagePathsIn(string(data))) == 0 && len(data) <= tspMaxDraftBytes {
				m.input.Reset()
				m.fitInput()
			}
			if len(data) > tspMaxDraftBytes-len(m.input.Value()) {
				m.setStatus("Paste too large", true)
				return m, nil
			}
			return tspKey(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(string(data)), Paste: true})
		}
		// Image bytes live on the host running Paseo, even when the Tern
		// client and daemon are on different computers.
		if http.DetectContentType(data) != mime {
			m.setStatus("Unsupported pasted image", true)
			return m, nil
		}
		ext := map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif", "image/webp": ".webp"}[mime]
		if err := os.MkdirAll(pasteDir(), 0700); err != nil {
			m.setStatus("Could not save pasted image", true)
			return m, nil
		}
		f, err := os.CreateTemp(pasteDir(), "tern-paste-*"+ext)
		if err != nil {
			m.setStatus("Could not save pasted image", true)
			return m, nil
		}
		path := f.Name()
		n, err := f.Write(data)
		closeErr := f.Close()
		if err != nil || closeErr != nil || n != len(data) {
			_ = os.Remove(path)
			m.setStatus("Could not save pasted image", true)
			return m, nil
		}
		m.attach(path)
		return m, m.input.Focus()
	default:
		p.clear()
		m.setStatus("Clipboard paste unavailable", true)
	}
	return m, nil
}
