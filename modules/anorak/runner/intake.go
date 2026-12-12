// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"regexp"
	"slices"

	"gitea.dev/modules/anorak/agent"
)

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// entryID is an entry's full identity: its key, generation and quarantine, so a quarantined folder is never taken for
// the live folder with the same key, and nothing that changes, such as being blocked.
type entryID = agent.InventoryIdentity

func idOf(r agent.WorkspaceReport, quarantine string) entryID {
	return agent.InventoryEntry{WorkspaceReport: r, Quarantine: quarantine}.Identity()
}

// unbound is the workspaces a format-2 report may name: none bound to a save, which only protocol 3 can speak of, and
// none when the inventory that says which are bound couldn't be read.
func unbound(all []agent.WorkspaceReport, inventory []InventoryEntry, inventoryErr bool) []agent.WorkspaceReport {
	if inventoryErr {
		return nil
	}
	bound := map[agent.WorkspaceReport]bool{}
	for _, e := range inventory {
		if e.Operation != "" && e.Quarantine == "" {
			bound[e.WorkspaceReport] = true
		}
	}
	return slices.DeleteFunc(slices.Clone(all), func(w agent.WorkspaceReport) bool { return bound[w] })
}

// answer is what the server's answer asks of one entry: a save, or a removal.
type answer struct {
	save   *agent.SaveOrder
	remove *agent.WorkspaceRemoval
}

func (a answer) same(b answer) bool {
	switch {
	case a.save != nil && b.save != nil:
		return *a.save == *b.save
	case a.remove != nil && b.remove != nil:
		x, y := *a.remove, *b.remove
		return x.WorkspaceReport == y.WorkspaceReport && x.Quarantine == y.Quarantine && x.Reason == y.Reason && x.Operation == y.Operation &&
			(x.Disposition == nil) == (y.Disposition == nil) && (x.Disposition == nil || *x.Disposition == *y.Disposition)
	}
	return false
}

// intake acts on a heartbeat's answer, only for what that heartbeat reported, by full identity. Everything is checked
// before anything is done: an entry asked two different things, or an operation named for two entries, gets nothing.
// The server's word to remove goes first, kept on its record, then the cleanups of today's reasons, then the saves to
// bind. Saves, saved removals and the removal of mirrors and quarantined folders need protocol 3 and a sandbox that
// saves; anything else is logged and left.
func (r *Runner) intake(ctx context.Context, sent *agent.HeartbeatRequest, cfg *agent.RunnerConfig) {
	reported := map[entryID]InventoryEntry{}
	for _, e := range sent.Inventory {
		reported[e.Identity()] = e
	}
	for _, w := range sent.Workspaces {
		reported[idOf(w, "")] = InventoryEntry{WorkspaceReport: w}
	}
	var ids []entryID // in the answer's order
	answers, ops, conflict := map[entryID][]answer{}, map[string]entryID{}, map[entryID]bool{}
	note := func(id entryID, a answer, op string) {
		if _, ok := reported[id]; !ok {
			r.logAnswer("an answer for nothing this heartbeat reported, left", id, a)
			return
		}
		if slices.ContainsFunc(answers[id], a.same) {
			return
		}
		if len(answers[id]) == 0 {
			ids = append(ids, id)
		} else {
			conflict[id] = true
		}
		answers[id] = append(answers[id], a)
		if op != "" {
			if other, ok := ops[op]; ok && other != id {
				conflict[id], conflict[other] = true, true
			}
			ops[op] = id
		}
	}
	for i := range cfg.Save {
		note(idOf(cfg.Save[i].Subject, cfg.Save[i].Quarantine), answer{save: &cfg.Save[i]}, cfg.Save[i].Operation)
	}
	for i := range cfg.Remove {
		rm := &cfg.Remove[i]
		note(idOf(rm.WorkspaceReport, rm.Quarantine), answer{remove: rm}, rm.Operation)
	}

	saving := cfg.Protocol >= agent.ReportFormat3 && r.saves != nil
	var authorize []RemovalInstruction
	var cleanup []agent.WorkspaceRemoval
	var bind []agent.SaveOrder
	for _, id := range ids {
		a := answers[id][0]
		switch {
		case conflict[id]:
			r.logAnswer("contradictory answers for one entry, or one operation for two, left", id, a)
		case a.save != nil && saving && validOrder(*a.save, cfg.SaveLimits):
			bind = append(bind, *a.save)
		case a.remove != nil && legacyRemoval(*a.remove):
			cleanup = append(cleanup, *a.remove)
		case a.remove != nil && saving && keptRemoval(*a.remove):
			authorize = append(authorize, RemovalInstruction{Subject: reported[id], Reason: a.remove.Reason, Operation: a.remove.Operation, Disposition: a.remove.Disposition})
		default:
			r.logAnswer("an answer this host can't take, left", id, a)
		}
	}
	for _, inst := range authorize {
		if err := r.saves.authorize(ctx, inst); err != nil {
			r.log.Warn("keep the server's word to remove", "person", inst.Subject.Person, "repo", inst.Subject.Repo, "kind", inst.Subject.Kind,
				"task", inst.Subject.Task, "gen", inst.Subject.Gen, "quarantine", inst.Subject.Quarantine, "reason", inst.Reason, "err", err)
		}
	}
	r.removeWorkspaces(ctx, cleanup)
	for _, o := range bind {
		if err := r.saves.instruct(ctx, SaveInstruction{Subject: o.Subject, Quarantine: o.Quarantine, Reason: o.Reason, Operation: o.Operation}, o.Token, *cfg.SaveLimits); err != nil {
			r.log.Warn("bind a save", "person", o.Subject.Person, "repo", o.Subject.Repo, "kind", o.Subject.Kind, "task", o.Subject.Task,
				"gen", o.Subject.Gen, "operation", o.Operation, "err", err)
		}
	}
}

// logAnswer logs an answer left alone by what it names, never its token.
func (r *Runner) logAnswer(msg string, id entryID, a answer) {
	what := "save"
	if a.remove != nil {
		what = string(a.remove.Reason)
	}
	r.log.Warn(msg, "person", id.Person, "repo", id.Repo, "kind", id.Kind, "task", id.Task, "gen", id.Gen, "quarantine", id.Quarantine, "answer", what)
}

// validOrder is a save the host can bind: a valid subject and reason, its operation and token, and the server's limits.
// Only a cleared save is of a quarantined folder, or of a mirror no one could be told of.
func validOrder(o agent.SaveOrder, limits *agent.SaveLimits) bool {
	cleared := o.Reason == agent.SaveCleared
	subject := agent.ValidSaveSubject(o.Subject) || cleared && agent.ValidClearedSubject(o.Subject)
	return subject && (o.Quarantine == "" || cleared) && o.Reason.Valid() && agent.ValidOperation(o.Operation) && o.Token != "" &&
		limits != nil && limits.MaxSize > 0 && limits.MaxObjectSize > 0
}

// legacyRemoval is one of today's removals of a plain workspace, which cleanup takes as it always has.
func legacyRemoval(rm agent.WorkspaceRemoval) bool {
	if rm.Quarantine != "" || rm.Operation != "" || rm.Disposition != nil {
		return false
	}
	switch rm.Reason {
	case agent.RemovalTaskDone:
		return rm.Kind == agent.WorkspaceBuild || rm.Kind == agent.WorkspacePlan
	case agent.RemovalRepoDeleted:
		return rm.Kind != agent.WorkspaceMirror
	}
	return false
}

// keptRemoval is a removal the host keeps on its record before acting: a save's, naming its receipt, or a deleted
// repo's mirror or quarantined folder.
func keptRemoval(rm agent.WorkspaceRemoval) bool {
	switch d := rm.Disposition; rm.Reason {
	case agent.RemovalSaved:
		bundle := d != nil && !d.Empty && d.SavedID > 0 && sha256Hex.MatchString(d.Checksum)
		empty := d != nil && d.Empty && d.SavedID == 0 && d.Checksum == ""
		return agent.ValidOperation(rm.Operation) && (bundle || empty) && d.Operation == rm.Operation
	case agent.RemovalRepoDeleted:
		return (rm.Kind == agent.WorkspaceMirror || rm.Quarantine != "") && rm.Operation == "" && rm.Disposition == nil
	}
	return false
}
