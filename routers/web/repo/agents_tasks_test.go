// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"fmt"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/storage"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/contexttest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestKeepImagesHome(t *testing.T) {
	defer test.MockVariableValue(&setting.AppURL, "https://anorak.example/")()
	for in, want := range map[string]string{
		`<p><img src="/user2/repo1/raw/branch/main/a.png" alt="a"/></p>`:                      `<p><img src="/user2/repo1/raw/branch/main/a.png" alt="a"/></p>`,
		`<p><img src="a.png"/></p>`:                                                           `<p><img src="a.png"/></p>`,
		`<p><img src="https://anorak.example/a.png" alt="a"/></p>`:                            `<p><img src="https://anorak.example/a.png" alt="a"/></p>`,
		`<p><img src="HTTPS://ANORAK.EXAMPLE/a.png"/></p>`:                                    `<p><img src="HTTPS://ANORAK.EXAMPLE/a.png"/></p>`,
		`<p>see <img src="https://evil.example/x.png?secret=1" alt="chart"/> here</p>`:        `<p>see chart here</p>`,
		`<p><img src="https://anorak.example:8443/a.png"/></p>`:                               `<p></p>`, // another port is another site
		`<p><img src="//evil.example/x.png"/></p>`:                                            `<p></p>`,
		`<p><img src="///evil.example/x.png"/></p>`:                                           `<p></p>`,
		`<p><img src="\\evil.example/x.png"/></p>`:                                            `<p></p>`,
		`<p><img src="/\evil.example/x.png"/></p>`:                                            `<p></p>`,
		`<p><img src="/&#9;/evil.example/x.png"/></p>`:                                        `<p></p>`, // a browser drops the tab
		`<p><img src="data:image/png;base64,AAAA"/></p>`:                                      `<p></p>`,
		`<p><a href="https://evil.example/x"><img src="https://evil.example/x.png"/></a></p>`: `<p><a href="https://evil.example/x"></a></p>`, // the link Gitea wraps an image in waits for a click
		`<picture><source srcset="///evil.example/x.png"/><img src="/ok.png"/></picture>`:     `<picture><img src="/ok.png"/></picture>`,
		`<video src="https://evil.example/v.mp4" poster="/p.png"></video>`:                    ``,
		`<img srcset="/a.png 1x, https://evil.example/b.png 2x"/>`:                            ``,
	} {
		got, ok := keepImagesHome(in)
		assert.True(t, ok)
		assert.Equal(t, want, got, in)
	}
}

// TestRenderAgentText renders an agent's markdown as a comment's, Gitea's sanitizer and classes included, without
// anything that loads from another site.
func TestRenderAgentText(t *testing.T) {
	unittest.PrepareTestEnv(t)
	defer test.MockVariableValue(&setting.AppURL, "https://anorak.example/")()
	ctx, _ := contexttest.MockContext(t, "user2/repo1/agents/1/events")
	contexttest.LoadRepo(t, ctx, 1)
	got, ok := renderAgentText(ctx, 7, "**Plan**\n\n![chart](https://evil.example/c.png?d=1)\n\n"+
		`<picture><source srcset="/retina.png 2x, https://evil.example/external.png 3x"><source srcset="/dark.png" media="(prefers-color-scheme: dark)"><img src="/ok.png" alt="ok"></picture>`+
		"\n\n<script>alert(1)</script>\n\n```go\nfunc main() {}\n```")
	require.True(t, ok)
	assert.Contains(t, got, "<strong>Plan</strong>")
	assert.Regexp(t, `class="[^"]*language-go`, got, "the renderer's classes stay, as a comment's do")
	assert.Contains(t, got, `alt="ok"`, "an image from this site stays")
	assert.Contains(t, got, "chart")
	assert.NotContains(t, got, `src="https://evil.example`, "no image loads from another site")
	assert.Contains(t, got, `srcset="/user2/repo1/dark.png"`, "a same-site source stays")
	assert.NotContains(t, got, "external.png", "a source with any external candidate is removed")
	assert.NotContains(t, got, "<script")
}

// TestAgentEventIssues: the page names a context item's linked issue only to a viewer who reads it, and leaves the item
// out for anyone else.
func TestAgentEventIssues(t *testing.T) {
	unittest.PrepareTestEnv(t)
	loaded := func(viewer int64) ([]agent.Envelope, map[int64]agentEventIssue) {
		ctx, _ := contexttest.MockContext(t, "user2/repo1/agents/1/events")
		contexttest.LoadRepo(t, ctx, 1)
		contexttest.LoadUser(t, ctx, viewer)
		events := []agent.Envelope{{Kind: agent.KindContextLoaded, Data: json.Value(`{"items":[{"kind":"issue","issue":1,"confirmed":false},{"kind":"issue","issue":4,"confirmed":false},{"kind":"tasks_snapshot","confirmed":false,"count":3}]}`)}}
		issues, err := agentEventIssues(ctx, events)
		require.NoError(t, err)
		return events, issues
	}
	events, issues := loaded(4) // reads repo1, not private repo2
	assert.JSONEq(t, `{"items":[{"kind":"issue","issue":1,"confirmed":false},{"kind":"tasks_snapshot","confirmed":false,"count":3}]}`, string(events[0].Data))
	assert.Equal(t, map[int64]agentEventIssue{1: {Ref: "#1", Title: "issue1", URL: "/user2/repo1/issues/1"}}, issues)
	events, issues = loaded(2)
	assert.Contains(t, string(events[0].Data), `"issue":4`)
	assert.Equal(t, agentEventIssue{Ref: "user2/repo2#1", Title: "issue4", URL: "/user2/repo2/issues/1"}, issues[4])
}

// TestAgentTaskArtifacts: the side panel lists the task's own artifacts, the latest published first, and the events page
// marks the publishes of an artifact that is gone.
func TestAgentTaskArtifacts(t *testing.T) {
	unittest.PrepareTestEnv(t)
	c := t.Context()
	require.NoError(t, db.TruncateBeans(c, new(anorak_model.Doc), new(anorak_model.DocRevision)))
	require.NoError(t, storage.Clean(storage.AnorakDocs))
	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(c, 1))
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	tasks := make([]*anorak_model.AgentTask, 2)
	for i := range tasks {
		tasks[i] = &anorak_model.AgentTask{OwnerID: 2, RepoID: 1, Index: int64(i + 1), Phase: agent.PhaseBuild, Status: agent.StatusIdle, CreatorID: 2, DriverID: 2}
		require.NoError(t, db.Insert(c, tasks[i]))
	}
	put := func(task *anorak_model.AgentTask, name, content string) *anorak_model.Doc {
		doc, _, err := anorak_service.PutArtifact(c, repo, anorak_service.DocWriter{Doer: owner, Task: task}, anorak_service.PutDocOptions{Path: name, Title: "T " + name, Content: strings.NewReader(content), Size: int64(len(content))})
		require.NoError(t, err)
		return doc
	}
	put(tasks[0], "plan.md", "# v1")
	flow := put(tasks[0], "diagrams/flow chart.txt", "flow")
	put(tasks[1], "other.md", "other")
	plan := put(tasks[0], "plan.md", "# v2")

	ctx, _ := contexttest.MockContext(t, "user2/repo1/agents/1/state")
	contexttest.LoadRepo(t, ctx, 1)
	contexttest.LoadUser(t, ctx, 2)
	list, err := agentTaskArtifacts(ctx, tasks[0])
	require.NoError(t, err)
	require.Len(t, list, 2)
	assert.Equal(t, agentTaskArtifact{DocID: plan.ID, Path: "plan.md", Title: "T plan.md", MediaType: "text/markdown", Size: 4, Revisions: 2, Updated: list[0].Updated, URL: "/user2/repo1/drive/-/artifacts/1/plan.md"}, list[0])
	assert.Equal(t, "/user2/repo1/drive/-/artifacts/1/diagrams/flow%20chart.txt", list[1].URL)
	assert.Equal(t, flow.ID, list[1].DocID)

	events := []agent.Envelope{
		{Kind: agent.KindArtifactPublished, Data: json.Value(fmt.Sprintf(`{"doc_id":%d,"revision_id":1,"number":1,"path":"plan.md"}`, plan.ID))},
		{Kind: agent.KindArtifactPublished, Data: json.Value(`{"doc_id":99999,"revision_id":2,"number":1,"path":"gone.html"}`)},
		{Kind: agent.KindArtifactDeleted, Data: json.Value(`{"doc_id":99999,"path":"gone.html"}`)},
	}
	require.NoError(t, markGoneArtifacts(ctx, events))
	assert.NotContains(t, string(events[0].Data), "gone")
	assert.JSONEq(t, `{"doc_id":99999,"revision_id":2,"number":1,"path":"gone.html","gone":true}`, string(events[1].Data))
	assert.JSONEq(t, `{"doc_id":99999,"path":"gone.html"}`, string(events[2].Data))
}
