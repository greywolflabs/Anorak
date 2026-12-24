// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/journal"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"

	"github.com/google/uuid"
	"xorm.io/builder"
)

// AgentError is a refused agents operation, with the HTTP status and code docs/anorak/agents.md gives it. Its message
// never repeats request content. A stale refusal carries the current value the client must act on.
type AgentError struct {
	Status     int
	Code       string
	Msg        string
	Current    map[string]any
	ConnectURL string // where the person connects the engine the refusal is about
	Group      string // the group of what agents may do a push token's write was refused for
}

func (e *AgentError) Error() string { return e.Code + ": " + e.Msg }

func agentErr(status int, code, format string, args ...any) *AgentError {
	return &AgentError{Status: status, Code: code, Msg: fmt.Sprintf(format, args...)}
}

var (
	errAgentsNotFound = agentErr(http.StatusNotFound, "not_found", "no such task")
	errAgentsBusy     = agentErr(http.StatusServiceUnavailable, "busy", "the task's journal kept moving, try again")
	errAgentsDamaged  = agentErr(http.StatusConflict, "damaged", "the task's journal is damaged and takes no more writes")
)

// The server digest of docs/anorak/agents.md: keyed, so short secrets in a message cannot be guessed from it.
func serverDigest(parts ...string) string {
	key := sha256.Sum256([]byte("anorak-agents-digest\x00" + setting.SecretKey))
	mac := hmac.New(sha256.New, key[:])
	for _, part := range parts {
		_ = binary.Write(mac, binary.BigEndian, uint64(len(part))) // length-prefixed, so parts cannot run together
		mac.Write([]byte(part))
	}
	return hex.EncodeToString(mac.Sum(nil))
}

func newAgentID() string {
	return uuid.Must(uuid.NewV7()).String()
}

func agentNow() time.Time {
	return time.Now().UTC().Truncate(time.Millisecond)
}

// AgentPublisher sends durable events to live subscribers.
type AgentPublisher interface {
	PublishAgentEvents(ctx context.Context, repoID, index int64, events []agent.Envelope) error
}

var agentPublisher AgentPublisher = pubsubPublisher{}

// publishAgentTask publishes every event after published_seq in order, then moves published_seq to the head with a
// compare-and-swap, so it only ever covers a contiguous run of published events. A failure leaves it where it was.
func publishAgentTask(ctx context.Context, repo *repo_model.Repository, j *agentJournal, task *anorak_model.AgentTask) error {
	from := task.PublishedSeq
	if from >= task.HeadSeq {
		return nil
	}
	events, err := unpublishedEvents(ctx, j, task, from)
	if err != nil {
		return err
	}
	if err := agentPublisher.PublishAgentEvents(ctx, repo.ID, task.Index, events); err != nil {
		return err
	}
	pushHistoryTaskEvents(task, events)
	publishAgentTasks(listedBy(ctx, repo, task, events)...)
	n, err := db.GetEngine(ctx).Table(new(anorak_model.AgentTask)).Where("id = ? AND published_seq = ?", task.ID, from).
		NoAutoTime().Update(map[string]any{"published_seq": task.HeadSeq}) // the projection dated what changed, if anything did
	if err == nil && n == 1 && task.Status == agent.StatusRunning && slices.ContainsFunc(events, func(e agent.Envelope) bool { return e.Kind == agent.KindToolCall }) {
		notifyActivity(task.DriverID, task.CreatorID, repo.OwnerID)
	}
	return err
}

// listedBy are the people whose lists events change: the homes most likely listing the task hear of a new state, or a
// sub-agent starting or ending; others catch up on their next refresh
func listedBy(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, events []agent.Envelope) []int64 {
	var users []int64
	for i := range events {
		if _, changes, _ := agent.TriggerOf(&events[i]); changes || events[i].Kind == agent.KindTaskRenamed || notices(task, &events[i]) { // someone else's comment marks it unread
			users = append(users, task.DriverID, task.CreatorID, repo.OwnerID) // an organization's topic has no listener
		}
		var takeover agent.TaskTakeover
		if events[i].Kind == agent.KindTaskTakeover && json.Unmarshal(events[i].Data, &takeover) == nil {
			users = append(users, takeover.FromUserID)
		}
	}
	if len(users) == 0 {
		if moved, err := movesSubAgents(ctx, task, events); moved || err != nil {
			logAgentError("sub-agents", repo, task.Index, err)
			users = append(users, task.DriverID, task.CreatorID, repo.OwnerID) // a failed look costs one refresh, not a stale count
		}
	}
	slices.Sort(users)
	return slices.Compact(users)
}

// unpublishedEvents are every event of the task after seq from through its head; fewer is an error, never a skip.
func unpublishedEvents(ctx context.Context, j *agentJournal, task *anorak_model.AgentTask, from int64) ([]agent.Envelope, error) {
	for range maxJournalResolves {
		events, err := unpublishedEventsOnce(ctx, j, task, from)
		if err == nil || !errors.Is(err, journal.ErrDamaged) {
			return events, err
		}
		if moved, movedErr := j.moved(ctx); movedErr != nil || !moved {
			return nil, cmp.Or(movedErr, err)
		}
	}
	return nil, errAgentsBusy
}

func unpublishedEventsOnce(ctx context.Context, j *agentJournal, task *anorak_model.AgentTask, from int64) ([]agent.Envelope, error) {
	since, sinceSeq, err := unpublishedStart(ctx, j, task, from)
	if err != nil {
		return nil, err
	}
	commits, err := j.read(ctx, task.Index, since, sinceSeq)
	if err != nil {
		return nil, err
	}
	var events []agent.Envelope
	for _, c := range commits {
		for _, e := range c.Events {
			if e.Seq > from && e.Seq <= task.HeadSeq {
				events = append(events, e)
			}
		}
	}
	for i, e := range events {
		if e.Seq != from+1+int64(i) {
			return nil, fmt.Errorf("%w: the journal skips event %d", journal.ErrDamaged, from+1+int64(i))
		}
	}
	if int64(len(events)) != task.HeadSeq-from {
		return nil, fmt.Errorf("%w: the journal holds events through %d of the task's %d", journal.ErrDamaged, from+int64(len(events)), task.HeadSeq)
	}
	return events, nil
}

// newTaskSanitizer redacts the task's exact secrets and every rule; a nil task is one being created.
func newTaskSanitizer(ctx context.Context, task *anorak_model.AgentTask) (*agent.Sanitizer, error) {
	var secrets []string
	if task != nil {
		var err error
		if secrets, err = agentTaskSecrets(ctx, task); err != nil {
			return nil, err
		}
	}
	return NewAgentSanitizer(secrets...)
}

// unpublishedStart is where to read the journal from to get every event after seq from: the parent of the commit that
// holds from+1, so a long task is not read from its root on every write.
func unpublishedStart(ctx context.Context, j *agentJournal, task *anorak_model.AgentTask, from int64) (string, int64, error) {
	first, has, err := db.Get[anorak_model.AgentEvent](ctx, builder.Eq{"task_id": task.ID, "seq": from + 1})
	if err != nil || !has {
		return "", 0, err
	}
	var batchStart int64
	if _, err := db.GetEngine(ctx).Table(first).Where("task_id = ? AND `commit` = ?", task.ID, first.Commit).Select("MIN(seq)").Get(&batchStart); err != nil {
		return "", 0, err
	}
	if batchStart <= 1 {
		return "", 0, nil
	}
	repo, err := j.facade(ctx)
	if err != nil {
		return "", 0, err
	}
	parent, _, runErr := gitcmd.NewCommand("rev-parse", "--verify").AddDynamicArguments(first.Commit + "^").WithRepo(repo).RunStdString(ctx)
	if runErr != nil {
		return "", 0, runErr
	}
	return strings.TrimSpace(parent), batchStart - 1, nil
}

func agentSig() *git.Signature {
	return user_model.NewGunterUser().NewGitSig()
}

func logAgentError(what string, repo *repo_model.Repository, index int64, err error) {
	if err != nil && !errors.Is(err, context.Canceled) {
		log.Error("%s agents %s %s#%d: %v", logPrefix, what, repo.FullName(), index, err)
	}
}
