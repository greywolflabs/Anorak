// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
)

// The save of a same-files Work turn: the host's one commit, which the server puts on the project's main branch as the
// turn's end (docs/anorak/agents.md, "Same files: what a save may do").

// TurnSaveCall is a host's save call as its request has it.
type TurnSaveCall struct {
	Gen      int64
	Size     int64
	Checksum string
	Parts    func() (metadata, completed []byte, bundle io.Reader, err error)
}

// projectSaveData is what a save row's events are written from: the server's x.project.saved and the host's
// turn.completed.
type projectSaveData struct {
	Saved     agent.ProjectSaved `json:"saved"`
	Completed agent.RunnerEvent  `json:"completed"`
}

// stagedSave is a save's commit fetched into a temporary repository that borrows the project's objects, read before
// the repo's agent lock is taken.
type stagedSave struct {
	tmp       git.RepositoryFacade
	close     func()
	author    string // "name <email>" as the commit has them
	committer string
	task      string // its trailers' values
	turn      string
	files     agent.ProjectFiles
}

func errSaveMoved(head string) error {
	e := agentErr(http.StatusConflict, "moved", "the project's main branch moved: save on top of it")
	e.Current = map[string]any{"head": head}
	return e
}

// SaveProjectTurn takes a same-files Work turn's save: checks 1 to 7 of the spec, in its order.
func SaveProjectTurn(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, call TurnSaveCall) (*agent.TurnSaveResult, error) {
	repo, attempt, index, err := leaseTask(ctx, runner, attemptID)
	if err != nil {
		return nil, err
	}
	metaBytes, completedBytes, bundle, err := call.Parts()
	if err != nil {
		return nil, invalidSave("%v", err)
	}
	var meta agent.TurnSaveMetadata
	if json.Unmarshal(metaBytes, &meta) != nil || !agent.ValidObjectID(meta.Commit) || !agent.ValidObjectID(meta.Parent) || meta.Skipped < 0 {
		return nil, invalidSave("the metadata names the save's commit and its parent")
	}
	var completed agent.RunnerEvent
	if json.Unmarshal(completedBytes, &completed) != nil || completed.Kind != agent.KindTurnCompleted || completed.Turn != attempt.TurnID || !agent.ValidID(completed.ID) {
		return nil, invalidSave("the completed part is this turn's turn.completed")
	}
	if live, err := anorak_model.LiveProjectOp(ctx, attempt.TaskID); err != nil {
		return nil, err
	} else if live != nil && live.Attempt == attemptID { // this save cut off on the server: settle it first, as any write would
		if err := globallock.LockAndDo(ctx, anorak_model.AgentRepoLockKey(repo.ID), func(ctx context.Context) error {
			_, err := settleOnly(ctx, repo, index)
			return err
		}); err != nil {
			return nil, err
		}
	}
	if done, err := anorak_model.DoneSaveOf(ctx, attemptID); err != nil {
		return nil, err
	} else if done != nil { // a retry of a save the server took: its lease has ended since
		if done.RunnerID == runner.ID && done.Gen == call.Gen && done.Commit == meta.Commit {
			return &agent.TurnSaveResult{Commit: done.Commit}, nil
		}
		return nil, errFenced
	}
	staged, err := stageTurnSave(ctx, repo, call, meta, bundle)
	if err != nil {
		return nil, err
	}
	defer staged.close()
	var result *agent.TurnSaveResult
	err = globallock.LockAndDo(ctx, anorak_model.AgentRepoLockKey(repo.ID), func(ctx context.Context) error {
		result, err = saveTurnLocked(ctx, repo, runner, attempt, index, call.Gen, meta, completed, staged)
		return err
	})
	return result, err
}

// saveTurnLocked is checks 1, 2 and 4, the row, the push and the turn's end, under the repo's agent lock, which only
// orders them: the row and the fence decide.
func saveTurnLocked(ctx context.Context, repo *repo_model.Repository, runner *anorak_model.AgentRunner, attempt *anorak_model.AgentAttempt, index, gen int64,
	meta agent.TurnSaveMetadata, completed agent.RunnerEvent, staged *stagedSave,
) (*agent.TurnSaveResult, error) {
	var driver *user_model.User
	written, err := appendAgentTaskLocked(ctx, repo, index, func(task *anorak_model.AgentTask) (*writePlan, error) {
		if task == nil {
			return nil, errAgentsNotFound
		}
		if err := checkLease(ctx, task, runner.ID, attempt.AttemptID, gen); err != nil {
			return nil, err
		}
		if attempt.TurnID != task.TurnID {
			return nil, errFenced
		}
		var err error
		if driver, err = saveRefusal(ctx, repo, runner, task, staged); err != nil {
			return nil, err
		}
		head, err := revParseCommit(ctx, repo, git.BranchPrefix+repo.DefaultBranch)
		if err != nil {
			return nil, err
		}
		if head != meta.Parent {
			return nil, errSaveMoved(head)
		}
		if _, _, err := planRunnerEvents(ctx, repo, task, runner.ID, attempt.AttemptID, gen, []agent.RunnerEvent{completed}); err != nil {
			return nil, err // the turn's end must write once the commit is on the main branch, so it is checked before
		}
		return &writePlan{done: true}, nil
	})
	if err != nil {
		return nil, err
	}
	task := written.task
	data, err := json.Marshal(projectSaveData{
		Saved:     agent.ProjectSaved{Turn: task.TurnID, Attempt: attempt.AttemptID, Commit: meta.Commit, Parent: meta.Parent, Files: staged.files, Skipped: meta.Skipped},
		Completed: completed,
	})
	if err != nil {
		return nil, err
	}
	op := &anorak_model.ProjectOp{
		OpID: newAgentID(), Kind: anorak_model.ProjectOpSave, OwnerID: repo.OwnerID, RepoID: repo.ID, TaskID: task.ID, TaskIndex: index,
		DriverID: task.DriverID, Attempt: attempt.AttemptID, Gen: gen, RunnerID: runner.ID,
		Ref: git.BranchPrefix + repo.DefaultBranch, Commit: meta.Commit, Parent: meta.Parent, Data: string(data),
	}
	if err := anorak_model.ReserveProjectOp(ctx, op); errors.Is(err, anorak_model.ErrProjectOpLive) {
		return nil, errAgentsBusy // another process is saving or adding, so the lock was lost
	} else if err != nil {
		return nil, err
	}
	projectOpStep("reserved")
	ctx = context.WithoutCancel(ctx) // from here it ends by itself, also when the host hangs up
	out := pushProjectOp(ctx, staged.tmp, repo, driver, op)
	projectOpStep("pushed")
	if op, err = anorak_model.GetProjectOp(ctx, op.OpID); err != nil {
		return nil, err
	}
	if op == nil {
		return nil, errAgentsNotFound // the task went, and its rows with it
	}
	open := op.State == anorak_model.ProjectOpReserved || op.State == anorak_model.ProjectOpLanding
	switch {
	case out.moved && open: // git refused the ref update: nothing changed
		if _, err := dropProjectOp(ctx, op, anorak_model.ProjectOpMoved, nil, ""); err != nil {
			return nil, err
		}
		head, err := revParseCommit(ctx, repo, op.Ref)
		if err != nil {
			return nil, err
		}
		return nil, errSaveMoved(head)
	case out.refused && op.State == anorak_model.ProjectOpReserved && out.words != "":
		if _, err := dropProjectOp(ctx, op, anorak_model.ProjectOpProtected, nil, out.words); err != nil {
			return nil, err
		}
		return nil, agentErr(http.StatusForbidden, anorak_model.ProjectOpProtected, "%s", out.words)
	}
	if _, err := settleOnly(ctx, repo, index); err != nil { // a push cut off before the fence is dropped here, one past it written
		return nil, err
	}
	if op, err = anorak_model.GetProjectOp(ctx, op.OpID); err != nil {
		return nil, err
	}
	switch {
	case op == nil:
		return nil, errAgentsNotFound
	case op.State == anorak_model.ProjectOpDone:
		return &agent.TurnSaveResult{Commit: op.Commit}, nil
	case op.State == anorak_model.ProjectOpDropped:
		return nil, errFenced // the fence refused it, or it never reached the fence: the turn's work is still in its folder
	}
	return nil, errAgentsBusy
}

// saveRefusal is check 2 and the rest of check 3 that needs the task: nil, with the driver, for a save that may go on.
func saveRefusal(ctx context.Context, repo *repo_model.Repository, runner *anorak_model.AgentRunner, task *anorak_model.AgentTask, staged *stagedSave) (*user_model.User, error) {
	if project, err := anorak_model.IsProject(ctx, repo.ID); err != nil {
		return nil, err
	} else if !project {
		return nil, agentErr(http.StatusConflict, "not_a_project", "only a project's chats are saved")
	}
	turn, has, err := anorak_model.GetAgentTurn(ctx, task.TurnID)
	if err != nil || !has {
		return nil, cmp.Or[error](err, errFenced)
	}
	if task.WorkspaceMode != agent.WorkspaceSameFiles || turn.Mode != agent.PhaseBuild || !hostRunsSameFiles(runner) {
		return nil, invalidSave("only a same-files chat's Work turn is saved, by a host that runs same files")
	}
	driver, err := user_model.GetUserByID(ctx, task.DriverID)
	if err != nil {
		return nil, err
	}
	author := gitAuthor(driver)
	if author == nil {
		return nil, invalidSave("the driver's no-reply address isn't one git takes, so a save can't name them")
	}
	who := author.Name + " <" + author.Email + ">"
	if staged.author != who || staged.committer != who {
		return nil, invalidSave("a save's author and committer are its driver, %s", who)
	}
	if staged.task != strconv.FormatInt(task.Index, 10) || staged.turn != task.TurnID {
		return nil, invalidSave("a save's trailers name its chat and turn")
	}
	return driver, nil
}

// stageTurnSave is check 3 that needs no lock: the bundle's size and checksum as declared and within the limits, one
// commit on the parent, fetched with fsck's checks into a temporary repository that borrows the project's objects and
// never into the project.
func stageTurnSave(ctx context.Context, repo *repo_model.Repository, call TurnSaveCall, meta agent.TurnSaveMetadata, bundle io.Reader) (_ *stagedSave, err error) {
	if call.Size <= 0 || call.Size > setting.AnorakAgents.SavedWorkMaxSize {
		return nil, agentErr(http.StatusRequestEntityTooLarge, "too_large", "a save is at most %d bytes", setting.AnorakAgents.SavedWorkMaxSize)
	}
	dir, cleanup, err := setting.AppDataTempDir("anorak-saved-work").MkdirTempRandom("turn-save")
	if err != nil {
		return nil, err
	}
	defer cleanup()
	staged := filepath.Join(dir, "bundle")
	f, err := os.OpenFile(staged, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, hash), io.LimitReader(bundle, call.Size+1))
	switch {
	case err != nil:
		return nil, invalidSave("the upload broke off: %v", err)
	case n != call.Size || hex.EncodeToString(hash.Sum(nil)) != call.Checksum:
		return nil, invalidSave("the bundle doesn't match its declared size and checksum")
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	refs, prereqs, objectFormat, headerLen, err := agent.ReadBundleHeaderOn(f)
	switch {
	case err != nil:
		return nil, invalidSave("%v", err)
	case objectFormat != repo.ObjectFormatName:
		return nil, invalidSave("the bundle's objects are %s, the project's %s", objectFormat, repo.ObjectFormatName)
	case len(prereqs) != 1 || prereqs[0] != meta.Parent || len(refs) != 1 || refs[0].SHA != meta.Commit:
		return nil, invalidSave("a save's bundle brings its one commit and builds on its parent")
	}
	if _, err := f.Seek(headerLen, io.SeekStart); err != nil {
		return nil, err
	}
	checkCtx, cancel := context.WithTimeout(ctx, agentSaveVerifyTimeout)
	defer cancel()
	if err := agent.CheckPackSizes(checkCtx, f, map[string]int{"sha1": 20, "sha256": 32}[objectFormat], setting.AnorakAgents.SavedWorkMaxObjectSize); err != nil {
		if errors.Is(err, agent.ErrPackObjectTooLarge) {
			return nil, agentErr(http.StatusRequestEntityTooLarge, "too_large", "%v; SAVED_WORK_MAX_OBJECT_SIZE allows larger ones", err)
		}
		return nil, invalidSave("%v", err)
	}

	tmp, closeTmp, err := borrowingRepo(ctx, repo, "project-save")
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			closeTmp()
		}
	}()
	run := func(cmd *gitcmd.Command) (string, error) {
		out, stderr, err := cmd.WithRepo(tmp).RunStdString(checkCtx)
		switch {
		case err != nil && checkCtx.Err() != nil:
			return "", errSaveCheckTimeout
		case err != nil:
			return "", invalidSave("git refuses the save: %s", strings.TrimSpace(stderr))
		}
		return strings.TrimSpace(out), nil
	}
	fetch := gitcmd.NewCommand("fetch", "--quiet", "--no-tags", "--no-write-fetch-head")
	for _, kv := range [][2]string{
		{"core.hooksPath", os.DevNull},
		{"protocol.allow", "never"},
		{"protocol.file.allow", "always"},
		{"fetch.unpackLimit", "1"},
		{"transfer.fsckObjects", "true"}, // every object the bundle brings, and none of the project's
	} {
		fetch.AddConfig(kv[0], kv[1])
	}
	for _, id := range []string{"hasDot", "hasDotdot", "hasDotgit", "fullPathname", "emptyName"} {
		fetch.AddConfig("fetch.fsck."+id, "error")
	}
	if _, err := run(fetch.AddDynamicArguments(staged, refs[0].Name+":refs/save")); err != nil {
		return nil, err
	}
	line, err := run(gitcmd.NewCommand("rev-list", "--parents").AddDynamicArguments(meta.Commit, "^"+meta.Parent))
	if err != nil {
		return nil, err
	}
	if line != meta.Commit+" "+meta.Parent {
		return nil, invalidSave("a save is one commit whose only parent is %s", meta.Parent)
	}
	out := &stagedSave{tmp: tmp, close: closeTmp}
	header, err := run(gitcmd.NewCommand("cat-file", "commit").AddDynamicArguments(meta.Commit))
	if err != nil {
		return nil, err
	}
	head, message, _ := strings.Cut(header, "\n\n")
	for l := range strings.SplitSeq(head, "\n") {
		if who, ok := strings.CutPrefix(l, "author "); ok {
			out.author = signatureName(who)
		} else if who, ok := strings.CutPrefix(l, "committer "); ok {
			out.committer = signatureName(who)
		}
	}
	trailers, err := run(gitcmd.NewCommand("interpret-trailers", "--parse", "--no-divider").WithStdinBytes([]byte(message + "\n")))
	if err != nil {
		return nil, err
	}
	for l := range strings.SplitSeq(trailers, "\n") {
		key, value, _ := strings.Cut(l, ": ")
		switch key {
		case agent.TaskCommitTrailer:
			out.task = cmpString(out.task, value)
		case agent.TurnSaveCommitTrailer:
			out.turn = cmpString(out.turn, value)
		}
	}
	status, err := run(gitcmd.NewCommand("diff-tree", "-r", "-z", "--name-status", "--no-renames").AddDynamicArguments(meta.Parent, meta.Commit))
	if err != nil {
		return nil, err
	}
	if out.files = countFiles(status); out.files == (agent.ProjectFiles{}) {
		return nil, invalidSave("a save changes something")
	}
	return out, nil
}

// cmpString is a trailer's value, or "!" once two disagree, which matches nothing.
func cmpString(was, value string) string {
	if was != "" && was != value {
		return "!"
	}
	return value
}

// signatureName is "name <email>" of a commit header's "name <email> time zone".
func signatureName(who string) string {
	if i := strings.LastIndex(who, "> "); i >= 0 {
		return who[:i+1]
	}
	return who
}

// writeProjectSaved writes a landed save row's x.project.saved, once, and its turn.completed, unless the turn was stopped
// or taken over since the fence: then the turn's end is the stop's.
func writeProjectSaved(ctx context.Context, repo *repo_model.Repository, index int64, op *anorak_model.ProjectOp) error {
	var d projectSaveData
	if err := json.Unmarshal([]byte(op.Data), &d); err != nil {
		return err
	}
	_, err := appendAgentTaskAs(ctx, repo, index, op.OpID, func(task *anorak_model.AgentTask) (*writePlan, error) {
		if task == nil {
			return &writePlan{done: true}, nil
		}
		var events []agent.Envelope
		id := derivedEventID(fmt.Appendf(nil, "x.project.saved\x00%d\x00%d\x00%s", op.RepoID, op.TaskIndex, op.Attempt))
		if _, has, err := anorak_model.GetAgentEventByKey(ctx, task.ID, id); err != nil {
			return nil, err
		} else if !has {
			data, err := json.Marshal(d.Saved)
			if err != nil {
				return nil, err
			}
			events = append(events, agent.Envelope{ID: id, Kind: agent.KindProjectSaved, Actor: agent.Actor{Type: agent.ActorSystem}, Data: data})
		}
		live, err := saveTurnLive(ctx, task, op, d.Completed)
		if err != nil {
			return nil, err
		}
		var private []*anorak_model.AgentPrivateEvent
		if live {
			ended, hidden, err := planRunnerEvents(ctx, repo, task, op.RunnerID, op.Attempt, op.Gen, []agent.RunnerEvent{d.Completed})
			if err != nil {
				return nil, err
			}
			events, private = append(events, ended...), hidden
		}
		if len(events) == 0 {
			return &writePlan{done: true}, nil
		}
		return &writePlan{events: events, private: private}, nil
	})
	return err
}

// saveTurnLive reports whether a landed save's turn.completed is still the turn's end: the lease was live at the fence,
// which is the moment that counts, so its clock running out since doesn't matter; a stop or a takeover since does.
func saveTurnLive(ctx context.Context, task *anorak_model.AgentTask, op *anorak_model.ProjectOp, completed agent.RunnerEvent) (bool, error) {
	if _, has, err := anorak_model.GetAgentEventByKey(ctx, task.ID, completed.ID); err != nil || has {
		return false, err
	}
	lease, has, err := anorak_model.GetAgentLease(ctx, task.ID)
	if err != nil || !has {
		return false, err
	}
	return lease.AttemptID == op.Attempt && lease.Gen == op.Gen && (lease.State == anorak_model.LeaseActive || lease.State == anorak_model.LeaseExpiring) &&
		task.PendingStop == "" && task.TurnID == completed.Turn && task.Status.IsActive(), nil
}

// landSave is the fence of a save's push: in one transaction the row moves from reserved to landing and the attempt's
// lease is renewed by a renewal's own conditional update. Either changing nothing refuses the push, and the row is
// dropped, so that push can never land later.
func landSave(ctx context.Context, op *anorak_model.ProjectOp) (refusal string, err error) {
	task, has, err := db.GetByID[anorak_model.AgentTask](ctx, op.TaskID)
	if err != nil {
		return "", err
	}
	if !has || task.WorkspaceMode != agent.WorkspaceSameFiles {
		return "this chat isn't saved to the project", nil
	}
	errNoFence := errors.New("fenced")
	err = db.WithTx(ctx, func(ctx context.Context) error {
		if ok, err := op.Move(ctx, anorak_model.ProjectOpLanding, nil); err != nil || !ok {
			return cmp.Or[error](err, errNoFence)
		}
		if n, err := renewLeaseRow(ctx, op.TaskID, op.RunnerID, op.Attempt, op.Gen, time.Now().Add(agent.LeaseTTL).Truncate(time.Millisecond)); err != nil || n == 0 {
			return cmp.Or[error](err, errNoFence)
		}
		return nil
	})
	if !errors.Is(err, errNoFence) {
		return "", err
	}
	return "the chat's turn ended before its work was saved", nil // LandProjectOp drops the row
}
