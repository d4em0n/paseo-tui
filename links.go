package main

import (
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

const osc8Close = "\x1b]8;;\x1b\\"
const maxLinkCandidates = 128
const maxLinkBytes = 4096

type linkContext struct {
	cwd   string
	files bool
	tern  bool // Tern accepts scheme-less file references with a location suffix
}

type transcriptLink struct {
	label string
	href  string
	// The source field explicitly names a file or URL (e.g. a Read tool).
	// It remains clickable if the tool heading truncated the display label.
	truncated bool
}

func osc8Open(href string) string { return "\x1b]8;;" + href + "\x1b\\" }

func sameHostEndpoint(endpoint string, local bool) bool {
	if local {
		return true
	}
	// Only direct TCP/WebSocket endpoints owned by this host, or local
	// sockets. In particular, never reinterpret an SSH/relay path locally.
	if strings.HasPrefix(endpoint, "unix://") || strings.HasPrefix(endpoint, "pipe://") ||
		strings.HasPrefix(endpoint, "/") || strings.HasPrefix(endpoint, "~/") || strings.HasPrefix(endpoint, `\\.\pipe\`) {
		return true
	}
	var host string
	if strings.Contains(endpoint, "://") {
		u, err := url.Parse(endpoint)
		if err != nil || (u.Scheme != "tcp" && u.Scheme != "ws" && u.Scheme != "wss") {
			return false
		}
		host = u.Hostname()
	} else if h, _, err := net.SplitHostPort(endpoint); err == nil {
		host = h
	} else if onlyDigits(endpoint) {
		host = "127.0.0.1"
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil || ip.IsUnspecified() {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, addr := range addrs {
		if n, ok := addr.(*net.IPNet); ok && ip.Equal(n.IP) {
			return true
		}
	}
	return false
}

// The authenticated daemon reports its hostname at connect time. A local
// listener might actually be an SSH tunnel, so require an identity match
// for explicit network endpoints. The local home/socket transport is kept
// compatible with older daemons that omit the hostname.
func daemonFileLinks(endpoint, daemonHostname string, local bool) bool {
	if !sameHostEndpoint(endpoint, local) {
		return false
	}
	if daemonHostname == "" {
		return local || strings.HasPrefix(endpoint, "unix://") || strings.HasPrefix(endpoint, "pipe://") ||
			strings.HasPrefix(endpoint, "/") || strings.HasPrefix(endpoint, "~/") || strings.HasPrefix(endpoint, `\\.\pipe\`)
	}
	host, err := os.Hostname()
	return err == nil && strings.EqualFold(strings.TrimSuffix(host, "."), strings.TrimSuffix(daemonHostname, "."))
}

func onlyDigits(s string) bool {
	return s != "" && strings.IndexFunc(s, func(r rune) bool { return r < '0' || r > '9' }) < 0
}

func unsafeLinkText(s string) bool {
	return !utf8.ValidString(s) || strings.IndexFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || r == '\u202a' || r == '\u202b' || r == '\u202c' || r == '\u202d' || r == '\u202e' ||
			r == '\u2066' || r == '\u2067' || r == '\u2068' || r == '\u2069'
	}) >= 0
}

func webHref(s string) string {
	if s == "" || len(s) > maxLinkBytes || unsafeLinkText(s) {
		return ""
	}
	decoded, err := url.PathUnescape(s)
	if err != nil || unsafeLinkText(decoded) {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || u.Opaque != "" || strings.ContainsAny(u.Host, "\\ ") {
		return ""
	}
	u.RawQuery = strings.ReplaceAll(u.RawQuery, " ", "%20")
	href := u.String()
	if len(href) > maxLinkBytes || unsafeLinkText(href) {
		return ""
	}
	return href
}

var lineSuffix = regexp.MustCompile(`:[0-9]+(?::[0-9]+|-[0-9]+)?$`)
var pathLineFragment = regexp.MustCompile(`#L[0-9]+(?:C[0-9]+)?(?:-L[0-9]+(?:C[0-9]+)?)?$`)
var lineFragment = regexp.MustCompile(`^L[0-9]+(?:C[0-9]+)?(?:-L[0-9]+(?:C[0-9]+)?)?$`)
var uriScheme = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)

// splitLocation recognizes diagnostics and GitHub-style line references.
// Prefer an existing literal file (including one with ':' or '#' in its
// actual name) over guessing that the suffix is a location.
func (c linkContext) splitLocation(s string) (path, location string) {
	i := pathLineFragment.FindStringIndex(s)
	if i == nil {
		i = lineSuffix.FindStringIndex(s)
	}
	if i == nil || i[0] == 0 {
		return s, ""
	}
	if literal := c.absoluteLinkPath(s); literal != "" {
		if _, err := os.Stat(literal); err == nil {
			return s, ""
		}
	}
	return s[:i[0]], s[i[0]:]
}

func (c linkContext) absoluteLinkPath(s string) string {
	if s == "" || strings.HasPrefix(s, `\\`) || strings.HasPrefix(s, "//") || unsafeLinkText(s) {
		return ""
	}
	if strings.HasPrefix(s, "~/") || strings.HasPrefix(s, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return ""
		}
		s = filepath.Join(home, s[2:])
	}
	if !filepath.IsAbs(s) {
		if !filepath.IsAbs(c.cwd) || unsafeLinkText(c.cwd) {
			return ""
		}
		s = filepath.Join(c.cwd, s)
	}
	s = filepath.Clean(s)
	// No UNC/network shares or Windows device paths.
	if !filepath.IsAbs(s) || strings.HasPrefix(s, `\\`) || unsafeLinkText(s) {
		return ""
	}
	return s
}

// fileHref keeps the full diagnostic label. Tern's native file-reference
// syntax opens a specified line/range; ordinary terminal file URIs open the
// file itself without interpreting the location as part of its filename.
func (c linkContext) fileHref(s string, explicit bool) string {
	if !c.files || s == "" || len(s) > maxLinkBytes || unsafeLinkText(s) {
		return ""
	}
	location := ""
	if strings.HasPrefix(s, "file://") {
		u, err := url.Parse(s)
		if err != nil || u.Scheme != "file" || (u.Host != "" && u.Host != "localhost") ||
			u.User != nil || u.RawQuery != "" || (u.Fragment != "" && !lineFragment.MatchString(u.Fragment)) || unsafeLinkText(u.Path) {
			return ""
		}
		s = u.Path
		// The conventional file:///C:/path URI maps to C:\path on Windows.
		if os.PathSeparator == '\\' && len(s) > 3 && s[0] == '/' && s[2] == ':' {
			s = s[1:]
		}
		s = filepath.FromSlash(s)
		if !filepath.IsAbs(s) {
			return ""
		}
		if u.Fragment != "" {
			location = "#" + u.Fragment
		} else if lineSuffix.MatchString(u.EscapedPath()) {
			s, location = c.splitLocation(s)
		}
	} else {
		raw := s
		s, location = c.splitLocation(s)
		// A literal existing filename containing a diagnostic-like colon
		// may have been preserved. Validate its base too, not the suffix.
		schemeCheck := s
		if location == "" {
			schemeCheck = lineSuffix.ReplaceAllString(pathLineFragment.ReplaceAllString(raw, ""), "")
		}
		if uriScheme.MatchString(schemeCheck) && filepath.VolumeName(schemeCheck) == "" {
			return ""
		}
	}

	abs := c.absoluteLinkPath(s)
	if abs == "" {
		return ""
	}
	// Bare prose words and ordinary domains should not turn into links.
	if !explicit && !filepath.IsAbs(s) && !strings.ContainsAny(s, "/\\") {
		if strings.HasPrefix(s, "-") {
			return ""
		}
		if info, err := os.Stat(abs); err != nil || info.IsDir() {
			return ""
		}
	}
	p := filepath.ToSlash(abs)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if p == "/" {
		return ""
	}
	u := &url.URL{Scheme: "file", Path: p}
	href := u.String()
	// Tern documents path:line[:col], path:line-line and #Lstart-Lend.
	// Its scheme-less absolute path + range was verified on a real remote
	// Tern pane. Use that form only when the pathname needs no URI escaping
	// (a literal percent or space must keep normal encoded file-URI behavior).
	// Other terminals, Windows drive paths and escaped names use file://.
	if c.tern && location != "" && strings.HasPrefix(abs, "/") && p == u.EscapedPath() {
		if strings.HasPrefix(location, "#L") && strings.Contains(location, "C") {
			// Tern documents column via :line:col, not #L...C...
			// When a column range is given navigate to its first point.
			location = ":" + strings.ReplaceAll(strings.Split(strings.TrimPrefix(location, "#L"), "-L")[0], "C", ":")
		}
		href = p + location
	}
	if len(href) > maxLinkBytes || unsafeLinkText(href) {
		return ""
	}
	return href
}

func (c linkContext) href(s string, explicit bool) string {
	if u := webHref(s); u != "" {
		return u
	}
	// Unknown or invalid URLs are never interpreted as file paths.
	if strings.Contains(s, "://") && !strings.HasPrefix(s, "file://") {
		return ""
	}
	if strings.HasPrefix(s, "#") {
		return ""
	}
	return c.fileHref(s, explicit)
}

// sanitizeTranscript removes control sequences supplied by an agent. Keep
// printable text, line breaks/tabs and only syntactically valid SGR colour
// sequences already produced by the renderer. We alone produce OSC8.
func sanitizeTranscript(s string) string {
	// Keep long printable runs intact. The transcript cache must not pay
	// for a grapheme parser or regexp for every printable character.
	var out strings.Builder
	last := 0
	for i := 0; i < len(s); {
		b := s[i]
		if b >= 0x20 && b < 0x7f || b == '\n' || b == '\t' {
			i++
			continue
		}
		if b >= utf8.RuneSelf {
			r, n := utf8.DecodeRuneInString(s[i:])
			if r != utf8.RuneError || n > 1 {
				if !unicode.IsControl(r) && !(r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069) {
					i += n
					continue
				}
				out.WriteString(s[last:i])
				i += n
				last = i
				continue
			}
		}
		out.WriteString(s[last:i])
		seq, _, n, _ := ansi.DecodeSequence(s[i:], ansi.NormalState, nil)
		if n <= 0 {
			n = 1
		}
		if sgrSequence(seq) {
			out.WriteString(seq)
		}
		i += n
		last = i
	}
	if last == 0 {
		return s
	}
	out.WriteString(s[last:])
	return out.String()
}

var sgrPattern = regexp.MustCompile(`^\x1b\[[0-9;:]*m$`)

func sgrSequence(s string) bool { return sgrPattern.MatchString(s) }

// A token cannot be a substring of a URL or path: delimiters are the same
// on the source and rendered sides. Quoted/code paths are separately parsed.
var webToken = regexp.MustCompile("https?://[^\\s<>\"`'\\[\\]{}|]+")
var referenceToken = regexp.MustCompile("[^\\s<>\x60\"'()\\[\\]{}|]+")
var quotedPath = regexp.MustCompile("\x60([^\x60\n]+)\x60")
var bareFileToken = regexp.MustCompile(`^[\pL\pN_.-]+(?:\.[\pL][\pL\pN_-]*)?(?::[0-9]+(?::[0-9]+|-[0-9]+)?|#L[0-9]+(?:C[0-9]+)?(?:-L[0-9]+(?:C[0-9]+)?)?)?$`)

func trimRef(s string) string {
	s = strings.TrimRight(s, ".,;!?")
	for strings.HasSuffix(s, ")") && strings.Count(s, ")") > strings.Count(s, "(") {
		s = strings.TrimSuffix(s, ")")
	}
	return s
}

func (c linkContext) candidates(e *Entry) []transcriptLink {
	var links []transcriptLink
	// Ambiguous labels must not point to the wrong destination.
	seen := map[string]int{}
	add := func(label, target string, explicit, truncated bool) {
		if len(links) >= maxLinkCandidates || label == "" || len(label) > maxLinkBytes || unsafeLinkText(label) {
			return
		}
		href := c.href(target, explicit)
		if href == "" {
			return
		}
		if i, exists := seen[label]; exists {
			if links[i].href != href {
				links[i].href = "" // conflict; leave that label plain
			}
			return
		}
		seen[label] = len(links)
		links = append(links, transcriptLink{label, href, truncated})
	}
	scan := func(s string) {
		// Untrusted control sequences cannot supply a hyperlink target.
		// The visible rendering is separately sanitized.
		if !strings.ContainsAny(s, "/\\.`") && !strings.Contains(s, "Makefile") && !strings.Contains(s, "README") && !strings.Contains(s, "LICENSE") {
			return
		}
		if len(s) > 1<<20 {
			s = s[:1<<20]
		}
		// URLs may contain literal parentheses; a separate scanner avoids
		// accidentally turning a prefix into a different destination.
		urls := webToken.FindAllStringIndex(s, maxLinkCandidates)
		for _, ix := range urls {
			v := trimRef(s[ix[0]:ix[1]])
			add(v, v, false, false)
		}
		ui := 0
		for _, ix := range referenceToken.FindAllStringIndex(s, 10000) {
			for ui < len(urls) && urls[ui][1] <= ix[0] {
				ui++
			}
			if ui < len(urls) && ix[0] < urls[ui][1] && urls[ui][0] < ix[1] {
				continue
			}
			if len(links) >= maxLinkCandidates {
				break
			}
			v := trimRef(s[ix[0]:ix[1]])
			if v == "" {
				continue
			}
			// The bare-word case uses stat; avoid a syscall per prose word.
			// Common bare filename forms include extensions and uppercase
			// special files (README, Makefile, LICENSE).
			if strings.ContainsAny(v, "/\\") || strings.Contains(v, "://") ||
				(bareFileToken.MatchString(v) && (strings.Contains(v, ".") || v == "Makefile" || v == "README" || v == "LICENSE")) {
				add(v, v, false, false)
			}
		}
		for _, m := range quotedPath.FindAllStringSubmatch(s, maxLinkCandidates) {
			v := m[1]
			if strings.ContainsAny(v, "/\\.") || v == "Makefile" || v == "README" {
				add(v, v, false, false)
			}
		}
	}
	if e.Kind == "assistant" && strings.Contains(e.Text, "[") {
		// Parse actual Markdown link destinations, rather than guessing
		// from nearby prose. Glamour keeps both label and destination.
		src := []byte(e.Text)
		if len(src) <= 1<<20 {
			doc := goldmark.DefaultParser().Parse(text.NewReader(src))
			_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
				if !entering {
					return ast.WalkContinue, nil
				}
				if link, ok := n.(*ast.Link); ok {
					dst := string(link.Destination)
					target := dst
					// Markdown destinations may encode spaces and Unicode.
					// Decode only relative targets, not literal tool paths.
					if !strings.Contains(dst, "://") {
						if decoded, err := url.PathUnescape(dst); err == nil {
							target = decoded
						}
					}
					label := string(link.Text(src))
					if label != "" {
						// A URL-looking label should not conceal a
						// different target; link the displayed URL.
						if webHref(label) == "" || webHref(label) == webHref(dst) {
							add(label, target, true, false)
						}
					}
					add(dst, target, true, false)
					add(target, target, true, false)
				}
				return ast.WalkContinue, nil
			})
		}
	}
	if e.Tool != nil {
		d := e.Tool.Detail
		for _, v := range []string{d.FilePath, d.URL, d.Worktree} {
			if v != "" {
				add(homeRelative(v), v, true, true)
				add(v, v, true, true)
			}
		}
		for _, v := range d.FilePaths {
			add(v, v, true, false)
		}
		for _, v := range []string{d.Command, d.Query, d.Description, d.Text, d.Label, e.Tool.Error} {
			scan(v)
		}
		// Only the visible tail of verbose shell output may be linked.
		scan(tailLines(d.Output, 12))
	} else {
		scan(e.Text)
		for _, todo := range e.Todos {
			scan(todo.Text)
		}
	}
	return links
}

// Decorate already wrapped/truncated lines, so OSC8 control bytes cannot
// change text layout. Each line closes its own hyperlink (scrolling or
// cropping cannot leak hyperlink state into another screen row).
func (c linkContext) decorate(s string, e *Entry) string {
	s = sanitizeTranscript(s)
	links := c.candidates(e)
	if len(links) == 0 {
		return s
	}
	// Prefer longer visible names to overlapping short tokens.
	sort.SliceStable(links, func(i, j int) bool { return len(links[i].label) > len(links[j].label) })
	lines := strings.Split(s, "\n")
	plain := make([]string, len(lines))
	spans := make([][]linkSpan, len(lines))
	for i, line := range lines {
		plain[i] = ansi.Strip(line)
		spans[i] = lineSpans(plain[i], links)
	}
	wrappedSpans(plain, spans, links)
	for i, line := range lines {
		lines[i] = decorateLine(line, spans[i])
	}
	return strings.Join(lines, "\n")
}

type linkSpan struct {
	start, end int
	href       string
}

func referenceBoundary(s string, i int, atEnd bool) bool {
	if i < 0 || i >= len(s) {
		return true
	}
	r, _ := utf8.DecodeRuneInString(s[i:])
	if atEnd && r == '.' {
		return i+1 == len(s) || referenceBoundary(s, i+1, true)
	}
	return unicode.IsSpace(r) || strings.ContainsRune("<>\x60\"'()[]{}|,;!?…", r)
}

func lineSpans(plain string, links []transcriptLink) []linkSpan {
	var spans []linkSpan
	for _, l := range links {
		if l.href == "" {
			continue
		}
		for off := 0; off < len(plain); {
			i := strings.Index(plain[off:], l.label)
			if i < 0 {
				break
			}
			i += off
			end := i + len(l.label)
			off = end
			if i > 0 {
				_, n := utf8.DecodeLastRuneInString(plain[:i])
				if !referenceBoundary(plain, i-n, false) {
					continue
				}
			}
			if !referenceBoundary(plain, end, true) {
				continue
			}
			spans = appendSpan(spans, linkSpan{i, end, l.href})
		}
		// Explicit tool heading was truncated. Its complete target was
		// validated from the original field, never from a partial token.
		if l.truncated && strings.HasSuffix(strings.TrimSpace(plain), "…") {
			end := strings.LastIndex(plain, "…")
			for off := 0; off < end; off++ {
				if off > 0 && plain[off-1] != ' ' {
					continue
				}
				prefix := plain[off:end]
				if len(prefix) >= 4 && len(prefix) < len(l.label) && strings.HasPrefix(l.label, prefix) {
					spans = appendSpan(spans, linkSpan{off, end + len("…"), l.href})
					break
				}
			}
		}
	}
	return spans
}

// Identify a known source label split by wrapping; link each visible part
// independently. Never infer a destination from a partial path.
func wrappedSpans(lines []string, spans [][]linkSpan, links []transcriptLink) {
	for _, l := range links {
		if l.href == "" || len(l.label) < 8 {
			continue
		}
		for row := 0; row+1 < len(lines); row++ {
			line := strings.TrimRight(lines[row], " ")
			if len(line) < 4 {
				continue
			}
			// A wrapped fragment ends the line. Start at matching first
			// bytes on token boundaries, not every position in a row.
			for off := 0; off < len(line); {
				n := strings.Index(line[off:], l.label[:4])
				if n < 0 {
					break
				}
				start := off + n
				off = start + 4
				if start > 0 {
					_, size := utf8.DecodeLastRuneInString(line[:start])
					if !referenceBoundary(line, start-size, false) {
						continue
					}
				}
				tail := line[start:]
				if len(tail) >= len(l.label) || !strings.HasPrefix(l.label, tail) {
					continue
				}
				remaining := l.label[len(tail):]
				parts := []linkSpan{{start, len(line), l.href}}
				last := row
				for next := row + 1; next < len(lines) && next <= row+8; next++ {
					remaining = strings.TrimLeft(remaining, " ")
					piece := strings.TrimSpace(lines[next])
					if piece == "" {
						break
					}
					begin := len(lines[next]) - len(strings.TrimLeft(lines[next], " "))
					if strings.HasPrefix(piece, remaining) && referenceBoundary(piece, len(remaining), true) {
						parts = append(parts, linkSpan{begin, begin + len(remaining), l.href})
						last = next
						remaining = ""
						break
					}
					if !strings.HasPrefix(remaining, piece) || len(piece) >= len(remaining) {
						break
					}
					remaining = remaining[len(piece):]
					parts = append(parts, linkSpan{begin, begin + len(piece), l.href})
				}
				if remaining == "" && last > row {
					for index, part := range parts {
						spans[row+index] = appendSpan(spans[row+index], part)
					}
				}
			}
		}
	}
}

func decorateLine(line string, spans []linkSpan) string {
	if len(spans) == 0 {
		return line
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	var out strings.Builder
	pos, si := 0, 0
	open := false
	for len(line) > 0 {
		seq, _, n, _ := ansi.DecodeSequence(line, ansi.NormalState, nil)
		if n <= 0 {
			break
		}
		line = line[n:]
		if sgrSequence(seq) {
			out.WriteString(seq)
			continue
		}
		if open && pos >= spans[si].end {
			out.WriteString(osc8Close)
			open = false
			si++
		}
		if !open && si < len(spans) && pos == spans[si].start {
			out.WriteString(osc8Open(spans[si].href))
			open = true
		}
		out.WriteString(seq)
		pos += len(seq)
	}
	if open {
		out.WriteString(osc8Close)
	}
	return out.String()
}

func appendSpan(spans []linkSpan, span linkSpan) []linkSpan {
	if len(spans) >= maxLinkCandidates || span.start >= span.end {
		return spans
	}
	for _, s := range spans {
		if span.start < s.end && s.start < span.end {
			return spans
		}
	}
	return append(spans, span)
}
