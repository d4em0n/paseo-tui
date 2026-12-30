package main

import (
	"bytes"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"io"
	"os"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stencil-hq/tern/sdk/go/tern"
)

type tspThumbnailMsg struct{ path, blob string }

// Never read images discovered in model output. Only attachments the user
// explicitly added enter this queue. Decode small bounded files off the UI
// loop; unsupported/large images keep their ordinary attachment chip.
func (r *tspRuntime) thumbnails(m *Model) tea.Cmd {
	if !r.session.Caps().HasFeature(tern.TermFeatureBlobs) {
		return nil
	}
	if r.previews == nil {
		r.previews = map[string]bool{}
	}
	present := map[string]bool{}
	for i, p := range m.attachments {
		if i >= 4 {
			break
		}
		present[p] = true
	}
	for p := range r.previews {
		if !present[p] {
			delete(r.previews, p)
			delete(m.tspAttachmentBlobs, p)
		}
	}
	var cmds []tea.Cmd
	for p := range present {
		if r.previews[p] {
			continue
		}
		r.previews[p] = true
		path := p
		cmds = append(cmds, func() tea.Msg {
			res := tspThumbnailMsg{path: path}
			data := tspThumbnail(path)
			if len(data) > 0 {
				res.blob, _ = r.session.Blob(data, "image/png")
			}
			return res
		})
	}
	return tea.Batch(cmds...)
}
func tspThumbnail(path string) []byte {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 8<<20 {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	st, err = f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > 8<<20 {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(f, (8<<20)+1))
	if err != nil || len(data) > 8<<20 {
		return nil
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width <= 0 || config.Height <= 0 || config.Width > 4096 || config.Height > 4096 || int64(config.Width)*int64(config.Height) > 12_000_000 {
		return nil
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil || img.Bounds().Dx() != config.Width || img.Bounds().Dy() != config.Height {
		return nil
	}
	w, h := config.Width, config.Height
	if w > 200 {
		h = max(1, h*200/w)
		w = 200
	}
	if h > 120 {
		w = max(1, w*120/h)
		h = 120
	}
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	b := img.Bounds()
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			dst.Set(x, y, img.At(b.Min.X+x*b.Dx()/w, b.Min.Y+y*b.Dy()/h))
		}
	}
	var out bytes.Buffer
	if png.Encode(&out, dst) != nil || out.Len() > 256<<10 {
		return nil
	}
	return out.Bytes()
}
