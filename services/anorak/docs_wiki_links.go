// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/markup/common"
	wiki_service "gitea.dev/services/wiki"

	"golang.org/x/net/html"
)

// wikiDocPath is where a wiki page goes in the Drive: its folder in git and the title the wiki shows, so
// "Home-Page.md" becomes "Home Page.md" and a legacy "Guides%2FSetup.md" "Guides/Setup.md". A title the Drive can't
// take keeps the git path.
func wikiDocPath(gitPath string) string {
	folder, base := path.Split(gitPath)
	if wp, err := wiki_service.GitPathToWebPath(base); err == nil {
		if _, title := wiki_service.WebPathToUserTitle(wp); title != "" {
			if p, err := docs.NormalizePath(folder + title + ".md"); err == nil {
				return p.String()
			}
		}
	}
	return gitPath
}

// numberedPath is p with " (n)" before its extension.
func numberedPath(p string, n int) string {
	ext := path.Ext(p)
	if strings.Contains(ext, "/") {
		ext = ""
	}
	return strings.TrimSuffix(p, ext) + " (" + strconv.Itoa(n) + ")" + ext
}

// driveRelLink is a link from a doc in folder to the doc at target, as the Drive resolves relative links.
func driveRelLink(folder, target string) string {
	var from []string
	if folder != "" {
		from = strings.Split(folder, "/")
	}
	to := strings.Split(target, "/")
	same := 0
	for same < len(from) && same < len(to)-1 && from[same] == to[same] {
		same++
	}
	parts := make([]string, 0, len(from)-same+len(to)-same)
	for range len(from) - same {
		parts = append(parts, "..")
	}
	for _, s := range to[same:] {
		parts = append(parts, strings.ReplaceAll(url.PathEscape(s), ":", "%3A")) // a colon would read as a scheme
	}
	return strings.Join(parts, "/")
}

type wikiLinkKind int

const (
	wikiShortLink wikiLinkKind = iota // [[...]]
	wikiInlineLink
	wikiInlineImage
	wikiRefDef // [label]: dest
)

// wikiLinkRef is one link the scanner found: start and end are the bytes an edit replaces, the whole [[...]] with its
// tail for a short link and the destination otherwise.
type wikiLinkRef struct {
	kind       wikiLinkKind
	start, end int
	dest       string // as written, for every kind but short links
	content    string // a short link's text between the brackets
	tail       string // the word right after a short link, which Gitea adds to its text
}

type linkEdit struct {
	start, end int
	old, new   string
	repair     string // the entry a link broken in the wiki opens now
}

// applyEdits replaces each edit's bytes in src, edits in order and not overlapping.
func applyEdits(src string, edits []linkEdit) string {
	var b strings.Builder
	last := 0
	for _, e := range edits {
		b.WriteString(src[last:e.start])
		b.WriteString(e.new)
		last = e.end
	}
	b.WriteString(src[last:])
	return b.String()
}

// undoEdits gives back the source a converted page came from, or false when its bytes don't hold the edits.
func undoEdits(converted string, edits []linkEdit) (string, bool) {
	var b strings.Builder
	last, shift := 0, 0
	for _, e := range edits {
		at := e.start + shift
		if at < last || at+len(e.new) > len(converted) || converted[at:at+len(e.new)] != e.new {
			return "", false
		}
		b.WriteString(converted[last:at])
		b.WriteString(e.old)
		last = at + len(e.new)
		shift += len(e.new) - (e.end - e.start)
	}
	b.WriteString(converted[last:])
	return b.String(), true
}

var (
	wikiShortLinkPattern = regexp.MustCompile(`\[\[(.*?)\]\](\w*)`) // as modules/markup's shortLinkPattern
	wikiRefDefPattern    = regexp.MustCompile(`^ {0,3}\[(?:[^\]\\]|\\.)+\]:[ \t]*`)
	wikiListMarker       = regexp.MustCompile(`^(?:[-*+]|\d{1,9}[.)])(?:[ \t]+|$)`)
)

// scanWikiLinks finds the links in a page's Markdown that the conversion may rewrite. It is conservative: it never
// looks into code blocks, code spans or HTML blocks, so whatever it misses is left as written and the rendered check
// names it.
func scanWikiLinks(src string) []wikiLinkRef {
	var refs []wikiLinkRef
	for _, block := range wikiProseBlocks(src) {
		refs = append(refs, scanWikiProse(src, block[0], block[1])...)
	}
	slices.SortFunc(refs, func(a, b wikiLinkRef) int { return a.start - b.start })
	kept := refs[:0]
	for _, r := range refs {
		if len(kept) == 0 || r.start >= kept[len(kept)-1].end { // never two edits on the same bytes
			kept = append(kept, r)
		}
	}
	return kept
}

// wikiProseBlocks are the runs of lines outside code blocks and HTML blocks, cut at blank lines.
func wikiProseBlocks(src string) [][2]int {
	var blocks [][2]int
	var fence string
	htmlEnd := ""
	prevBlank, prevCode := true, false // a page starts as after a blank line
	blockStart := -1
	closeBlock := func(end int) {
		if blockStart >= 0 {
			blocks = append(blocks, [2]int{blockStart, end})
			blockStart = -1
		}
	}
	for start := 0; start < len(src); {
		end := strings.IndexByte(src[start:], '\n')
		next := len(src)
		if end < 0 {
			end = len(src)
		} else {
			end += start
			next = end + 1
		}
		line := strings.TrimSuffix(src[start:end], "\r")
		inner := stripContainers(line)
		blank := strings.TrimSpace(inner) == ""
		protected, code := true, false
		switch {
		case fence != "":
			if t := strings.TrimSpace(inner); strings.HasPrefix(t, fence) && strings.Trim(t, fence[:1]) == "" {
				fence = ""
			}
		case htmlEnd != "":
			if htmlEnd == "\n" && blank || htmlEnd != "\n" && strings.Contains(strings.ToLower(line), htmlEnd) {
				htmlEnd = ""
			}
		case openFence(inner) != "":
			fence = openFence(inner)
		case htmlBlockEnd(line) != "":
			htmlEnd = htmlBlockEnd(line)
			if htmlEnd != "\n" && strings.Contains(strings.ToLower(line[strings.IndexByte(line, '<')+1:]), htmlEnd) {
				htmlEnd = ""
			}
		case !blank && (prevBlank || prevCode) && indentWidth(strings.TrimLeft(line, ">")) >= 4:
			code = true
		default:
			protected = false
		}
		if protected || blank {
			closeBlock(start)
		} else if blockStart < 0 {
			blockStart = start
		}
		prevCode = code
		prevBlank = blank && fence == "" && htmlEnd == ""
		start = next
	}
	closeBlock(len(src))
	return blocks
}

// stripContainers takes block quote and list markers off a line, so fences inside them are seen.
func stripContainers(line string) string {
	for {
		trimmed := strings.TrimLeft(line, " \t>")
		if m := wikiListMarker.FindString(trimmed); m != "" {
			trimmed = trimmed[len(m):]
		}
		if trimmed == line {
			return line
		}
		line = trimmed
	}
}

func openFence(inner string) string {
	t := strings.TrimLeft(inner, " \t")
	for _, c := range []string{"`", "~"} {
		n := len(t) - len(strings.TrimLeft(t, c))
		if n >= 3 && (c == "~" || !strings.Contains(t[n:], "`")) {
			return strings.Repeat(c, n)
		}
	}
	return ""
}

// htmlBlockEnd tells whether an HTML block starts on line, and what ends it: "\n" for a blank line.
func htmlBlockEnd(line string) string {
	t := strings.TrimLeft(line, " ")
	if len(line)-len(t) > 3 || len(t) < 2 || t[0] != '<' {
		return ""
	}
	lower := strings.ToLower(t)
	for _, tag := range []string{"pre", "script", "style", "textarea"} {
		if strings.HasPrefix(lower[1:], tag) {
			return "</" + tag + ">"
		}
	}
	switch {
	case strings.HasPrefix(lower, "<!--"):
		return "-->"
	case strings.HasPrefix(lower, "<?"):
		return "?>"
	case strings.HasPrefix(lower, "<![cdata["):
		return "]]>"
	case lower[1] == '!':
		return ">"
	case lower[1] == '/' || unicode.IsLetter(rune(lower[1])):
		return "\n"
	}
	return ""
}

func indentWidth(s string) int {
	w := 0
	for _, c := range s {
		switch c {
		case ' ':
			w++
		case '\t':
			w += 4 - w%4
		default:
			return w
		}
	}
	return w
}

// codeSpans are the byte ranges of src[start:end] inside backtick code spans.
func codeSpans(src string, start, end int) [][2]int {
	var spans [][2]int
	run := func(i int) int {
		j := i
		for j < end && src[j] == '`' {
			j++
		}
		return j - i
	}
	for i := start; i < end; {
		if src[i] != '`' {
			i++
			continue
		}
		if escaped(src, start, i) {
			i++
			continue
		}
		n := run(i)
		closed := false
		for j := i + n; j < end; {
			if src[j] != '`' {
				j++
				continue
			}
			m := run(j)
			if m == n {
				spans = append(spans, [2]int{i, j + m})
				i, closed = j+m, true
				break
			}
			j += m
		}
		if !closed {
			i += n
		}
	}
	return spans
}

func escaped(src string, start, i int) bool {
	n := 0
	for j := i - 1; j >= start && src[j] == '\\'; j-- {
		n++
	}
	return n%2 == 1
}

func overlaps(spans [][2]int, start, end int) bool {
	for _, s := range spans {
		if start < s[1] && s[0] < end {
			return true
		}
	}
	return false
}

func scanWikiProse(src string, start, end int) []wikiLinkRef {
	spans := codeSpans(src, start, end)
	var refs []wikiLinkRef
	var taken [][2]int
	for _, m := range wikiShortLinkPattern.FindAllStringSubmatchIndex(src[start:end], -1) {
		s, e := start+m[0], start+m[1]
		if overlaps(spans, s, e) || escaped(src, start, s) {
			continue
		}
		refs = append(refs, wikiLinkRef{kind: wikiShortLink, start: s, end: e, content: src[start+m[2] : start+m[3]], tail: src[start+m[4] : start+m[5]]})
		taken = append(taken, [2]int{s, e})
	}
	for i := start; i+1 < end; i++ {
		if src[i] != ']' || src[i+1] != '(' || overlaps(spans, i, i+2) || overlaps(taken, i, i+2) || escaped(src, start, i) {
			continue
		}
		ds, de, ok := linkDestination(src, i+2, end)
		if !ok || ds == de {
			continue
		}
		kind := wikiInlineLink
		if open := openingBracket(src, start, i); open > start && src[open-1] == '!' {
			kind = wikiInlineImage
		}
		refs = append(refs, wikiLinkRef{kind: kind, start: ds, end: de, dest: src[ds:de]})
	}
	for ls := start; ls < end; {
		le := strings.IndexByte(src[ls:end], '\n')
		if le < 0 {
			le = end
		} else {
			le += ls
		}
		if m := wikiRefDefPattern.FindStringIndex(src[ls:le]); m != nil && !overlaps(spans, ls, le) {
			if ds, de, ok := linkDestination(src, ls+m[1], le); ok && ds < de {
				refs = append(refs, wikiLinkRef{kind: wikiRefDef, start: ds, end: de, dest: src[ds:de]})
			}
		}
		ls = le + 1
	}
	return refs
}

// openingBracket finds the "[" that the "]" at end closes, or -1.
func openingBracket(src string, start, end int) int {
	depth := 0
	for i := end - 1; i >= start; i-- {
		switch {
		case escaped(src, start, i):
		case src[i] == ']':
			depth++
		case src[i] == '[' && depth == 0:
			return i
		case src[i] == '[':
			depth--
		}
	}
	return -1
}

// linkDestination finds a Markdown link destination starting at i (after optional spaces), as written: "<...>" or a
// run without spaces whose parentheses balance.
func linkDestination(src string, i, end int) (int, int, bool) {
	for i < end && (src[i] == ' ' || src[i] == '\t') {
		i++
	}
	if i < end && src[i] == '<' {
		gt := strings.IndexAny(src[i:end], ">\n")
		if gt < 0 || src[i+gt] != '>' {
			return 0, 0, false
		}
		return i, i + gt + 1, true
	}
	depth, j := 0, i
	for ; j < end; j++ {
		c := src[j]
		switch {
		case c == '\\' && j+1 < end:
			j++
		case c == '(':
			depth++
		case c == ')' && depth == 0:
			return i, j, true
		case c == ')':
			depth--
		case c <= ' ':
			return i, j, depth == 0
		}
	}
	return i, j, depth == 0
}

// markdownDestination is what Markdown makes of a destination as written: angle brackets, backslash escapes and
// entities taken off.
func markdownDestination(dest string) string {
	if strings.HasPrefix(dest, "<") && strings.HasSuffix(dest, ">") {
		dest = dest[1 : len(dest)-1]
	}
	var b strings.Builder
	for i := 0; i < len(dest); i++ {
		if dest[i] == '\\' && i+1 < len(dest) && strings.IndexByte("!\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~", dest[i+1]) >= 0 {
			i++
		}
		b.WriteByte(dest[i])
	}
	return html.UnescapeString(b.String())
}

// wikiShortLinkParts reads [[...]] as modules/markup's shortLinkProcessor does: the link it opens, whether it shows an
// image, and the text, alt and title it shows. ok is false when Gitea leaves it as text.
type wikiShortLinkParts struct {
	link, text, alt, title string
	image, hasScheme       bool
	plain                  []string // the parts without "=", for the MediaWiki repair
}

func parseWikiShortLink(content, tail string) (p wikiShortLinkParts, ok bool) {
	props := map[string]string{}
	for v := range strings.SplitSeq(content, "|") {
		key, val, hasKeyValue := strings.Cut(v, "=")
		if !hasKeyValue {
			p.plain = append(p.plain, v)
			switch {
			case props["name"] != "":
				props["link"] = strings.TrimSpace(v)
			case common.CheckLinkURLScheme(v).HasScheme:
				if props["link"] != "" {
					props["name"] = props["link"]
				}
				props["link"] = strings.TrimSpace(v)
			default:
				props["name"] = v
			}
			continue
		}
		val = html.UnescapeString(val)
		for _, q := range [][2]string{{"“", "”"}, {"‘", "’"}, {`"`, `"`}, {"'", "'"}, {"'", "’"}} {
			if len(val) > len(q[0]) && strings.HasPrefix(val, q[0]) && strings.HasSuffix(val, q[1]) {
				val = val[len(q[0]) : len(val)-len(q[1])]
				break
			}
		}
		props[key] = val
	}
	link := cmp.Or(props["link"], props["name"])
	name := cmp.Or(props["title"], props["name"], link) + tail
	switch path.Ext(link) {
	case ".jpg", ".jpeg", ".png", ".tif", ".tiff", ".webp", ".gif", ".bmp", ".ico", ".svg":
		p.image = true
	}
	check := common.CheckLinkURLScheme(link)
	if !check.AllowToLinkify {
		return p, false
	}
	p.hasScheme = check.HasScheme
	p.link, p.text = link, name
	if p.image {
		p.alt = cmp.Or(props["alt"], name)
		p.title = cmp.Or(props["title"], props["alt"], path.Base(name))
	}
	return p, true
}

// wikiShortLinkHref is the href Gitea gives a short link's link before resolving it.
func wikiShortLinkHref(link string, image bool) string {
	if strings.Contains(link, "/") || common.CheckLinkURLScheme(link).HasScheme {
		return link
	}
	if image {
		return url.PathEscape(strings.ReplaceAll(link, " ", "+"))
	}
	return url.PathEscape(strings.ReplaceAll(link, " ", "-"))
}

// markdownLabel escapes the brackets that would end a link's text early.
func markdownLabel(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if (s[i] == '[' || s[i] == ']') && !escaped(s, 0, i) {
			b.WriteByte('\\')
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func shortLinkMarkdown(p wikiShortLinkParts, dest string) string {
	if !p.image {
		return "[" + markdownLabel(p.text) + "](" + dest + ")"
	}
	return "![" + markdownLabel(p.alt) + "](" + dest + ` "` + strings.ReplaceAll(p.title, `"`, `\"`) + `")`
}

// renderedPage is what a reader gets from a rendered page: its text, and its links and images in order.
type renderedPage struct {
	text  string
	links []string
}

func readRendered(s string) renderedPage {
	var page renderedPage
	var text strings.Builder
	doc, err := html.Parse(strings.NewReader(s))
	if err != nil {
		return page
	}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		switch {
		case n.Type == html.TextNode:
			text.WriteString(strings.Join(strings.Fields(n.Data), ""))
		case n.Type == html.ElementNode && (n.Data == "a" || n.Data == "img"):
			for _, a := range n.Attr {
				if a.Key == "href" && n.Data == "a" || a.Key == "src" && n.Data == "img" {
					page.links = append(page.links, a.Val)
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	page.text = text.String()
	return page
}
