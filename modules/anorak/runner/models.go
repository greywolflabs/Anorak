// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"cmp"
	"context"
	"errors"
	"io"
	"maps"
	"slices"
	"time"

	"gitea.dev/modules/anorak/agent"
)

var (
	modelsEvery   = 6 * time.Hour // asks again this often when the program's version stays the same
	modelsRetry   = 30 * time.Minute
	modelsTimeout = 45 * time.Second
)

const (
	modelsTries      = 3 // signed-in people asked in turn before waiting modelsRetry
	modelsIdleRounds = 3 // rounds with nobody signed in before the list goes, as one failed check drops a sign-in
)

type engineModels struct {
	list    []agent.ModelInfo
	version string // the program's, when it listed them
	at      time.Time
	failed  time.Time // the last ask that failed, zero after one that didn't
	idle    int       // rounds in a row with nobody signed in
}

// listModels asks each engine's program its models when its version changed or modelsEvery passed, as the signed-in
// people with the lowest IDs in turn, and reports whether what the heartbeats send changed. Only full rounds count
// towards modelsIdleRounds, as rechecks after a sign-in terminal come at any rate.
func (r *Runner) listModels(ctx context.Context, fullRound bool) bool {
	sb, ok := r.sandbox.(ReviewSandbox)
	if !ok {
		return false
	}
	changed := false
	for _, name := range slices.Sorted(maps.Keys(r.engineMap())) {
		e := r.engineMap()[name]
		lister, ok := e.(ModelLister)
		if !ok || r.acpPending(name) {
			continue
		}
		version := e.Info().Version
		r.mu.Lock()
		var people []int64
		for k, c := range r.connections {
			if k.engine == name && c.Connected {
				people = append(people, k.person)
			}
		}
		m := r.models[name]
		now := time.Now()
		if m != nil && len(people) == 0 {
			if !fullRound {
				r.mu.Unlock()
				continue
			}
			if m.idle++; m.idle >= modelsIdleRounds {
				delete(r.models, name)
				changed = changed || len(m.list) > 0
			}
		} else if m != nil {
			m.idle = 0
		}
		due := m == nil || m.version != version || now.Sub(m.at) >= modelsEvery
		if m != nil && !m.failed.IsZero() && now.Sub(m.failed) < modelsRetry {
			due = false
		}
		r.mu.Unlock()
		if len(people) == 0 || !due {
			continue
		}
		slices.Sort(people)
		list, err := r.askModels(ctx, sb, lister, name, people[:min(len(people), modelsTries)])
		if ctx.Err() != nil {
			return changed
		}
		r.mu.Lock()
		prev := r.models[name]
		if err != nil {
			m = &engineModels{failed: time.Now()}
			if prev != nil {
				m.list, m.version, m.at = prev.list, prev.version, prev.at
			}
			r.log.Warn("list an engine's models", "engine", name, "err", err)
		} else {
			m = &engineModels{list: list, version: version, at: time.Now()}
			changed = changed || prev == nil || !slices.EqualFunc(prev.list, list, sameModel)
		}
		r.models[name] = m
		r.mu.Unlock()
	}
	return changed
}

func sameModel(a, b agent.ModelInfo) bool {
	return a.ID == b.ID && a.Name == b.Name && a.Default == b.Default && slices.Equal(a.Efforts, b.Efforts)
}

func (r *Runner) askModels(ctx context.Context, sb ReviewSandbox, lister ModelLister, engine string, people []int64) ([]agent.ModelInfo, error) {
	var errs []error
	for _, person := range people {
		askCtx, cancel := context.WithTimeout(ctx, modelsTimeout)
		list, err := lister.ListModels(askCtx, func(ctx context.Context, args ...string) (*Process, error) {
			if p, ok := sb.(ProbeSandbox); ok {
				return p.StartProbe(ctx, person, io.Discard, engine, args...)
			}
			return sb.StartReview(ctx, person, io.Discard, engine, args...)
		})
		cancel()
		if list = agent.CleanModels(list); err == nil && len(list) > 0 {
			return list, nil
		}
		errs = append(errs, cmp.Or(err, errors.New("it listed no models")))
		if ctx.Err() != nil {
			break
		}
	}
	return nil, errors.Join(errs...)
}

// withModels adds the models the engines' programs listed, within MaxHostModelsBytes, and their efforts.
func (r *Runner) withModels(engines []agent.EngineInfo) {
	r.mu.Lock()
	defer r.mu.Unlock()
	room := agent.MaxHostModelsBytes
	for i := range engines {
		m := r.models[engines[i].Name]
		if m == nil || len(m.list) == 0 {
			continue
		}
		list := agent.CleanModelsWithin(m.list, min(room, agent.MaxEngineModelsBytes))
		if len(list) == 0 {
			continue
		}
		room -= agent.ModelsSize(list)
		engines[i].Models = list
		if efforts := agent.ModelEfforts(list); len(efforts) > 0 {
			engines[i].Efforts = efforts
		}
	}
}
