// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/log"
	"gitea.dev/modules/util"
)

// maxLoopDepth is how many node writes or finished runs in a row may start pipelines: a run started by an event a
// node's write or a finished run caused is one deeper than that run, and one past this isn't started.
const maxLoopDepth = 3

// pushCause finds the run whose tool node moved ref from oldSHA to sha as the pusher, 0 when none did.
func pushCause(ctx context.Context, repo *repo_model.Repository, pusher *user_model.User, ref git.RefName, oldSHA, sha string) func() (int64, error) {
	return sync.OnceValues(func() (int64, error) {
		if pusher == nil {
			return 0, nil
		}
		if !isRealCommitID(oldSHA) {
			oldSHA = "" // a new branch
		}
		c, err := anorak_model.FindNodeToolCallCause(ctx, repo.ID, pusher.ID, ref.String(), oldSHA, sha)
		if err != nil || c == nil {
			return 0, err
		}
		return c.RunID, nil
	})
}

// openedCause finds the run whose node's tool opened the issue or pull request, 0 when none did.
func openedCause(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, tool string, issueID int64) func() (int64, error) {
	return sync.OnceValues(func() (int64, error) {
		c, err := anorak_model.FindNodeToolCallByWritten(ctx, repo.ID, tool, issueID)
		if err != nil || c == nil || doer == nil || c.ActorID != doer.ID {
			return 0, err
		}
		return c.RunID, nil
	})
}

// runningCallCause finds the run whose node's tool call, still running as doer, wrote to the issue or pull request
// writtenID: the event fires inside that call. 0 when none is.
func runningCallCause(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, tool string, writtenID int64) func() (int64, error) {
	return sync.OnceValues(func() (int64, error) {
		if doer == nil {
			return 0, nil
		}
		c, err := anorak_model.FindRunningNodeToolCall(ctx, repo.ID, doer.ID, tool, writtenID)
		if err != nil || c == nil {
			return 0, err
		}
		return c.RunID, nil
	})
}

// firstCause is the first of causes that finds a run.
func firstCause(causes ...func() (int64, error)) func() (int64, error) {
	return sync.OnceValues(func() (int64, error) {
		for _, cause := range causes {
			if id, err := cause(); err != nil || id != 0 {
				return id, err
			}
		}
		return 0, nil
	})
}

// loopChain is the run whose node caused an event, and the pipeline files of it and the runs that caused it.
type loopChain struct {
	cause *anorak_model.Run
	files []loopFile
}

type loopFile struct {
	ciRepoID int64
	path     string
}

func loadLoopChain(ctx context.Context, runID int64) (*loopChain, error) {
	chain := &loopChain{}
	for id := runID; id != 0 && len(chain.files) <= maxLoopDepth; {
		run, err := anorak_model.GetRun(ctx, id)
		if errors.Is(err, util.ErrNotExist) {
			break
		} else if err != nil {
			return nil, err
		}
		if chain.cause == nil {
			chain.cause = run
		}
		chain.files = append(chain.files, loopFile{run.CIRepoID, run.PipelinePath})
		id = run.CausedByRunID
	}
	return chain, nil // no cause when the run is gone
}

// refusal says why the chain may not start file, "" when it may.
func (ch *loopChain) refusal(ciRepoID int64, file string) string {
	if depth := ch.cause.Depth + 1; depth > maxLoopDepth {
		return fmt.Sprintf("Not started: this event is %d runs from one a person caused (loop guard: at most %d)", depth, maxLoopDepth)
	}
	if slices.Contains(ch.files, loopFile{ciRepoID, file}) {
		return fmt.Sprintf("Not started: run #%d caused this event, and %s already ran in that chain (loop guard)", ch.cause.ID, file)
	}
	return ""
}

// guardLoops ties each request of an event a tool node's write caused to that node's run, and refuses the ones that
// would start a pipeline file again in the same chain, or go past maxLoopDepth.
func guardLoops(ctx context.Context, repo *repo_model.Repository, e *matchEvent, requests []*RunRequest) {
	if e.cause == nil || len(requests) == 0 {
		return
	}
	runID, err := e.cause()
	var chain *loopChain
	if err == nil && runID != 0 {
		chain, err = loadLoopChain(ctx, runID)
	}
	if err != nil { // fails closed: a run it can't check could be a loop
		log.Error("%s loop guard: what caused the %s event in %s: %v", logPrefix, e.typ, repo.FullName(), err)
		for _, req := range requests {
			req.LoopGuard = "Not started: the loop guard couldn't check what caused this event; push again or re-run it"
		}
		return
	}
	if chain == nil || chain.cause == nil {
		return
	}
	for _, req := range requests {
		req.Cause = chain.cause
		file, err := runFile(req.Stages)
		if req.Err != nil || err != nil || req.CIRepo == nil {
			continue
		}
		if req.LoopGuard = chain.refusal(req.CIRepo.ID, file); req.LoopGuard != "" {
			log.Info("%s event=LoopGuard repo=%s event=%s sha=%s trigger=%d cause_run=%d: %s", logPrefix, repo.FullName(), e.typ, e.sha, req.TriggerID, chain.cause.ID, req.LoopGuard)
		}
	}
}
