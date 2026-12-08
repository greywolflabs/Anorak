// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"slices"

	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
)

type ModelChoice struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Efforts []string `json:"efforts"`
	Default bool     `json:"default,omitzero"`
}

// EngineChoices are an engine's models in the pickers; Efforts are for its default model when none is marked one.
type EngineChoices struct {
	Name    string        `json:"name"`
	Models  []ModelChoice `json:"models"`
	Efforts []string      `json:"efforts"`
}

var fallbackModels = map[string][]string{"claude": {"opus", "sonnet", "haiku"}} // aliases every version takes; Codex has none every account does

// ModelChoicesOf merges hosts' engines: each model once, as the first host lists it, and all their efforts.
func ModelChoicesOf(engines []agent.EngineInfo) []EngineChoices {
	var choices []EngineChoices
	listed := map[string]bool{}
	for _, e := range engines {
		i := slices.IndexFunc(choices, func(c EngineChoices) bool { return c.Name == e.Name })
		if i < 0 {
			choices = append(choices, EngineChoices{Name: e.Name, Models: []ModelChoice{}, Efforts: []string{}})
			i = len(choices) - 1
		}
		c := &choices[i]
		for _, effort := range e.Efforts {
			if !slices.Contains(c.Efforts, effort) {
				c.Efforts = append(c.Efforts, effort)
			}
		}
		for _, m := range e.Models {
			if slices.ContainsFunc(c.Models, func(o ModelChoice) bool { return o.ID == m.ID }) {
				continue
			}
			isDefault := m.Default && !slices.ContainsFunc(c.Models, func(o ModelChoice) bool { return o.Default })
			c.Models = append(c.Models, ModelChoice{ID: m.ID, Name: cmp.Or(m.Name, m.ID), Efforts: append([]string{}, m.Efforts...), Default: isDefault})
			listed[e.Name] = true
		}
	}
	for i := range choices {
		if !listed[choices[i].Name] {
			choices[i] = fallbackChoices(choices[i].Name, choices[i].Efforts)
		}
	}
	return choices
}

func fallbackChoices(engine string, efforts []string) EngineChoices {
	c := EngineChoices{Name: engine, Models: []ModelChoice{}, Efforts: append([]string{}, efforts...)}
	for _, id := range fallbackModels[engine] {
		c.Models = append(c.Models, ModelChoice{ID: id, Name: id, Efforts: append([]string{}, efforts...)})
	}
	return c
}

// ChoicesFor are the choices for an engine, its fallback when the list has none for it.
func ChoicesFor(choices []EngineChoices, engine string) EngineChoices {
	if i := slices.IndexFunc(choices, func(c EngineChoices) bool { return c.Name == engine }); i >= 0 {
		return choices[i]
	}
	return fallbackChoices(engine, nil)
}

// UserModelChoices are the choices of all the hosts the doer may sign in on.
func UserModelChoices(ctx context.Context, doer *user_model.User) ([]EngineChoices, error) {
	hosts, err := signInHosts(ctx, doer)
	if err != nil {
		return nil, err
	}
	var engines []agent.EngineInfo
	for _, h := range hosts {
		engines = append(engines, h.Capabilities.Engines...)
	}
	return ModelChoicesOf(engines), nil
}
