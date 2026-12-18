// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"errors"
	"net/http"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

const unsavedRepo = `"repo":{"type":"string","description":"the pipeline repository's full name; leave it out for this repository's own"}`

const unsavedRows = `"rows":{"type":"array","minItems":1,"items":{"type":"object","properties":{"path":{"type":"string"},"version":{"type":"integer","minimum":1}},"required":["path","version"],"additionalProperties":false},"description":"the unsaved changes to use, each its path and version as list_unsaved_pipeline_changes gave them"}`

// unsavedTools work on the driver's own unsaved pipeline changes,
// in a turn the person drives on their own account: reads in any such turn, writes in a build turn. Writes and Try first
// ask or run as the task's Pipelines and Actions says; Save, Save and ask, Discard and Undo always ask on a card.
func unsavedTools(lease *agent.Lease, c cardCalls) []Tool {
	if !lease.UnsavedChanges {
		return nil
	}
	read := func(path string, query func(json.Value) (map[string]string, error)) func(context.Context, json.Value) (string, error) {
		return func(ctx context.Context, input json.Value) (string, error) {
			q, err := query(input)
			if err != nil {
				return "", err
			}
			var out json.Value
			err = c.send(ctx, agent.LeaseRequest{Method: http.MethodGet, Path: path, Query: q}, 0, nil, &out)
			return pipelineActionAnswer(out, err, "The person's unsaved changes, private to them:")
		}
	}
	tools := []Tool{{
		Name:        "list_unsaved_pipeline_changes",
		Description: "Lists the person's own unsaved pipeline changes in a pipeline repository this repository uses: each pipeline's path, version, the files it touches and when it was written, without the text. They are private to the person, kept on the server while they edit, and nothing in them is live. Read one with read_unsaved_pipeline_change.",
		InputSchema: json.Value(`{"type":"object","properties":{` + unsavedRepo + `},"additionalProperties":false}`),
		Call: read("/unsaved", func(input json.Value) (map[string]string, error) {
			var in struct {
				Repo string `json:"repo"`
			}
			if json.Unmarshal(input, &in) != nil {
				return nil, errors.New("give repo, or nothing for this repository's own")
			}
			return map[string]string{"repo": in.Repo}, nil
		}),
	}, {
		Name:        "read_unsaved_pipeline_change",
		Description: "Reads the person's unsaved changes to one pipeline, with each file's text, its version and base (the production commit the files started from). Prefer finishing these over starting a new change when the person asks about a pipeline they have unsaved changes to.",
		InputSchema: json.Value(`{"type":"object","properties":{` + unsavedRepo + `,"path":{"type":"string","description":"the pipeline's path, as listed"}},"required":["path"],"additionalProperties":false}`),
		Call: read("/unsaved/file", func(input json.Value) (map[string]string, error) {
			var in struct {
				Repo string `json:"repo"`
				Path string `json:"path"`
			}
			if json.Unmarshal(input, &in) != nil || in.Path == "" {
				return nil, errors.New("give path, the pipeline's path as listed")
			}
			return map[string]string{"repo": in.Repo, "path": in.Path}, nil
		}),
	}, {
		Name:        "check_unsaved_pipeline_changes",
		Description: "Checks what saving some of the person's unsaved changes would do, writing nothing: each file's changed steps, who uses it and what it starts on, the validation findings, whether they can be saved now (and why not) or sent for review, and the people and teams who can be asked.",
		InputSchema: json.Value(`{"type":"object","properties":{` + unsavedRepo + `,` + unsavedRows + `},"required":["rows"],"additionalProperties":false}`),
		Call: func(ctx context.Context, input json.Value) (string, error) {
			var out json.Value
			err := c.send(ctx, agent.LeaseRequest{Method: http.MethodPost, Path: "/unsaved/check", Body: input}, 0, nil, &out)
			return pipelineActionAnswer(out, err, "What saving them would do:")
		},
	}}
	if lease.Mode != agent.PhaseBuild {
		return tools
	}
	write := func(name, description, schema, done string) Tool {
		return Tool{
			Name: name, Asks: true, Description: description, InputSchema: json.Value(schema), Card: c.card(name, nil),
			Call: sendCard[json.Value](c, func(v any, err error) (string, error) { return pipelineActionAnswer(v, err, done) }),
		}
	}
	return append(tools,
		write("write_unsaved_pipeline_change",
			"Writes the person's unsaved changes to one pipeline, as their editor does: give path, version (the one you read, 0 when they have none for it), base (the production commit the files start from) and files (each path, op create/update/rename/delete, from for a rename, content, and blob, the file's blob at base, for update/rename/delete). Nothing goes live: they stay private and unsaved, theirs to save or discard. A version other than the stored one is refused, so you never write over what the person changed meanwhile: read it again.",
			`{"type":"object","properties":{`+unsavedRepo+`,"path":{"type":"string"},"version":{"type":"integer","minimum":0},"base":{"type":"string"},"files":{"type":"array","minItems":1,"items":{"type":"object","properties":{"path":{"type":"string"},"op":{"type":"string","enum":["create","update","rename","delete"]},"from":{"type":"string"},"content":{"type":"string"},"blob":{"type":"string"}},"required":["path","op"],"additionalProperties":false}}},"required":["path","version","base","files"],"additionalProperties":false}`,
			"Written. Their unsaved changes now:"),
		write("try_unsaved_pipeline_changes",
			"Try first: runs one pipeline once as production with some of the person's unsaved changes on it, on a branch, tag or open pull request of a code repository, as the person, as Try draft does; it posts no status and the changes stay unsaved. Give rows, file (the pipeline to run), and code_repo (this repository by default), ref (its default branch by default) and params if needed. The run shows in the run list like a draft run.",
			`{"type":"object","properties":{`+unsavedRepo+`,`+unsavedRows+`,"file":{"type":"string"},"code_repo":{"type":"string","description":"the code repository's full name"},"ref":{"type":"string","description":"a branch, refs/tags/x or refs/pull/N/head"},"params":{"type":"object"}},"required":["rows","file"],"additionalProperties":false}`,
			"Started:"+"\n"+runReference),
		write("save_unsaved_pipeline_changes",
			"Saves some of the person's unsaved changes: they go live together as one new version of production, through its branch rules and push hooks. Always asks the person on a card naming the files, what they change and the production version it goes onto. Refused with the changes kept when production's rules keep it out; then ask_unsaved_pipeline_changes may send them for review. Check first with check_unsaved_pipeline_changes.",
			`{"type":"object","properties":{`+unsavedRepo+`,`+unsavedRows+`,"note":{"type":"string","description":"the version's note; a suggested one when empty"}},"required":["rows"],"additionalProperties":false}`,
			"Saved. The new version:"),
		write("ask_unsaved_pipeline_changes",
			"Save and ask: sends some of the person's unsaved changes out as a pull request into production, asking the reviewers and teams you give (ids from check_unsaved_pipeline_changes' candidates); then promote's rules apply. The unsaved changes go into the pull request. Always asks the person on a card.",
			`{"type":"object","properties":{`+unsavedRepo+`,`+unsavedRows+`,"note":{"type":"string"},"reviewers":{"type":"array","items":{"type":"integer"}},"teams":{"type":"array","items":{"type":"integer"}}},"required":["rows"],"additionalProperties":false}`,
			"Sent. The pull request:"),
		write("discard_unsaved_pipeline_change",
			"Discards the person's unsaved changes to one pipeline, for good. Give path and version as you read them. Always asks the person on a card.",
			`{"type":"object","properties":{`+unsavedRepo+`,"path":{"type":"string"},"version":{"type":"integer","minimum":1}},"required":["path","version"],"additionalProperties":false}`,
			"Discarded."),
		write("undo_pipeline_save",
			"Undoes a save while it is still production's newest version: production goes back to the version before it, as a restore does (after a review when production asks for one). Give commit, the save's full commit id. Always asks the person on a card naming what goes back.",
			`{"type":"object","properties":{`+unsavedRepo+`,"commit":{"type":"string"},"note":{"type":"string"}},"required":["commit"],"additionalProperties":false}`,
			"Undone. Production goes back:"),
	)
}
