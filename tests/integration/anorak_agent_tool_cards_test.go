// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/json"
	anorak_service "gitea.dev/services/anorak"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// TestAnorakAgentToolCards: the server makes a Drive tool's card, and the lease route uses up an allowed card only for
// the request it pins: the same card with another target is refused and stays unused, a card with edited words never
// reaches the journal, and a file that isn't the one the card showed isn't written.
func TestAnorakAgentToolCards(t *testing.T) {
	onGiteaRun(t, testAnorakAgentToolCards) // a build task pushes its branch
}

func testAnorakAgentToolCards(t *testing.T, _ *url.URL) {
	prepareAnorakDocs(t)
	ctx := t.Context()
	enableAnorakAgents(t, 1)
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentRunner), new(anorak_model.AgentRunnerToken), new(anorak_model.AgentConnection), new(anorak_model.AgentHostUser), new(anorak_model.AgentRepoSetting)))
	_, asRunner := registerAnorakHost(t, "user2/repo1", 2)
	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, user2)
	require.NoError(t, err)
	created, err := anorak_service.RunAgentCommand(ctx, user2, perm, repo, 0, anorak_service.AgentCommand{Op: anorak_service.OpCreate, IdempotencyKey: "c", Title: "Notes", BaseBranch: "master", Engine: "claude", Text: "tidy the Drive", Mode: agent.PhaseBuild})
	require.NoError(t, err)
	_, err = db.GetEngine(ctx).Table(new(anorak_model.AgentTask)).Where(builder.Eq{"repo_id": repo.ID}).Update(map[string]any{"permissions": `{"drive":"ask"}`})
	require.NoError(t, err)
	lease := DecodeJSON(t, MakeRequest(t, asRunner(NewRequest(t, "POST", agent.RunnerAPIPrefix+"/poll")), http.StatusOK), &agent.Lease{})
	require.True(t, lease.DocsWrite)
	base := fmt.Sprintf("%s/leases/%s", agent.RunnerAPIPrefix, lease.Attempt)
	gen := fmt.Sprintf("gen=%d", lease.Gen)
	for _, name := range []string{"keep.md", "old.md"} {
		_, _, err := anorak_service.PutDoc(ctx, anorak_service.RepoDrive(repo), anorak_service.DocWriter{Doer: user2}, anorak_service.PutDocOptions{Path: name, Content: strings.NewReader(name), Size: -1})
		require.NoError(t, err)
	}
	exists := func(name string) bool {
		_, err := anorak_service.GetDocByPath(ctx, anorak_service.RepoDrive(repo), docs.KindDoc, 0, name)
		return err == nil
	}

	card := func(tool string, input any) *agent.ToolCard {
		t.Helper()
		b, _ := json.Marshal(input)
		return DecodeJSON(t, MakeRequest(t, asRunner(NewRequestWithJSON(t, "POST", base+"/cards?"+gen, agent.ToolCardAsk{Tool: tool, Input: b})), http.StatusOK), &agent.ToolCard{})
	}
	post := func(r agent.ApprovalRequested, status int) {
		t.Helper()
		data, _ := json.Marshal(r)
		batch := agent.EventBatch{Gen: lease.Gen, Events: []agent.RunnerEvent{{ID: uuid.Must(uuid.NewV7()).String(), Kind: agent.KindApprovalRequested, Turn: lease.Turn, Data: data}}}
		MakeRequest(t, asRunner(NewRequestWithJSON(t, "POST", base+"/events", batch)), status)
	}
	allow := func(tool string, c *agent.ToolCard) string {
		t.Helper()
		id := uuid.Must(uuid.NewV7()).String()
		post(agent.ApprovalRequested{RequestID: id, CallID: "c-" + id[len(id)-8:], Tool: tool, Summary: c.Summary, Options: []agent.ApprovalDecision{agent.AllowOnce, agent.Deny}, Pin: c.Pin, Seal: c.Seal}, http.StatusOK)
		_, err := anorak_service.RunAgentCommand(ctx, user2, perm, repo, created.Index, anorak_service.AgentCommand{Op: anorak_service.OpAnswer, RequestID: id, Decision: agent.AllowOnce, IdempotencyKey: uuid.NewString()})
		require.NoError(t, err)
		return id
	}
	send := func(id string, r agent.LeaseRequest, body string, status int) {
		t.Helper()
		q := url.Values{}
		for k, v := range r.Query {
			q.Set(k, v)
		}
		u := base + r.Path + "?" + gen + "&" + q.Encode()
		req := NewRequestWithBody(t, r.Method, u, strings.NewReader(string(r.Body)))
		if body != "" {
			req = NewRequestWithBody(t, r.Method, u, strings.NewReader(body))
			req.Header.Set(agent.DriveFileSizeHeader, strconv.Itoa(len(body)))
			req.Header.Set(agent.ArtifactSizeHeader, strconv.Itoa(len(body)))
		}
		req.Header.Set(agent.ApprovalHeader, id)
		MakeRequest(t, asRunner(req), status)
	}

	del := card("docs_delete", map[string]string{"path": "old.md"})
	assert.Equal(t, "Move old.md of this repository's Drive (revision 1) to Deleted files, where it can be restored", del.Summary)
	edited := *del
	edited.Summary = "Move keep.md of this repository's Drive (revision 1) to Deleted files, where it can be restored"
	post(agent.ApprovalRequested{RequestID: uuid.Must(uuid.NewV7()).String(), CallID: "c-edited", Tool: "docs_delete", Summary: edited.Summary, Options: []agent.ApprovalDecision{agent.AllowOnce, agent.Deny}, Pin: edited.Pin, Seal: edited.Seal}, http.StatusUnprocessableEntity)

	id := allow("mcp__anorak__docs_delete", del)
	other := card("docs_delete", map[string]string{"path": "keep.md"})
	send(id, other.Request, "", http.StatusForbidden) // the allowed card of old.md, used for keep.md
	assert.True(t, exists("keep.md"))
	send(id, del.Request, "", http.StatusOK) // still unused, for the call it showed
	assert.False(t, exists("old.md"))

	text := "the plan"
	write := card("docs_write", map[string]string{"path": "plan.md", "content": text})
	sum := sha256.Sum256([]byte(text))
	assert.Equal(t, hex.EncodeToString(sum[:]), write.Request.Query[agent.CardContentSHA256])
	id = allow("docs_write", write)
	swapped := write.Request
	swapped.Query = map[string]string{"path": "plan.md", "new": "1", agent.CardContentSHA256: strings.Repeat("0", 64)}
	send(id, swapped, "the tlan", http.StatusForbidden) // another digest than the card's
	send(id, write.Request, "the tlan", http.StatusConflict)
	assert.False(t, exists("plan.md"), "a file that isn't the card's isn't written")
	id = allow("docs_write", write)
	send(id, write.Request, text, http.StatusOK)
	assert.True(t, exists("plan.md"))

	report := card("publish_artifact", map[string]string{"name": "report.md", "content": "# report"})
	assert.Equal(t, `Publish report.md as an artifact of this task, from 8 bytes of text`, report.Summary)
	id = allow("publish_artifact", report)
	renamed := report.Request
	renamed.Query = map[string]string{"name": "other.md", agent.CardContentSHA256: report.Request.Query[agent.CardContentSHA256]}
	send(id, renamed, "# report", http.StatusForbidden)
	send(id, report.Request, "# report", http.StatusOK) // the card stayed unused for its own artifact
}
