// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"cmp"
	"context"
	"errors"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// fleetCalls are what the runner template tools ask the server.
type fleetCalls struct {
	cardCalls
	list  func(ctx context.Context, template string, draft bool) (*agent.RunnerFleet, error)
	draft func(ctx context.Context, in *agent.RunnerDraftWrite) (*agent.RunnerDraft, error)
}

const proposeAfterword = "\nA site administrator promotes it from the card or the Fleet page, which applies it. You never promote or apply it."

// fleetTools read the instance fleet's runner templates, write the task's own draft of the fleet, and put that draft
// up for promotion on a card in the chat.
func fleetTools(lease *agent.Lease, c fleetCalls) []Tool {
	if !lease.RunnerTemplates || lease.Mode != agent.PhasePlan && lease.Mode != agent.PhaseBuild {
		return nil
	}
	tools := []Tool{{
		Name:        "list_runner_templates",
		Description: "Lists the instance's runner templates, the files in runners/templates/ of its fleet repository in production (its default branch), or with draft true in this task's own draft of the fleet, with their labels (a job's runs-on picks the template that has them), image, resources, lifetime, repos, secrets and count (runners kept, from runners/fleet.yaml), and content, the file's text. With template, only that one, always with its text and fleet.yaml's. It also answers problems (why the files don't load), applied (the fleet that runs: per template how many runners are ready, starting, leaving and busy), changes (what applying production would change) and, for the draft, draft (its branch, head, whether production changed since it started, and the files it changes).",
		InputSchema: json.Value(`{"type":"object","properties":{"template":{"type":"string","description":"a template's name, for its file's text"},"draft":{"type":"boolean","description":"list this task's fleet draft instead of production"}},"additionalProperties":false}`),
		Call: func(ctx context.Context, raw json.Value) (string, error) {
			var in struct {
				Template string `json:"template"`
				Draft    bool   `json:"draft"`
			}
			if json.Unmarshal(raw, &in) != nil {
				return "", errors.New("give template, a template's name, and draft, true or false, or nothing")
			}
			f, err := c.list(ctx, in.Template, in.Draft)
			return fleetAnswer(pipelineReference, f, err, false)
		},
	}}
	if !lease.FleetDrafts || lease.Mode != agent.PhaseBuild {
		return tools
	}
	return append(tools, Tool{
		Name:        "draft_runner_template",
		Description: "Writes runner templates into this task's own draft of the instance's fleet, a branch of the fleet repository made from production the first time (and again after it was promoted or discarded); nothing goes live. head is the draft's head you read (list_runner_templates with draft true; production's head before the draft exists), required with templates, as they replace whole files: a draft the person changed since refuses, so read it again. templates gives whole template files by name (each creates or replaces runners/templates/<name>.yaml; null removes one with its count), counts sets runners by template name in runners/fleet.yaml, keeping its comments. Or, with neither, it makes a template for a repository (this task's by default, or repo, one the driver reads) from its root files (go.mod, pom.xml, build.gradle(.kts), pyproject.toml, .python-version, package.json, .nvmrc) and languages, its stack's official image at the version they name, labelled with name (by default the stack's), writes it with one runner when fleet.yaml has no count for it (never over a template the draft has: pick another name, or change that one with templates and head), and answers it in made with the signals it read, alternatives and notes. When production changed since the draft started, its changes come in first; a file both changed refuses until you call again with update giving that file mine or production. The person may edit the draft too: when it changed since you read it, nothing is written, so read it again with list_runner_templates draft true. It answers the draft: the files it changes against production, count changes and problems (fix them before you propose it). Then call propose_runner_change.",
		InputSchema: json.Value(`{"type":"object","properties":{"templates":{"type":"object","additionalProperties":{"type":["string","null"]},"description":"template name to its file's whole text, or null to remove it"},"counts":{"type":"object","additionalProperties":{"type":"integer","minimum":0,"maximum":32}},"head":{"type":"string","description":"the draft's head the change is based on, required with templates"},"update":{"type":"object","additionalProperties":{"type":"string","enum":["mine","production"]},"description":"a file both the draft and production changed, to the version kept"},"repo":{"type":"string","description":"owner/name, to make a template from"},"stack":{"type":"string","enum":["go","maven","gradle","python","node","rust"]},"name":{"type":"string","description":"the made template's name and label"}},"additionalProperties":false}`),
		Call: func(ctx context.Context, raw json.Value) (string, error) {
			var in agent.RunnerDraftWrite
			if json.Unmarshal(raw, &in) != nil {
				return "", errors.New("give templates (texts by name, or null), counts (runners by name), head and update, or repo, stack and name as strings")
			}
			d, err := c.draft(ctx, &in)
			return fleetAnswer("", d, err, true)
		},
	}, Tool{
		Name:        "propose_runner_change",
		Description: "Puts this task's fleet draft, which draft_runner_template wrote, up for promotion: the server checks it as Promote does and answers what to fix, then the chat shows its card with the files, Open draft, Try template and Promote to production. title is a short note for the version it becomes. When their settings ask, the task's driver approves it first on a card naming the files and count changes. It answers the draft: branch, head, files and url. Call it again after changing the draft. Never promote, merge or apply it: a site administrator does.",
		InputSchema: json.Value(`{"type":"object","properties":{"title":{"type":"string","description":"a short note for the version"}},"additionalProperties":false}`),
		Asks:        true,
		Card:        c.card("propose_runner_change", nil),
		Call: sendCard[agent.RunnerChangeReady](c.cardCalls, func(v any, err error) (string, error) {
			out, err := fleetAnswer("", v, err, true)
			if err != nil {
				return "", err
			}
			return out + proposeAfterword, nil
		}),
	})
}

// fleetAnswer is what a runner template tool answers: v under heading, or the server's refusal in its words.
func fleetAnswer(heading string, v any, err error, write bool) (string, error) {
	e, refused := errors.AsType[*APIError](err)
	switch {
	case IsFenced(err):
		return "", errors.New("the turn's lease has ended")
	case refused && e.Status < 500:
		return "", errors.New(cmp.Or(e.Message, "the server refused the call"))
	case err != nil && write:
		return "", errors.New("it can't be reached now, and it may or may not have happened: list the draft with list_runner_templates before you call again")
	case err != nil:
		return "", errors.New("it can't be reached now; try again later")
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return heading + string(b), nil
}
