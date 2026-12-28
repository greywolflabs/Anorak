// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"strings"
	"testing"

	activities_model "gitea.dev/models/activities"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/markup"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/services/context"
	"gitea.dev/services/contexttest"
	markup_service "gitea.dev/services/markup"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/html"
)

func TestSplitPersonText(t *testing.T) {
	text, fence := func(s string) personPart { return personPart{text: s} }, func(s string) personPart { return personPart{fence: true, text: s} }
	for in, want := range map[string][]personPart{
		"a\n```go\nx\n```\nb":            {text("a\n"), fence("```go\nx\n```\n"), text("b")},
		"a\n```\nx":                      {text("a\n"), fence("```\nx")}, // no end: to the end of the text
		"~~~~\nx\n~~~\n~~~~~ \t\nb":      {fence("~~~~\nx\n~~~\n~~~~~ \t\n"), text("b")},
		"   ```\nx\n   ```":              {fence("   ```\nx\n   ```")},
		"    ```\nx\n    ```":            {text("    ```\nx\n    ```")}, // indented four: not a fence
		"\t```\nx":                       {text("\t```\nx")},
		"> ```\n> x":                     {text("> ```\n> x")},
		"```a`b\nx":                      {text("```a`b\nx")},
		"```\r\nx\r\n```\r\n":            {fence("```\nx\n```\n")},
		"````\n```\n````":                {fence("````\n```\n````")},
		"```\n```\n```py\nprint(1)\n```": {fence("```\n```\n"), fence("```py\nprint(1)\n```")},
	} {
		assert.Equal(t, want, splitPersonText(in), in)
	}
}

func TestPersonTextHTML(t *testing.T) {
	for in, want := range map[string]string{
		"`a`":          "<code>a</code>",
		"``a`b``":      "<code>a`b</code>",
		"` a `":        "<code>a</code>",
		"`a":           "`a",
		"`a\n\nb`":     "`a\n\nb`", // a blank line ends it, as it ends a paragraph in Markdown
		"`a\nb`":       "<code>a b</code>",
		"<div> `x`":    "&lt;div&gt; <code>x</code>",
		"\\`a\\`":      "\\`a\\`",
		"\\\\`a`":      "\\\\<code>a</code>", // an even run of backslashes escapes itself, not the backtick
		"\\``a`":       "\\`<code>a</code>",  // the backslash shows as typed
		"`<b>` & ``":   "<code>&lt;b&gt;</code> &amp; ``",
		"x `y` z\n`w`": "x <code>y</code> z\n<code>w</code>",
	} {
		assert.Equal(t, want, personTextHTML(in), in)
	}
}

func personTextContext(t *testing.T) *context.Context {
	unittest.PrepareTestEnv(t)
	t.Cleanup(test.MockVariableValue(&setting.AppURL, "https://anorak.example/"))
	t.Cleanup(test.MockVariableValue(&markup.DefaultRenderHelperFuncs, markup_service.FormalRenderHelperFuncs()))
	ctx, _ := contexttest.MockContext(t, "user2/repo1/agents/1/events")
	contexttest.LoadRepo(t, ctx, 1)
	contexttest.LoadUser(t, ctx, 2)
	return ctx
}

func renderPersonNodes(t *testing.T, ctx *context.Context, text string) []*html.Node {
	got, ok := renderPersonText(ctx, 7, text)
	require.True(t, ok, text)
	nodes, err := topElements(got)
	require.NoError(t, err)
	return nodes
}

// assertNothingRuns checks the drawn DOM: no element that runs or loads, no handler, no link but to this site or the web.
func assertNothingRuns(t *testing.T, nodes []*html.Node) {
	for _, n := range nodes {
		walkElements(n, func(e *html.Node) {
			assert.NotContains(t, []string{"script", "img", "picture", "source", "video", "iframe", "object", "embed", "style"}, e.Data)
			for _, a := range e.Attr {
				assert.False(t, strings.HasPrefix(strings.ToLower(a.Key), "on"), "no handler: %s", a.Key)
				assert.False(t, a.Key == "src" || a.Key == "srcset" || a.Key == "style", "nothing loads: %s", a.Key)
				assert.False(t, a.Key == "href" && !strings.HasPrefix(a.Val, "/") && !strings.HasPrefix(a.Val, "https://"), "no other kind of link: %s", a.Val)
			}
		})
	}
}

// TestRenderPersonText: a person's text shows exactly as typed, but for its code and links, and nothing in it can run,
// load from another site or do more than an agent's reply can.
func TestRenderPersonText(t *testing.T) {
	ctx := personTextContext(t)
	asTyped := []string{
		"one line\nthe next", "one\n\nblank between", "# not a heading", "  two spaces\n\ta tab",
		"2026-12-27 10:00:01 ERROR upload failed: retry 3/5\n    at upload (uploader.go:42)",
		"**bold**", "- a list\n- of two", "> a quote", "__init__.py", `\\server\share`, "<div> and List<String>",
		"&amp; stays", "<script>alert(1)</script>", `<img src=x onerror=alert(1)>`, "[x](javascript:alert(1))",
		"javascript:alert(1)", "*emphasis* _too_ ~~struck~~ | a | table | :smile:",
	}
	for _, text := range asTyped {
		_, ok := renderPersonText(ctx, 7, text)
		assert.False(t, ok, "nothing to draw, so the page shows it as it is: %q", text)
	}
	typed := strings.Join(asTyped, "\n")
	after := "\n\n`code` after, see https://example.com/a_b, ![pic](https://evil.example/p.png) #1 @user2 https://example.com/:smile:/x https://anorak.example/user2/repo1/issues/2 `end`"
	nodes := renderPersonNodes(t, ctx, typed+"\n\n```go\nfunc main() {}\n```"+after)
	require.Len(t, nodes, 3)
	assert.Equal(t, "p", nodes[0].Data)
	assert.Equal(t, typed+"\n\n", textOf(nodes[0]), "every character as typed, the blank line before the box too")
	box := renderHTML(t, nodes[1])
	assert.Contains(t, box, `class="code-block-container code-overflow-scroll"`, "the agent's box")
	assert.Regexp(t, `class="[^"]*language-go`, box)
	assert.Equal(t, strings.ReplaceAll(after[1:], "`", ""), textOf(nodes[2]), "links and inline code keep their text, the blank line after the box too")
	links := map[string]string{}
	walkElements(nodes[2], func(e *html.Node) {
		if e.Data == "a" {
			links[textOf(e)] = htmlAttr(e, "href")
		}
	})
	assert.Equal(t, map[string]string{
		"https://example.com/a_b":       "https://example.com/a_b",
		"https://evil.example/p.png":    "https://evil.example/p.png", // a picture is a link, which waits for a click
		"#1":                            "/user2/repo1/issues/1",
		"@user2":                        "/user2",
		"https://example.com/:smile:/x": "https://example.com/:smile:/x",
		"https://anorak.example/user2/repo1/issues/2": "https://anorak.example/user2/repo1/issues/2",
	}, links)
	assert.Contains(t, renderHTML(t, nodes[2]), "<code>code</code>")
	assert.Contains(t, renderHTML(t, nodes[2]), "<code>end</code>")
	assertNothingRuns(t, nodes)

	nodes = renderPersonNodes(t, ctx, "```go\" onload=\"alert(1)\n<script>alert(1)</script><img src=https://evil.example/x.png>\n```\n```<img src=x onerror=alert(1)>\nx\n```")
	require.Len(t, nodes, 2)
	assert.Contains(t, textOf(nodes[0]), "<script>alert(1)</script>", "code shows as code")
	assertNothingRuns(t, nodes)

	for _, info := range []string{"mermaid", "mermaid,x", "math:display", "math", "MATH x"} {
		nodes = renderPersonNodes(t, ctx, "```"+info+"\ngraph TD\n```")
		require.Len(t, nodes, 1)
		box := renderHTML(t, nodes[0])
		assert.NotContains(t, box, "language-mermaid", info)
		assert.NotContains(t, box, "language-math", info)
		assert.NotContains(t, box, "is-loading", "a diagram's or formula's code shows as code: %s", info)
		assert.Equal(t, "graph TD", strings.TrimSpace(textOf(nodes[0])))
	}

	nodes = renderPersonNodes(t, ctx, "see\n```python\nprint(1)")
	require.Len(t, nodes, 2, "a box without its end runs to the end")
	assert.Equal(t, "see\n", textOf(nodes[0]))
	assert.Equal(t, "print(1)", strings.TrimSpace(textOf(nodes[1])))

	nodes = renderPersonNodes(t, ctx, "```\nx\n```\n\n```\ny\n```\nb")
	require.Len(t, nodes, 4)
	assert.Equal(t, "\n", textOf(nodes[1]), "the blank line between two boxes")
	assert.Equal(t, "b", textOf(nodes[3]))

	notifications := unittest.GetCount(t, &activities_model.Notification{})
	renderPersonNodes(t, ctx, "@user2 `x`")
	assert.Equal(t, notifications, unittest.GetCount(t, &activities_model.Notification{}), "drawing a mention notifies no one")
}

// TestRenderPersonTextBoxes: a person's box is the agent's box for the same fence.
func TestRenderPersonTextBoxes(t *testing.T) {
	ctx := personTextContext(t)
	for _, fence := range []string{
		"```go\nx := 1\n```", "   ```go\n   x := 1\n     y\n   ```", "```go\n\tx\n```\t", "````md\n```\n````",
		"```go\nunclosed", "~~~ py\nx\n~~~", "```rust,ignore\nfn x() {}\n```",
	} {
		person := renderPersonNodes(t, ctx, fence)
		require.Len(t, person, 1, fence)
		agentHTML, ok := renderAgentText(ctx, 7, fence)
		require.True(t, ok)
		agent, err := topElements(agentHTML)
		require.NoError(t, err)
		require.Len(t, agent, 1, fence)
		assert.Equal(t, renderHTML(t, agent[0]), renderHTML(t, person[0]), fence)
	}
}

// TestAgentEventHTML: people's text has its own bounds, so it never takes an agent reply's place on a page.
func TestAgentEventHTML(t *testing.T) {
	ctx := personTextContext(t)
	event := func(id string, kind agent.Kind, text string) agent.Envelope {
		data, err := json.Marshal(map[string]string{"text": text})
		require.NoError(t, err)
		return agent.Envelope{ID: id, Kind: kind, Data: data}
	}
	long := strings.Repeat("x", 60*1024) + "\n`code`"
	ids := "abcdefgh"
	var page []agent.Envelope
	for _, c := range ids { // 8 of each: 480 KB of people's text, 480 KB of the agent's
		page = append(page, event("u"+string(c), agent.KindMessageUser, long), event("a"+string(c), agent.KindMessageAgent, long))
	}
	page = append(page,
		event("over", agent.KindComment, strings.Repeat("y", agentRenderEventMax)+"`code`"),
		event("created", agent.KindTaskCreated, "`first`"),
		event("comment", agent.KindComment, "`noted`"),
		event("tool", agent.KindToolCall, "`not drawn`"),
	)
	got := agentEventHTML(ctx, page)
	for _, c := range ids {
		assert.Contains(t, got, "a"+string(c), "every agent reply as before")
		assert.Contains(t, got, "u"+string(c))
	}
	assert.NotContains(t, got, "over", "a message over the limit stays plain")
	assert.Equal(t, "<p><code>first</code></p>", got["created"], "a smaller one after it still draws")
	assert.Equal(t, "<p><code>noted</code></p>", got["comment"])
	assert.NotContains(t, got, "tool")

	page = append(page, event("past", agent.KindMessageUser, long), event("agent", agent.KindMessageAgent, "**more**"))
	got = agentEventHTML(ctx, page)
	assert.NotContains(t, got, "past", "past the page's bound for people's text")
	assert.Contains(t, got, "agent", "which leaves the agent's own")
	assert.Contains(t, agentEventHTML(ctx, page[len(page)-2:]), "past", "a later page counts afresh")
}

func textOf(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

func walkElements(n *html.Node, fn func(*html.Node)) {
	if n.Type == html.ElementNode {
		fn(n)
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		walkElements(c, fn)
	}
}

func renderHTML(t *testing.T, nodes ...*html.Node) string {
	var b strings.Builder
	for _, n := range nodes {
		require.NoError(t, html.Render(&b, n))
	}
	return b.String()
}
