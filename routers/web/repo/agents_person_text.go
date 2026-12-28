// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"html/template"
	"regexp"
	"strconv"
	"strings"

	"gitea.dev/models/renderhelper"
	"gitea.dev/modules/markup"
	"gitea.dev/modules/markup/markdown"
	"gitea.dev/services/context"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// personPart is a piece of a person's message: a fenced code block's lines as typed, or the text around them.
type personPart struct {
	fence bool
	text  string
}

// splitPersonText cuts a person's text into fenced code blocks, by CommonMark's rules for a fence outside any other
// block, and the text between them, which is drawn as typed. A fence without its end runs to the end of the text.
func splitPersonText(text string) []personPart {
	var parts []personPart
	var plain strings.Builder
	lines := strings.SplitAfter(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		char, size, ok := openingFence(lines[i])
		if !ok {
			plain.WriteString(lines[i])
			continue
		}
		end := len(lines) - 1
		for j := i + 1; j < len(lines); j++ {
			if closingFence(lines[j], char, size) {
				end = j
				break
			}
		}
		if plain.Len() > 0 {
			parts = append(parts, personPart{text: plain.String()})
			plain.Reset()
		}
		parts = append(parts, personPart{fence: true, text: strings.Join(lines[i:end+1], "")})
		i = end
	}
	if plain.Len() > 0 {
		parts = append(parts, personPart{text: plain.String()})
	}
	return parts
}

func fenceIndent(line string) (string, bool) {
	trimmed := strings.TrimLeft(line, " ")
	return trimmed, len(line)-len(trimmed) <= 3
}

func openingFence(line string) (char byte, size int, ok bool) {
	rest, ok := fenceIndent(strings.TrimSuffix(line, "\n"))
	if !ok || len(rest) < 3 || rest[0] != '`' && rest[0] != '~' {
		return 0, 0, false
	}
	char = rest[0]
	for size < len(rest) && rest[size] == char {
		size++
	}
	if size < 3 || char == '`' && strings.Contains(rest[size:], "`") {
		return 0, 0, false
	}
	return char, size, true
}

func closingFence(line string, char byte, size int) bool {
	rest, ok := fenceIndent(strings.TrimSuffix(line, "\n"))
	run := len(rest) - len(strings.TrimLeft(rest, string(char)))
	return ok && run >= size && strings.TrimRight(rest[run:], " \t") == ""
}

var blankLine = regexp.MustCompile(`\n[ \t]*\n`)

// personTextHTML escapes text and draws its inline code, a run of backticks up to the next run as long, as CommonMark
// does, but never across a blank line.
func personTextHTML(text string) string {
	var out strings.Builder
	for i := 0; i < len(text); {
		if text[i] != '`' {
			next := strings.IndexByte(text[i:], '`')
			if next < 0 {
				next = len(text) - i
			}
			out.WriteString(template.HTMLEscapeString(text[i : i+next]))
			i += next
			continue
		}
		if backslashes := len(text[:i]) - len(strings.TrimRight(text[:i], "\\")); backslashes%2 == 1 {
			out.WriteByte('`') // an odd run of backslashes before it means this backtick itself
			i++
			continue
		}
		run := len(text[i:]) - len(strings.TrimLeft(text[i:], "`"))
		end, found := i+run, false
		for end < len(text) {
			next := strings.IndexByte(text[end:], '`')
			if next < 0 {
				break
			}
			start := end + next
			closing := len(text[start:]) - len(strings.TrimLeft(text[start:], "`"))
			if closing == run {
				found = !blankLine.MatchString(text[i+run : start])
				end = start
				break
			}
			end = start + closing
		}
		if !found {
			out.WriteString(strings.Repeat("`", run))
			i += run
			continue
		}
		code := strings.ReplaceAll(text[i+run:end], "\n", " ")
		if len(code) > 2 && code[0] == ' ' && code[len(code)-1] == ' ' && strings.Trim(code, " ") != "" {
			code = code[1 : len(code)-1]
		}
		out.WriteString("<code>" + template.HTMLEscapeString(code) + "</code>")
		i = end + run
	}
	return out.String()
}

// fenceForCode keeps a fence a box of code: the info word that would draw a diagram or a formula instead is dropped.
func fenceForCode(fence string) string {
	first, rest, found := strings.Cut(fence, "\n")
	info := strings.TrimLeft(first, " `~")
	word := strings.TrimSpace(info)
	if i := strings.IndexAny(word, " ,:"); i >= 0 { // where the agent's renderer ends the language
		word = word[:i]
	}
	if strings.EqualFold(word, "mermaid") || strings.EqualFold(word, "math") {
		first = first[:len(first)-len(info)]
	}
	if !found {
		return first
	}
	return first + "\n" + rest
}

// renderPersonText draws a person's own message: its fenced and inline code as an agent's reply draws them, and its web
// addresses, issue references and mentions as links; everything else shows exactly as typed. It reports false when
// nothing in it needs drawing, or when it can't draw it, and the page shows the text as it is.
func renderPersonText(ctx *context.Context, seq int64, text string) (string, bool) {
	parts := splitPersonText(text)
	var skeleton, fences strings.Builder
	count := 0
	for _, p := range parts {
		if p.fence {
			fences.WriteString(fenceForCode(p.text))
			if !strings.HasSuffix(p.text, "\n") {
				fences.WriteString("\n")
			}
			skeleton.WriteString(`<pre data-fence="` + strconv.Itoa(count) + `"></pre>`)
			count++
			continue
		}
		skeleton.WriteString("<p>" + personTextHTML(p.text) + "</p>") // pre-wrap: its line breaks show as typed
	}
	options := renderhelper.RepoCommentOptions{FootnoteContextID: "person-" + strconv.FormatInt(seq, 10)}
	linked, err := markup.PostProcessPlainTextLinks(renderhelper.NewRenderContextRepoComment(ctx, ctx.Repo.Repository, options), skeleton.String())
	if err != nil {
		return "", false
	}
	if count == 0 && !strings.Contains(linked, "<a ") && !strings.Contains(linked, "<code>") {
		return "", false
	}
	var boxes []*html.Node
	if count > 0 {
		h, err := markdown.RenderString(renderhelper.NewRenderContextRepoComment(ctx, ctx.Repo.Repository, options), fences.String())
		if err != nil {
			return "", false
		}
		if boxes, err = topElements(string(h)); err != nil || len(boxes) != count {
			return "", false
		}
	}
	page, err := topElements(linked)
	if err != nil {
		return "", false
	}
	var out strings.Builder
	for _, n := range page {
		if n.Data == "pre" && htmlAttr(n, "data-fence") != "" {
			i, err := strconv.Atoi(htmlAttr(n, "data-fence"))
			if err != nil || i >= len(boxes) {
				return "", false
			}
			n = boxes[i]
		}
		if err := html.Render(&out, n); err != nil {
			return "", false
		}
	}
	return keepImagesHome(out.String())
}

// topElements parses an HTML fragment into its top-level elements, leaving out the line breaks between them.
func topElements(fragment string) ([]*html.Node, error) {
	nodes, err := html.ParseFragment(strings.NewReader(fragment), &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div})
	if err != nil {
		return nil, err
	}
	elements := nodes[:0]
	for _, n := range nodes {
		if n.Type == html.ElementNode {
			elements = append(elements, n)
		}
	}
	return elements, nil
}
