// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sentCard is a request a tool's call sent: the request, and a file route's body as its size and bytes.
type sentCard struct {
	req  agent.LeaseRequest
	body string
}

// fakeCards is a server that makes every card asked for, whose request names the tool, and answers every request sent
// with answer, or one that every answer type reads.
type fakeCards struct {
	asked  []agent.ToolCardAsk
	sent   []sentCard
	answer func(req agent.LeaseRequest) (any, error)
}

// request is the request the card of tool pins.
func (f *fakeCards) request(tool string) agent.LeaseRequest {
	body := json.Value(`{"pinned":true}`)
	if strings.HasPrefix(tool, "my_") {
		body = json.Value(`{"input":{"text":"hi"},"connection":7,"tool":"post"}`)
	}
	return agent.LeaseRequest{Method: http.MethodPost, Path: "/" + tool, Query: map[string]string{"expect": "7"}, Body: body}
}

func (f *fakeCards) calls() cardCalls {
	return cardCalls{
		ask: func(_ context.Context, ask agent.ToolCardAsk) (*agent.ToolCard, error) {
			f.asked = append(f.asked, ask)
			return &agent.ToolCard{Summary: "Card of " + ask.Tool, Request: f.request(ask.Tool), Pin: "pin", Seal: "seal"}, nil
		},
		send: func(_ context.Context, req agent.LeaseRequest, size int64, body io.Reader, out any) error {
			sent := sentCard{req: req}
			if body != nil {
				b, err := io.ReadAll(body)
				if err != nil {
					return err
				}
				sent.body = fmt.Sprintf("%d %s", size, b)
			}
			f.sent = append(f.sent, sent)
			var answer any = map[string]any{"paths": []string{"x.md"}, "path": "x.md", "revision": 2, "outputs": map[string]string{"text": "ok"}}
			if f.answer != nil {
				var err error
				if answer, err = f.answer(req); err != nil {
					return err
				}
			}
			b, _ := json.Marshal(answer)
			return json.Unmarshal(b, out)
		},
	}
}

// readHostFile is a sandbox's read of the host's file at path, whose bytes name it.
func readHostFile(_ context.Context, path string, send func(int64, io.Reader) error) error {
	body := "bytes of " + path
	return send(int64(len(body)), strings.NewReader(body))
}

// cardTools are every runner tool whose card the server makes, and the lookups beside them.
func cardTools(cards cardCalls) []Tool {
	lease := &agent.Lease{
		Mode: agent.PhaseBuild, PipelineTools: true, PipelineCreate: true, PipelineActions: true, CIBranches: true, RunnerTemplates: true, FleetDrafts: true,
		ArtifactsTools: true, DocsTools: true, DocsWrite: true, DocsArtifacts: true, DocsMine: true, UnsavedChanges: true,
	}
	files := artifactCalls{cardCalls: cards, read: readHostFile}
	tools := pipelineTools(lease, pipelineCalls{cardCalls: cards})
	tools = append(tools, pipelineActionTools(lease, pipelineActionCalls{cardCalls: cards})...)
	tools = append(tools, ciBranchTools(lease, cards, nil)...)
	tools = append(tools, unsavedTools(lease, cards)...)
	tools = append(tools, fleetTools(lease, fleetCalls{cardCalls: cards})...)
	tools = append(tools, artifactTools(lease, files)...)
	tools = append(tools, driveWriteTools(lease, files)...)
	listing := &agent.PersonalMCPListing{Tools: []agent.PersonalMCPTool{{NodeToolSpec: agent.NodeToolSpec{Name: "my_slack__post", Write: true}, Connection: 7, Tool: "post"}}}
	return append(tools, personalMCPTools(listing, cards, nil)...)
}

func toolsByName(tools []Tool) map[string]Tool {
	byName := map[string]Tool{}
	for _, t := range tools {
		byName[t.Name] = t
	}
	return byName
}

// TestServerCards: every runner tool that asks gets its card from the server, asked with its name and input and, for
// a host's file it sends, the file's digest and size; its call sends exactly the card's request, the file streamed
// again, and answers as it did. A server without cards, or without the route, answers to update it.
func TestServerCards(t *testing.T) {
	f := &fakeCards{}
	byName := map[string]Tool{}
	for _, tool := range cardTools(f.calls()) {
		if tool.Card != nil {
			byName[tool.Name] = tool
		}
	}
	for name := range agent.ToolGroups {
		if name != "create_issue" && name != "set_steps" && name != agent.ToolStartApp { // not built yet; start_app's card is the app tools' (TestAppTools)
			assert.Contains(t, byName, name)
		}
	}
	file := func(path string) *agent.CardContent {
		sum := sha256.Sum256([]byte("bytes of " + path))
		return &agent.CardContent{SHA256: hex.EncodeToString(sum[:]), Size: int64(len("bytes of " + path))}
	}
	cases := []struct {
		tool, input string
		content     *agent.CardContent
		body, want  string
	}{
		{"add_pipeline_trigger", `{"pipeline_id":3,"type":"push"}`, nil, "", pipelineReference},
		{"update_pipeline_trigger", `{"pipeline_id":3,"trigger_id":"push","settings":{"paths":null}}`, nil, "", pipelineReference},
		{"remove_pipeline_trigger", `{"pipeline_id":3,"trigger_id":"push"}`, nil, "", pipelineReference},
		{"update_pipeline", `{"id":3,"fields":{"name":"ci"}}`, nil, "", pipelineReference},
		{"run_pipeline", `{"draft":"pipelines/build.yaml"}`, nil, "", pipelineReference},
		{"create_pipeline", `{"name":"lint","source":{"pipelines":"ci/build.yml"}}`, nil, "", pipelineReference},
		{"test_pipeline_node", `{"run_id":12,"node":"build"}`, nil, "", "Started. Read it with read_pipeline_node_test"},
		{"test_mcp_server", `{"server":"github"}`, nil, "", "Tested. A tool's name"},
		{"link_pipeline_repo", `{"repo":"tj/ci"}`, nil, "", "Done. This repository's pipeline links now:"},
		{"start_pipeline_change", `{}`, nil, "", "{"},
		{"propose_pipeline_change", `{"title":"t"}`, nil, "", "{"},
		{"merge_pipeline_change", `{"repo":"tj/ci"}`, nil, "", "{"},
		{"propose_runner_change", `{"title":"t"}`, nil, "", "You never promote or apply it."},
		{"publish_artifact", `{"name":"report.md","content":"# Hi"}`, nil, "4 # Hi", "Published x.md, revision 2."},
		{"publish_artifact", `{"name":"logo.png","path":"img/logo.png"}`, file("img/logo.png"), "21 bytes of img/logo.png", "Published x.md, revision 2."},
		{"docs_write", `{"path":"plan.md","content":"v4"}`, nil, "2 v4", "Wrote x.md in this repository's Drive, revision 2."},
		{"docs_write", `{"path":"logo.png","file":"logo.png","scope":"mine"}`, file("logo.png"), "17 bytes of logo.png", "Wrote x.md in your own Drive, revision 2."},
		{"docs_move", `{"path":"a.md","to":"b.md"}`, nil, "", "Moved a.md to x.md in this repository's Drive."},
		{"docs_delete", `{"path":"a.md"}`, nil, "", "Moved a.md of this repository's Drive to Deleted files"},
		{"docs_restore", `{"path":"a.md","revision":1}`, nil, "", "Restored revision 1 of x.md as its revision 2."},
		{"docs_restore", `{"deleted":9,"scope":"mine"}`, nil, "", "Restored x.md in your own Drive."},
		{"artifact_copy", `{"task":5,"path":"r.md","to":"r.md"}`, nil, "", "Copied it into this repository's Drive as x.md."},
		{"artifact_delete", `{"task":5,"path":"r.md"}`, nil, "", "Deleted artifact x.md of task #5."},
		{"my_slack__post", `{"text":"hi"}`, nil, "", agent.PersonalMCPReference + `{"text":"ok"}`},
		{"write_unsaved_pipeline_change", `{"path":"pipelines/a.yaml","version":0,"base":"b","files":[{"path":"pipelines/a.yaml","op":"create","content":"x"}]}`, nil, "", "Written."},
		{"try_unsaved_pipeline_changes", `{"rows":[{"path":"pipelines/a.yaml","version":1}],"file":"pipelines/a.yaml"}`, nil, "", "Started:"},
		{"save_unsaved_pipeline_changes", `{"rows":[{"path":"pipelines/a.yaml","version":1}]}`, nil, "", "Saved."},
		{"ask_unsaved_pipeline_changes", `{"rows":[{"path":"pipelines/a.yaml","version":1}]}`, nil, "", "Sent."},
		{"discard_unsaved_pipeline_change", `{"path":"pipelines/a.yaml","version":1}`, nil, "", "Discarded."},
		{"undo_pipeline_save", `{"commit":"c"}`, nil, "", "Undone."},
	}
	for _, c := range cases {
		f.asked, f.sent = nil, nil
		tool := byName[c.tool]
		asked, from, err := tool.Card(t.Context(), json.Value(c.input))
		require.NoError(t, err, c.tool)
		assert.Equal(t, Asked{Summary: "Card of " + c.tool, Pin: "pin", Seal: "seal"}, asked, c.tool)
		assert.Equal(t, []agent.ToolCardAsk{{Tool: c.tool, Input: json.Value(c.input), Content: c.content}}, f.asked, c.tool)
		_, err = tool.Call(t.Context(), json.Value(c.input))
		require.ErrorIs(t, err, errNotApproved, "%s sends only a card's request", c.tool)
		out, err := tool.Call(approvedCtx(t.Context(), from), json.Value(c.input))
		require.NoError(t, err, c.tool)
		assert.Contains(t, out, c.want, c.tool)
		require.Len(t, f.sent, 1, c.tool)
		want := f.request(c.tool)
		if c.tool == "my_slack__post" { // the host's own key, which the pin leaves out
			var sent agent.PersonalMCPCall
			require.NoError(t, json.Unmarshal(f.sent[0].req.Body, &sent))
			assert.NotEmpty(t, sent.Key)
			assert.Equal(t, agent.PersonalMCPCall{Key: sent.Key, Input: json.Value(`{"text":"hi"}`), Connection: 7, Tool: "post"}, sent)
			f.sent[0].req.Body = want.Body
		}
		assert.Equal(t, sentCard{req: want, body: c.body}, f.sent[0], "%s sends exactly its card's request", c.tool)
	}

	noRead := toolsByName(publishAndWrite(cardCalls{ask: f.calls().ask}, nil))
	_, _, err := noRead["publish_artifact"].Card(t.Context(), json.Value(`{"name":"a","path":"a.png"}`))
	assert.EqualError(t, err, "this host can't publish a file by path: give its text as content")
	_, _, err = noRead["docs_write"].Card(t.Context(), json.Value(`{"path":"a","file":"a.png"}`))
	assert.EqualError(t, err, "this host can't write a file of yours: give its text as content")

	f.sent = nil
	older := cardTools(cardCalls{send: f.calls().send})
	for _, tool := range older {
		if tool.Card != nil {
			_, _, err := tool.Card(t.Context(), json.Value(`{}`))
			assert.ErrorIs(t, err, errOlderServer, tool.Name)
		}
	}
	do := toolsByName(applyGroups(older, agent.Permissions{agent.GroupPipelines: agent.PermissionDo}.Resolve(false)))
	_, err = do["run_pipeline"].Call(t.Context(), json.Value(`{"id":3}`))
	assert.EqualError(t, err, "not available: this Anorak server is older than the agent host: update the server to use this tool")
	assert.Empty(t, f.sent)
	for _, c := range []struct {
		err  error
		want string
	}{
		{&APIError{Status: http.StatusNotFound, ProtocolError: agent.ProtocolError{Code: "http", Message: "Not Found"}}, errOlderServer.Error()},
		{&APIError{Status: http.StatusUnprocessableEntity, ProtocolError: agent.ProtocolError{Code: "invalid", Message: "pipeline #3 has no schedule trigger"}}, "pipeline #3 has no schedule trigger"},
		{&APIError{Status: http.StatusConflict, ProtocolError: agent.ProtocolError{Code: "fenced"}}, "the turn's lease has ended"},
		{&APIError{Status: http.StatusBadGateway, ProtocolError: agent.ProtocolError{Code: "http", Message: "at 10.0.0.1"}}, "it can't be reached now; try again later"},
	} {
		refusing := cardCalls{ask: func(context.Context, agent.ToolCardAsk) (*agent.ToolCard, error) { return nil, c.err }}
		_, _, err := toolsByName(cardTools(refusing))["run_pipeline"].Card(t.Context(), json.Value(`{"id":3}`))
		assert.EqualError(t, err, c.want)
	}
}

// publishAndWrite are publish_artifact and the Drive write tools of a host whose sandbox reads files with read.
func publishAndWrite(cards cardCalls, read func(context.Context, string, func(int64, io.Reader) error) error) []Tool {
	lease := &agent.Lease{ArtifactsTools: true, DocsTools: true, DocsWrite: true}
	files := artifactCalls{cardCalls: cards, read: read}
	return append(artifactTools(lease, files), driveWriteTools(lease, files)...)
}

// TestApplyGroups: each tool that changes something follows the task's answer for its group: Ask me asks on the
// server's card, Do it sends the request the card would have pinned without showing one, and Never refuses before
// anything is asked or sent.
func TestApplyGroups(t *testing.T) {
	f := &fakeCards{}
	perms := func(pipelines agent.PermissionAnswer) agent.Permissions {
		return agent.Permissions{agent.GroupPipelines: pipelines, agent.GroupDrive: pipelines, agent.GroupEveryday: pipelines}.Resolve(false)
	}
	tools := func(p agent.Permissions) map[string]Tool {
		return toolsByName(newApprovals().guard(applyGroups(cardTools(f.calls()), p)))
	}
	calls := []struct{ tool, input string }{
		{"update_pipeline", `{"id":3,"fields":{"name":"build2"}}`},
		{"run_pipeline", `{"id":3}`},
		{"propose_runner_change", `{"title":"t"}`},
		{"publish_artifact", `{"name":"report.md","content":"hi"}`},
		{"start_pipeline_change", `{"repo":"o/ci"}`},
	}

	t.Run("do", func(t *testing.T) {
		byName := tools(perms(agent.PermissionDo))
		for _, c := range calls {
			f.asked, f.sent = nil, nil
			tool := byName[c.tool]
			assert.False(t, tool.Asks, c.tool)
			_, err := tool.Call(t.Context(), json.Value(c.input))
			require.NoError(t, err, c.tool)
			assert.Equal(t, []agent.ToolCardAsk{{Tool: c.tool, Input: json.Value(c.input)}}, f.asked, c.tool)
			require.Len(t, f.sent, 1, c.tool)
			assert.Equal(t, f.request(c.tool), f.sent[0].req, "%s sends what its card would have pinned", c.tool)
		}
		for name := range agent.AlwaysAsks {
			assert.True(t, byName[name].Asks, "%s asks even under Do it", name)
		}
		f.sent = nil
		_, err := byName["save_unsaved_pipeline_changes"].Call(t.Context(), json.Value(`{"rows":[{"path":"a","version":1}]}`))
		require.ErrorIs(t, err, errNotApproved)
		assert.Empty(t, f.sent)
	})

	t.Run("never", func(t *testing.T) {
		byName := tools(perms(agent.PermissionNever))
		f.asked, f.sent = nil, nil
		for _, c := range calls {
			tool := byName[c.tool]
			assert.False(t, tool.Asks, c.tool)
			_, err := tool.Call(t.Context(), json.Value(c.input))
			assert.ErrorContains(t, err, `is set to Never: agents don't do this for you.`, c.tool)
		}
		for name := range agent.AlwaysAsks {
			assert.False(t, byName[name].Asks, name)
			_, err := byName[name].Call(t.Context(), json.Value(`{}`))
			assert.ErrorContains(t, err, `is set to Never`, "%s is still refused by Never", name)
		}
		assert.Empty(t, f.asked)
		assert.Empty(t, f.sent)
	})

	t.Run("ask", func(t *testing.T) {
		byName := tools(perms(agent.PermissionAsk))
		for _, c := range calls {
			f.asked, f.sent = nil, nil
			tool := byName[c.tool]
			require.True(t, tool.Asks, c.tool)
			_, err := tool.Call(t.Context(), json.Value(c.input))
			require.ErrorIs(t, err, errNotApproved, "%s runs only once allowed", c.tool)
			var shown Asked
			allowed, err := tool.Ask(t.Context(), "c1", json.Value(c.input), func(a Asked) (string, bool, error) {
				shown = a
				return "r1", true, nil
			})
			require.NoError(t, err, c.tool)
			require.True(t, allowed)
			assert.Equal(t, Asked{Summary: "Card of " + c.tool, Pin: "pin", Seal: "seal"}, shown, "the server's card, sealed")
			_, err = tool.Call(t.Context(), json.Value(c.input))
			require.NoError(t, err, c.tool)
			require.Len(t, f.sent, 1, c.tool)
			assert.Equal(t, f.request(c.tool), f.sent[0].req, c.tool)
		}
	})

	t.Run("starting settings", func(t *testing.T) {
		byName := tools(taskPermissions(nil))
		assert.True(t, byName["run_pipeline"].Asks, "pipelines asks, as before the groups")
		assert.False(t, byName["publish_artifact"].Asks)
		assert.False(t, byName["start_pipeline_change"].Asks)
		assert.True(t, byName["my_slack__post"].Asks, "Your connected services starts at Ask me")
		assert.False(t, byName["read_pipeline"].Asks, "a lookup is in no group")
	})
}

// TestTaskPermissions: the task's answers are task.created's, then the latest takeover's, with allow_all as commands
// in a journal from before the groups.
func TestTaskPermissions(t *testing.T) {
	ev := func(kind agent.Kind, data string) agent.Envelope {
		return agent.Envelope{Kind: kind, Data: json.Value(data)}
	}
	assert.Equal(t, agent.PermissionAsk, taskPermissions(nil)[agent.GroupPipelines])
	conv := []agent.Envelope{ev(agent.KindTaskCreated, `{"allow_all":true}`)}
	assert.Equal(t, agent.PermissionDo, taskPermissions(conv)[agent.GroupCommands])
	conv = append(conv, ev(agent.KindTaskTakeover, `{"permissions":{"pipelines":"never"}}`))
	p := taskPermissions(conv)
	assert.Equal(t, agent.PermissionNever, p[agent.GroupPipelines])
	assert.Equal(t, agent.PermissionAsk, p[agent.GroupCommands], "the new driver's, not the old allow_all")
}

// TestSameCard: a sealed card stays sealed only while redaction left its words and content as they were; the order of
// a body's keys isn't a change.
func TestSameCard(t *testing.T) {
	card := &agent.PermissionCard{Sentence: "Add topic x", Request: agent.PermissionRequest{Method: "PUT", Path: "/api/v1/repos/o/r/topics/x", Body: json.Value(`{"b":1,"a":2}`)}}
	r := agent.ApprovalRequested{Summary: "Add topic x", Permission: card, Seal: "s"}
	redacted := func(summary, body string) json.Value {
		b, err := json.Marshal(agent.ApprovalRequested{Summary: summary, Permission: &agent.PermissionCard{Sentence: card.Sentence, Request: agent.PermissionRequest{Method: "PUT", Path: card.Request.Path, Body: json.Value(body)}}})
		require.NoError(t, err)
		return b
	}
	assert.True(t, sameCard(r, redacted("Add topic x", `{"a":2,"b":1}`)))
	assert.False(t, sameCard(r, redacted("Add topic ***", `{"a":2,"b":1}`)))
	assert.False(t, sameCard(r, redacted("Add topic x", `{"a":"***","b":1}`)))
}
