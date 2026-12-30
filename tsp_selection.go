package main

import (
	tea "github.com/charmbracelet/bubbletea"
	"github.com/stencil-hq/tern/sdk/go/tern"
)

// Some Tern client/platform combinations forward the select-all chord as
// a key rather than maintaining a native editor selection. Emulate it only
// while composing; never erase text before the subsequent replacement key.
type tspSelection struct {
	all bool
	gen uint64
}

const tspSelectedStatus = "All draft text selected"

func (s *tspSelection) active(m Model) bool {
	return s.all && s.gen == m.watchGen && m.focus == focusInput && tspCanEdit(m)
}
func (s *tspSelection) clear(m *Model) {
	if s.all && m.status == tspSelectedStatus {
		m.setStatus("", false)
	}
	s.all = false
}
func (s *tspSelection) start(m *Model, k tern.Key) bool {
	if k.Name != "a" || !(k.Ctrl || k.Meta) || k.Shift || k.Alt || m.focus != focusInput || !tspCanEdit(*m) {
		return false
	}
	s.all = true
	s.gen = m.watchGen
	m.setStatus(tspSelectedStatus, false)
	return true
}
func (s *tspSelection) apply(m *Model, k tea.KeyMsg) bool {
	if !s.active(*m) {
		s.clear(m)
		return false
	}
	s.clear(m)
	switch k.Type {
	case tea.KeyRunes, tea.KeySpace:
		if k.Paste && len(imagePathsIn(string(k.Runes))) > 0 {
			return false
		}
		if len(string(k.Runes)) <= tspMaxDraftBytes {
			m.input.Reset()
			m.fitInput()
		}
		return false
	case tea.KeyBackspace, tea.KeyDelete:
		m.input.Reset()
		m.fitInput()
		return true
	case tea.KeyLeft, tea.KeyRight:
		n := 0
		if k.Type == tea.KeyRight {
			n = tspUTF16Len(m.input.Value())
		}
		tspSetDraft(m, m.input.Value(), n)
		return true
	default:
		return false
	}
}
