// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"slices"
	"strings"

	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
)

type ModelChoice struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Efforts []string `json:"efforts"`
	Default bool     `json:"default,omitzero"`
}

// EngineChoices are an engine's models in the pickers, and after them those of the model servers it runs on; Efforts
// are for its default model when none is marked one.
type EngineChoices struct {
	Name    string        `json:"name"`
	Models  []ModelChoice `json:"models"`
	Efforts []string      `json:"efforts"`
	Groups  []ModelGroup  `json:"groups,omitzero"`
}

// ModelGroup is a model server's models, which take no effort: the person's own server's, then the admin's. One that
// didn't answer its last check keeps them, greyed out.
type ModelGroup struct {
	Server  string             `json:"server"`
	Source  string             `json:"source"`
	Answers bool               `json:"answers"`
	Checked timeutil.TimeStamp `json:"checked"`
	Models  []ModelChoice      `json:"models"`
}

// addGroups adds groups to the choices' own, merging those of one server name and source: the models of each once,
// answering when one of them does.
func addGroups(c *EngineChoices, groups []ModelGroup) {
	for _, g := range groups {
		i := slices.IndexFunc(c.Groups, func(o ModelGroup) bool { return strings.EqualFold(o.Server, g.Server) && o.Source == g.Source })
		if i < 0 {
			g.Models = slices.Clone(g.Models)
			c.Groups = append(c.Groups, g)
			continue
		}
		o := &c.Groups[i]
		o.Answers, o.Checked = o.Answers || g.Answers, max(o.Checked, g.Checked)
		for _, m := range g.Models {
			if !slices.ContainsFunc(o.Models, func(x ModelChoice) bool { return x.ID == m.ID }) {
				o.Models = append(o.Models, m)
			}
		}
	}
	slices.SortStableFunc(c.Groups, func(a, b ModelGroup) int {
		return cmp.Compare(util.Iif(a.Source == agent.ServerOwn, 0, 1), util.Iif(b.Source == agent.ServerOwn, 0, 1))
	})
}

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
	e, _ := agent.EngineByName(engine)
	for _, id := range e.FallbackModels {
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

// UserModelChoices are the choices of all the hosts the doer may sign in on, with the model servers they may run on
// there, a group per server name and source.
func UserModelChoices(ctx context.Context, doer *user_model.User) ([]EngineChoices, error) {
	hosts, err := signInHosts(ctx, doer)
	if err != nil {
		return nil, err
	}
	var engines []agent.EngineInfo
	for _, h := range hosts {
		for _, e := range h.Capabilities.Engines {
			if !agent.EngineOff(e.Problem) {
				engines = append(engines, e)
			}
		}
	}
	choices := ModelChoicesOf(engines)
	for _, h := range hosts {
		servers, err := hostModelServers(ctx, h, doer.ID)
		if err != nil {
			return nil, err
		}
		for i := range choices {
			addGroups(&choices[i], serverGroups(h, servers, choices[i].Name))
		}
	}
	return choices, nil
}
