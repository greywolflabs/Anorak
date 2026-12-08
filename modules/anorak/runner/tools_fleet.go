// Copyright 2026 The Anorak Authors. All rights reserved.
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
	list  func(ctx context.Context, template string) (*agent.RunnerFleet, error)
	draft func(ctx context.Context, repo, stack, name string) (*agent.RunnerTemplateDraft, error)
}

const (
	draftReference = "A draft, not applied: propose it with propose_runner_change.\n"
	pullAfterword  = "\nA site administrator merges it, which applies it, or approves it with Apply after another person's merge. You never merge or apply it."
)

// fleetTools read the instance fleet's runner templates in the fleet repository, draft one for a repository, and
// propose a change in a pull request the driver approves.
func fleetTools(lease *agent.Lease, c fleetCalls) []Tool {
	if !lease.RunnerTemplates || lease.Mode != agent.PhasePlan && lease.Mode != agent.PhaseBuild {
		return nil
	}
	tools := []Tool{{
		Name:        "list_runner_templates",
		Description: "Lists the instance's runner templates, the files in runners/templates/ of its fleet repository at the default branch's head, with their labels (a job's runs-on picks the template that has them), image, resources, lifetime, repos, secrets and count (runners kept, from runners/fleet.yaml), and content, the file's text. With template, only that one, always with its text and fleet.yaml's. It also answers problems (why the head doesn't load), applied (the fleet that runs: per template how many runners are ready, starting, leaving and busy) and changes (what applying the head would change).",
		InputSchema: json.Value(`{"type":"object","properties":{"template":{"type":"string","description":"a template's name, for its file's text"}},"additionalProperties":false}`),
		Call: func(ctx context.Context, raw json.Value) (string, error) {
			var in struct {
				Template string `json:"template"`
			}
			if json.Unmarshal(raw, &in) != nil {
				return "", errors.New("give template, a template's name, or nothing")
			}
			f, err := c.list(ctx, in.Template)
			return fleetAnswer(pipelineReference, f, err)
		},
	}, {
		Name:        "draft_runner_template",
		Description: "Drafts a runner template for a repository (this task's by default, or repo, one the driver reads) from its root files (go.mod, pom.xml, build.gradle(.kts), pyproject.toml, .python-version, package.json, .nvmrc) and languages: its stack's official image at the version they name, labelled with name (by default the stack's). It answers the file's content, the signals it read, alternatives (other stacks found, which stack picks) and notes. Nothing is written: propose it with propose_runner_change, editing it first as needed.",
		InputSchema: json.Value(`{"type":"object","properties":{"repo":{"type":"string","description":"owner/name"},"stack":{"type":"string","enum":["go","maven","gradle","python","node","rust"]},"name":{"type":"string","description":"the template's name and label"}},"additionalProperties":false}`),
		Call: func(ctx context.Context, raw json.Value) (string, error) {
			var in struct {
				Repo  string `json:"repo"`
				Stack string `json:"stack"`
				Name  string `json:"name"`
			}
			if json.Unmarshal(raw, &in) != nil {
				return "", errors.New("give repo, stack and name as strings, or leave them out")
			}
			d, err := c.draft(ctx, in.Repo, in.Stack, in.Name)
			return fleetAnswer(draftReference, d, err)
		},
	}}
	if !lease.RunnerChanges || lease.Mode != agent.PhaseBuild {
		return tools
	}
	return append(tools, Tool{
		Name:        "propose_runner_change",
		Description: "Proposes a change to the instance's runner templates in a pull request to the fleet repository's default branch: templates gives whole template files by name (each creates or replaces runners/templates/<name>.yaml; null removes one with its count), counts sets runners by template name in runners/fleet.yaml, keeping its comments. The server checks the files first and answers what to fix. When their settings ask, the task's driver approves it on a card that names the branch, files, counts and what Apply will still need. It answers the pull request. Never merge or apply it: a site administrator does.",
		InputSchema: json.Value(`{"type":"object","properties":{"templates":{"type":"object","additionalProperties":{"type":["string","null"]},"description":"template name to its file's whole text, or null to remove it"},"counts":{"type":"object","additionalProperties":{"type":"integer","minimum":0,"maximum":32}},"title":{"type":"string"}},"additionalProperties":false}`),
		Asks:        true,
		Card:        c.card("propose_runner_change", nil),
		Call: sendCard[agent.RunnerChangePull](c.cardCalls, func(pr any, err error) (string, error) {
			if e, refused := errors.AsType[*APIError](err); err != nil && !IsFenced(err) && (!refused || e.Status >= 500) {
				return "", errors.New("the pull request may or may not have opened: look at the fleet repository's pull requests before you ask again")
			}
			out, err := fleetAnswer("", pr, err)
			if err != nil {
				return "", err
			}
			return out + pullAfterword, nil
		}),
	})
}

// fleetAnswer is what a runner template tool answers: v under heading, or the server's refusal in its words.
func fleetAnswer(heading string, v any, err error) (string, error) {
	e, refused := errors.AsType[*APIError](err)
	switch {
	case IsFenced(err):
		return "", errors.New("the turn's lease has ended")
	case refused && e.Status < 500:
		return "", errors.New(cmp.Or(e.Message, "the server refused the call"))
	case err != nil:
		return "", errors.New("it can't be reached now; try again later")
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return heading + string(b), nil
}
