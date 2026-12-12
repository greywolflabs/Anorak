// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package acp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync/atomic"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/jsonrpc"
)

var (
	forgetTimeout  = 5 * time.Second  // bounds deleting the session a model listing opened, also once it ran out of time
	effortsTimeout = 20 * time.Second // of a listing's time, so a slow agent still lists its models
)

// ListModels asks the agent, as the person start runs it for, the models it offers: it opens a session in the empty
// folder start runs it in and reads them from its model option, or the older models list, the agent's default first,
// with each model's efforts on a version whose efforts were checked. It then deletes the session, or closes it, where
// the agent offers that, so it stays out of the person's history.
func (e *Engine) ListModels(ctx context.Context, start runner.ProbeStart) ([]agent.ModelInfo, error) {
	proc, err := start(ctx, e.Spec.ACP.Args...)
	if err != nil {
		return nil, err
	}
	prompt, err := e.signInPrompt()
	if err != nil {
		_ = proc.Stop()
		_ = proc.Wait()
		return nil, err
	}
	var signingIn atomic.Bool
	conn := jsonrpc.NewConn(proc.Stdin, proc.Stdout, nil, jsonrpc.Options{Name: e.Spec.Name, Stray: func(line []byte) {
		if prompt != nil && prompt.Match(ansiRe.ReplaceAll(line, nil)) {
			signingIn.Store(true)
			_ = proc.Stop() // it would read the next request as the sign-in's code
		}
	}})
	defer func() {
		_ = conn.Close()
		_ = proc.Stop()
		_ = proc.Wait()
	}()
	go func() {
		for range conn.Notifications() {
		}
	}()
	if !filepath.IsAbs(proc.Dir) {
		return nil, fmt.Errorf("the sandbox started %s in no folder it named", e.Spec.Display)
	}
	var init InitializeResult
	if err := conn.Call(ctx, MethodInitialize, &InitializeParams{
		ProtocolVersion: ProtocolVersion, ClientInfo: Implementation{Name: "Anorak", Title: "Anorak", Version: e.ClientVersion},
	}, &init); err != nil {
		if signingIn.Load() {
			err = errLoginRequired
		}
		return nil, fmt.Errorf("ask %s its models: %w", e.Spec.Display, err)
	}
	if init.ProtocolVersion != ProtocolVersion {
		return nil, fmt.Errorf("%s speaks ACP version %d, not %d", e.Spec.Display, init.ProtocolVersion, ProtocolVersion)
	}
	version := e.Version()
	if init.AgentInfo != nil && len(init.AgentInfo.Version) <= 64 {
		version = cmp.Or(init.AgentInfo.Version, version)
	}
	var res SessionResult
	if err := conn.Call(ctx, MethodSessionNew, &SessionParams{Cwd: proc.Dir, MCPServers: []any{}}, &res); err != nil {
		if loginRefusal(err) {
			return nil, fmt.Errorf("ask %s its models: %w", e.Spec.Display, errLoginRequired)
		}
		return nil, fmt.Errorf("ask %s its models: %w", e.Spec.Display, err)
	}
	if res.SessionID == "" {
		return nil, fmt.Errorf("%s opened no session", e.Spec.Display)
	}
	defer forget(conn, &init, res.SessionID)
	models := offeredModels(&res)
	option := optionIn(res.ConfigOptions, CategoryModel, "model")
	if option == nil || !checked(version, e.Spec.ACP.EffortVersions) {
		return models, nil
	}
	ectx, cancel := context.WithTimeout(ctx, effortsTimeout)
	defer cancel()
	for i := range models {
		if models[i].Default { // the session's model already, whose efforts session/new gave
			models[i].Efforts = effortsIn(res.ConfigOptions)
			continue
		}
		var set struct {
			ConfigOptions []ConfigOption `json:"configOptions"`
		}
		err := conn.Call(ectx, MethodSetConfigOption, &SetConfigOptionParams{SessionID: res.SessionID, ConfigID: option.ID, Value: models[i].ID}, &set)
		if _, refused := errors.AsType[*RPCError](err); refused {
			continue // that model's efforts stay unknown, as one it can't switch to fails its turns anyway
		} else if ctx.Err() == nil && ectx.Err() != nil {
			break // the later models' efforts stay unknown
		} else if err != nil {
			return nil, fmt.Errorf("ask %s a model's efforts: %w", e.Spec.Display, err)
		}
		models[i].Efforts = effortsIn(set.ConfigOptions)
	}
	return models, nil
}

// effortsIn are the thought level option's values but default: an empty effort is the model's own.
func effortsIn(options []ConfigOption) []string {
	o := optionIn(options, CategoryThoughtLevel, "effort")
	if o == nil {
		return nil
	}
	var efforts []string
	for _, v := range o.Values() {
		if v != "default" && len(efforts) < agent.MaxModelEfforts {
			efforts = append(efforts, v)
		}
	}
	return efforts
}

// offeredModels are the session's models, the current one first and marked the default, as many as a host keeps.
func offeredModels(res *SessionResult) []agent.ModelInfo {
	var listed []agent.ModelInfo
	if o := optionIn(res.ConfigOptions, CategoryModel, "model"); o != nil {
		current := o.Current()
		for _, c := range o.Choices() {
			listed = append(listed, agent.ModelInfo{ID: c.Value, Name: c.Name, Default: c.Value == current})
		}
	} else if res.Models != nil {
		for _, m := range res.Models.AvailableModels {
			listed = append(listed, agent.ModelInfo{ID: m.ModelID, Name: m.Name, Default: m.ModelID == res.Models.CurrentModelID})
		}
	}
	slices.SortStableFunc(listed, func(a, b agent.ModelInfo) int {
		switch {
		case a.Default == b.Default:
			return 0
		case a.Default:
			return -1
		}
		return 1
	})
	var models []agent.ModelInfo
	for _, m := range listed {
		if len(models) == agent.MaxEngineModels {
			break
		}
		if m, ok := agent.SanitizeModel(m); ok && !slices.ContainsFunc(models, func(o agent.ModelInfo) bool { return o.ID == m.ID }) {
			models = append(models, m)
		}
	}
	return models
}

// forget deletes the session, else closes it, where the agent offers either.
func forget(conn *jsonrpc.Conn, init *InitializeResult, sessionID string) {
	caps := init.AgentCapabilities.SessionCapabilities
	method := MethodSessionDelete
	switch {
	case offered(caps.Delete):
	case offered(caps.Close):
		method = MethodSessionClose
	default:
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), forgetTimeout)
	defer cancel()
	_ = conn.Call(ctx, method, &SessionRef{SessionID: sessionID}, nil)
}
