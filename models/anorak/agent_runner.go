// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"

	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/timeutil"

	"github.com/google/uuid"
	"xorm.io/builder"
)

// HostLevel is who an agent host belongs to, and so which repos may use it.
type HostLevel string

const (
	HostLevelInstance HostLevel = "instance" // any repo
	HostLevelOrg      HostLevel = "org"      // the organization's repos
	HostLevelRepo     HostLevel = "repo"     // that repo
	// HostLevelPersonal marks a host or token from before hosts were shared, which is refused.
	HostLevelPersonal HostLevel = "personal"
	// HostLevelPerson is a person's own host in a container on a multi-user server, which only the server makes and
	// which serves its owner only (OwnerID).
	HostLevelPerson HostLevel = "person"
)

// HostState is where a host stands in its life.
type HostState string

const (
	HostActive   HostState = "active"
	HostRetiring HostState = "retiring" // removed: it finishes what it holds, takes nothing new, then goes
)

// MarkAgentHostRetiring starts the host's retirement, in the caller's transaction, under the host's lock: it takes no
// new work from then on, and the active tasks whose lease it holds, active or expiring, are marked to stop with host_retired, for the write
// path to stop. A host already retiring keeps its retirement. It answers the retirement's ID.
func MarkAgentHostRetiring(ctx context.Context, hostID int64, retirementID string) (string, error) {
	// the host's row first, as every change to its rows starts, so a scope's deletion beside a removal, a finalization or
	// a forget never waits on them the other way round; whoever comes second sees the first one's retirement
	if _, err := db.GetEngine(ctx).Table(new(AgentRunner)).ID(hostID).Update(map[string]any{"updated_unix": timeutil.TimeStampNow()}); err != nil {
		return "", err
	}
	host, has, err := db.GetByID[AgentRunner](ctx, hostID)
	if err != nil || !has { // or it finished, or was forgotten, meanwhile
		return "", cmp.Or(err, ErrAgentHostGone)
	}
	if host.State == HostRetiring {
		return host.RetirementID, nil
	}
	host.State, host.RetirementID, host.RetiringUnix = HostRetiring, retirementID, timeutil.TimeStampNow()
	if _, err := db.GetEngine(ctx).ID(hostID).Cols("state", "retirement_id", "retiring_unix").Update(host); err != nil {
		return "", err
	}
	if err := db.Insert(ctx, &AgentHostRetirement{HostID: hostID, RetirementID: retirementID}); err != nil {
		return "", err
	}
	// an expiring lease's turn is still the host's until its lease.lost is written, which the stop then replaces
	held := builder.Select("task_id").From("anorak_agent_lease").Where(builder.Eq{"runner_id": hostID}.And(builder.In("state", LeaseActive, LeaseExpiring)))
	_, err = db.GetEngine(ctx).Table(new(AgentTask)).Where(builder.In("id", held)).
		And("pending_stop = '' AND status IN (?, ?, ?)", agent.StatusQueued, agent.StatusRunning, agent.StatusNeedsYou).
		Update(map[string]any{"pending_stop": StopHostRetired})
	return retirementID, err
}

// RetireAgentHostsInTx starts the retirement of the hosts cond selects, in the caller's transaction, which deletes
// their organization or repo: each finishes what it holds before it goes, under a retirement of its own. Their turns in
// the scope go with it; one elsewhere is marked to stop, which the write path writes.
func RetireAgentHostsInTx(ctx context.Context, cond builder.Cond) error {
	var ids []int64
	if err := db.GetEngine(ctx).Table(new(AgentRunner)).Where(cond).Cols("id").Find(&ids); err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := MarkAgentHostRetiring(ctx, id, uuid.Must(uuid.NewV7()).String()); err != nil && !errors.Is(err, ErrAgentHostGone) {
			return err
		}
	}
	return nil
}

// StopHostRetired is the reason a retiring host's turns are stopped with.
const StopHostRetired = "host_retired"

// HostScope is the level a host or registration token belongs to.
type HostScope struct {
	Level   HostLevel
	OwnerID int64 // the organization, at HostLevelOrg; the person, at HostLevelPerson
	RepoID  int64 // the repo, at HostLevelRepo
}

// Cond selects the hosts or tokens of the scope.
func (s HostScope) Cond() builder.Cond {
	return builder.Eq{"level": s.Level, "owner_id": s.OwnerID, "repo_id": s.RepoID}
}

// HostScopeLockKey is the lock that serializes a scope's registration tokens, its hosts' registrations and its
// deletion, so no host registers for an organization or repo being deleted. Take it before any transaction.
func HostScopeLockKey(s HostScope) string {
	return fmt.Sprintf("anorak_agents_runner_tokens_%s_%d_%d", s.Level, s.OwnerID, s.RepoID)
}

// Scope is the level the host belongs to.
func (r *AgentRunner) Scope() HostScope {
	return HostScope{Level: r.Level, OwnerID: r.OwnerID, RepoID: r.RepoID}
}

// AgentRunnerToken is a single-use registration token for a host of its scope. Registering deletes it.
type AgentRunnerToken struct {
	ID          int64              `xorm:"pk autoincr"`
	OwnerID     int64              `xorm:"INDEX NOT NULL"`
	RepoID      int64              `xorm:"INDEX NOT NULL DEFAULT 0"`
	Level       HostLevel          `xorm:"VARCHAR(16) NOT NULL DEFAULT 'personal'"`
	TokenHash   string             `xorm:"VARCHAR(64) UNIQUE NOT NULL"` // SHA-256 is enough for a random token, and lets it be looked up
	ExpiresUnix timeutil.TimeStamp `xorm:"INDEX NOT NULL"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (*AgentRunnerToken) TableName() string { return "anorak_agent_runner_token" }

func (t *AgentRunnerToken) Scope() HostScope {
	return HostScope{Level: t.Level, OwnerID: t.OwnerID, RepoID: t.RepoID}
}

func HashRunnerRegistrationToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// AgentHostUser is one person a host's sandbox maps to an OS user, from the host's latest report, with that account's
// UID: OSUIDUnknown from a report that didn't say, -1 from one that couldn't resolve it.
type AgentHostUser struct {
	ID     int64  `xorm:"pk autoincr"`
	HostID int64  `xorm:"UNIQUE(host_user) NOT NULL"`
	UserID int64  `xorm:"UNIQUE(host_user) INDEX NOT NULL"`
	OSUser string `xorm:"VARCHAR(32) NOT NULL DEFAULT ''"`
	OSUID  int    `xorm:"NOT NULL DEFAULT -2"`
}

// OSUIDUnknown is the UID of a person a format-2 report maps, which names no UIDs.
const OSUIDUnknown = -2

func (*AgentHostUser) TableName() string { return "anorak_agent_host_user" }

// SetAgentHostUsers replaces the people a host maps with its new report, which the caller validated, and records when
// it came and in which format, together.
func SetAgentHostUsers(ctx context.Context, host *AgentRunner, users []agent.HostUser, format int) error {
	_, err := ReplaceAgentHostUsers(ctx, host, users, format)
	return err
}

// ReplaceAgentHostUsers is SetAgentHostUsers, reporting whether the set of people the host maps changed. An
// unchanged report leaves the people's rows as they are.
func ReplaceAgentHostUsers(ctx context.Context, host *AgentRunner, users []agent.HostUser, format int) (changed bool, err error) {
	err = db.WithTx(ctx, func(ctx context.Context) error {
		// the host's row first, which a deletion also writes: a report racing one finds the host gone, or is deleted with it
		host.UsersUnix, host.UsersFormat = timeutil.TimeStampNow(), format
		if _, err := db.GetEngine(ctx).ID(host.ID).Cols("users_unix", "users_format").NoAutoTime().Update(host); err != nil {
			return err
		}
		if exists, err := db.Exist[AgentRunner](ctx, builder.Eq{"id": host.ID}); err != nil || !exists {
			return cmp.Or(err, ErrAgentHostGone)
		}
		var before []*AgentHostUser
		if err := db.GetEngine(ctx).Where("host_id = ?", host.ID).Find(&before); err != nil {
			return err
		}
		rows := make([]*AgentHostUser, 0, len(users))
		for _, u := range users {
			if host.Level == HostLevelPerson && u.ID != host.OwnerID {
				continue // a person's host maps its owner only, whatever it reports
			}
			uid := OSUIDUnknown
			if format == agent.ReportFormat3 {
				uid = u.UID
			}
			rows = append(rows, &AgentHostUser{HostID: host.ID, UserID: u.ID, OSUser: u.OSUser, OSUID: uid})
		}
		byUser := func(a, b *AgentHostUser) int { return cmp.Compare(a.UserID, b.UserID) }
		slices.SortFunc(before, byUser)
		slices.SortFunc(rows, byUser)
		changed = !slices.EqualFunc(before, rows, func(a, b *AgentHostUser) bool { return a.UserID == b.UserID })
		same := slices.EqualFunc(before, rows, func(a, b *AgentHostUser) bool {
			return a.UserID == b.UserID && a.OSUser == b.OSUser && a.OSUID == b.OSUID
		})
		if same {
			return nil
		}
		if _, err := db.GetEngine(ctx).Where("host_id = ?", host.ID).Delete(new(AgentHostUser)); err != nil {
			return err
		}
		kept := make([]int64, 0, len(rows))
		for _, r := range rows {
			kept = append(kept, r.UserID)
		}
		if _, err := db.GetEngine(ctx).Where(builder.Eq{"runner_id": host.ID}.And(builder.NotIn("owner_id", kept))).Delete(new(AgentPlanLimit)); err != nil {
			return err // the people it no longer maps
		}
		if len(rows) > 0 {
			return db.Insert(ctx, rows)
		}
		return nil
	})
	return changed && err == nil, err
}

// ErrAgentHostGone is a host deleted while a request of its was under way.
var ErrAgentHostGone = errors.New("the agent host no longer exists")

// Where a repo's agents run.
const (
	RunsInHost     = "host"     // on the repo's host
	RunsInPersonal = "personal" // each task in its driver's own host on the server, on a multi-user install only
)

// AgentRepoSetting is a repo's agent settings: the host its agents run on, and where they write code.
type AgentRepoSetting struct {
	ID     int64 `xorm:"pk autoincr"`
	RepoID int64 `xorm:"UNIQUE NOT NULL"`
	HostID int64 `xorm:"INDEX NOT NULL DEFAULT 0"`
	// HostSet is a repo whose admin chose its host, none included; a repo that never did uses the instance's default.
	HostSet bool `xorm:"NOT NULL DEFAULT false"`
	// RunsIn is RunsInPersonal for a repo whose admin chose each person's own host, which outranks its host; empty
	// otherwise.
	RunsIn        string              `xorm:"VARCHAR(16) NOT NULL DEFAULT ''"`
	WorkspaceMode agent.WorkspaceMode `xorm:"VARCHAR(16) NOT NULL DEFAULT 'worktree'"`
	AutoIssuesOff bool                `xorm:"NOT NULL DEFAULT false"` // Create issues for tasks turned off; on without a row
	PreviewsOff   bool                `xorm:"NOT NULL DEFAULT false"` // drivers can't see their tasks' apps; on without a row
	// Pull request reviews (docs/anorak/agents.md, "Pull request review settings"), off without a row
	PullReviews         bool               `xorm:"NOT NULL DEFAULT false"`
	PullReviewsSince    timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"` // when they were last switched on
	ReviewRunAs         int64              `xorm:"INDEX NOT NULL DEFAULT 0"`
	ReviewReviewers     []int64            `xorm:"TEXT JSON"` // agent IDs of ReviewRunAs's
	ReviewApproves      bool               `xorm:"NOT NULL DEFAULT false"`
	ReviewDraftsOn      bool               `xorm:"NOT NULL DEFAULT false"`
	ReviewNewCommitsOff bool               `xorm:"NOT NULL DEFAULT false"`
	// A switch of the reviews whose anorak-review statuses are still owed: on or off, empty when none; and the last pull
	// request ID done.
	ReviewStatusSweep      string             `xorm:"VARCHAR(8) NOT NULL DEFAULT ''"`
	ReviewStatusSweepAfter int64              `xorm:"NOT NULL DEFAULT 0"`
	UpdatedUnix            timeutil.TimeStamp `xorm:"updated"`
}

// What a switch of the reviews owes the open pull requests' statuses.
const (
	ReviewStatusSweepOn  = "on"
	ReviewStatusSweepOff = "off"
)

func (*AgentRepoSetting) TableName() string { return "anorak_agent_repo" }

// GetAgentRepoSetting returns the repo's settings, the zero settings when it has none.
func GetAgentRepoSetting(ctx context.Context, repoID int64) (*AgentRepoSetting, error) {
	s, has, err := db.Get[AgentRepoSetting](ctx, builder.Eq{"repo_id": repoID})
	if err != nil {
		return nil, err
	}
	if !has {
		return &AgentRepoSetting{RepoID: repoID, WorkspaceMode: agent.WorkspaceWorktree}, nil
	}
	return s, nil
}

// HostChosen reports whether the repo's admin chose its host, none included. A host assigned before the choice was
// kept counts as chosen.
func (s *AgentRepoSetting) HostChosen() bool { return s.HostSet || s.HostID != 0 }

// EffectiveHostID is the host the repo's settings give it, even one it can't use anymore: the one its admin picked,
// none included, or the instance's default for a repo that never picked one.
func (s *AgentRepoSetting) EffectiveHostID(instance *AgentInstance) int64 {
	if s.HostChosen() {
		return s.HostID
	}
	return instance.DefaultHostID
}

// RunsPersonal reports whether the repo's agents run in each person's own host: only on a multi-user install, where its
// admin chose that, or it never chose and the instance's default is that.
func (s *AgentRepoSetting) RunsPersonal(instance *AgentInstance) bool {
	if !instance.Multi() {
		return false
	}
	return s.RunsIn == RunsInPersonal || !s.HostChosen() && instance.RunsIn == RunsInPersonal
}

// PersonalRepos selects the repos RunsPersonal reports, by the same rule.
func PersonalRepos(instance *AgentInstance) builder.Cond {
	if !instance.Multi() {
		return builder.Expr("1 = 0")
	}
	chosen := builder.In("repo_id", builder.Select("repo_id").From("anorak_agent_repo").Where(builder.Eq{"runs_in": RunsInPersonal}))
	if instance.RunsIn != RunsInPersonal {
		return chosen
	}
	return builder.Or(chosen, builder.NotIn("repo_id", builder.Select("repo_id").From("anorak_agent_repo").Where(choseRow())))
}

// HostRepos selects the repos whose agents run on the host, by the rule of EffectiveHostID and RunsPersonal: those
// whose admin picked it, and for the instance's default host those that never picked one, none running personal.
func HostRepos(instance *AgentInstance, hostID int64) builder.Cond {
	var picked, inherited builder.Cond = builder.Eq{"host_id": hostID}, pickedHostRow()
	if instance.Multi() {
		picked, inherited = builder.And(picked, builder.Neq{"runs_in": RunsInPersonal}), builder.Or(inherited, builder.Eq{"runs_in": RunsInPersonal})
	}
	repos := builder.In("repo_id", builder.Select("repo_id").From("anorak_agent_repo").Where(picked))
	if hostID != 0 && instance.DefaultHostID == hostID && !(instance.Multi() && instance.RunsIn == RunsInPersonal) {
		repos = builder.Or(repos, builder.NotIn("repo_id", builder.Select("repo_id").From("anorak_agent_repo").Where(inherited)))
	}
	return repos
}

// pickedHostRow selects the settings rows of repos whose admin picked a host, none included.
func pickedHostRow() builder.Cond {
	return builder.Or(builder.Neq{"host_id": 0}, builder.Eq{"host_set": true})
}

// choseRow selects the settings rows of repos whose admin picked a host, none included, or each person's own host.
func choseRow() builder.Cond {
	return builder.Or(pickedHostRow(), builder.Eq{"runs_in": RunsInPersonal})
}

// SetAgentRepoHost assigns the repo's host, 0 for none, as its admin's choice, which ends running in each person's own.
func SetAgentRepoHost(ctx context.Context, repoID, hostID int64) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		s, err := GetAgentRepoSetting(ctx, repoID)
		if err != nil {
			return err
		}
		s.HostID, s.HostSet, s.RunsIn = hostID, true, ""
		if s.ID == 0 {
			return db.Insert(ctx, s)
		}
		_, err = db.GetEngine(ctx).ID(s.ID).Cols("host_id", "host_set", "runs_in").Update(s)
		return err
	})
}

// SetAgentRepoRunsPersonal has the repo's agents run in each person's own host, as its admin's choice. Its host stays
// recorded, unused, until a host is picked again.
func SetAgentRepoRunsPersonal(ctx context.Context, repoID int64) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		s, err := GetAgentRepoSetting(ctx, repoID)
		if err != nil {
			return err
		}
		s.RunsIn = RunsInPersonal
		if s.ID == 0 {
			return db.Insert(ctx, s)
		}
		_, err = db.GetEngine(ctx).ID(s.ID).Cols("runs_in").Update(s)
		return err
	})
}

// SetAgentRepoWorkspaceMode sets where the repo's new tasks write code. Existing tasks keep the mode they began with.
func SetAgentRepoWorkspaceMode(ctx context.Context, repoID int64, mode agent.WorkspaceMode) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		s, err := GetAgentRepoSetting(ctx, repoID)
		if err != nil {
			return err
		}
		s.WorkspaceMode = mode
		if s.ID == 0 {
			return db.Insert(ctx, s)
		}
		_, err = db.GetEngine(ctx).ID(s.ID).Cols("workspace_mode").Update(s)
		return err
	})
}

// SetAgentRepoPreviews turns the repo's Previews on or off.
func SetAgentRepoPreviews(ctx context.Context, repoID int64, on bool) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		s, err := GetAgentRepoSetting(ctx, repoID)
		if err != nil {
			return err
		}
		s.PreviewsOff = !on
		if s.ID == 0 {
			return db.Insert(ctx, s)
		}
		_, err = db.GetEngine(ctx).ID(s.ID).Cols("previews_off").Update(s)
		return err
	})
}

// SetAgentRepoAutoIssues turns the repo's Create issues for tasks on or off.
func SetAgentRepoAutoIssues(ctx context.Context, repoID int64, on bool) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		s, err := GetAgentRepoSetting(ctx, repoID)
		if err != nil {
			return err
		}
		s.AutoIssuesOff = !on
		if s.ID == 0 {
			return db.Insert(ctx, s)
		}
		_, err = db.GetEngine(ctx).ID(s.ID).Cols("auto_issues_off").Update(s)
		return err
	})
}

// SaveAgentRepoSettingIf writes the settings row, only cols and only while the row meets cond when it exists, and
// reports whether it wrote.
func SaveAgentRepoSettingIf(ctx context.Context, s *AgentRepoSetting, cond builder.Cond, cols ...string) (bool, error) {
	if s.ID == 0 {
		return true, db.Insert(ctx, s)
	}
	n, err := db.GetEngine(ctx).ID(s.ID).Where(cond).Cols(cols...).Update(s)
	return n == 1, err
}

// PullReviewRows are the settings rows whose reviews run as the person.
func PullReviewRows(ctx context.Context, userID int64) ([]*AgentRepoSetting, error) {
	var rows []*AgentRepoSetting
	return rows, db.GetEngine(ctx).Where(builder.Eq{"review_run_as": userID}).Find(&rows)
}

// ClearPullReviewsOf switches reviews off where they run as the deleted person, forgetting their picks; where they
// were on, the statuses of switching them off are owed.
func ClearPullReviewsOf(ctx context.Context, userID int64) error {
	if _, err := db.GetEngine(ctx).Where(builder.Eq{"review_run_as": userID, "pull_reviews": true}).Cols("review_status_sweep", "review_status_sweep_after").
		Update(&AgentRepoSetting{ReviewStatusSweep: ReviewStatusSweepOff}); err != nil {
		return err
	}
	_, err := db.GetEngine(ctx).Where(builder.Eq{"review_run_as": userID}).Cols("pull_reviews", "review_run_as", "review_reviewers", "review_approves").
		Update(&AgentRepoSetting{})
	return err
}

// MoveReviewStatusSweep records the repository's switch done up to the pull request, unless another switch replaced it.
func MoveReviewStatusSweep(ctx context.Context, repoID int64, sweep string, pullID int64) (bool, error) {
	n, err := db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID, "review_status_sweep": sweep}).Cols("review_status_sweep_after").
		Update(&AgentRepoSetting{ReviewStatusSweepAfter: pullID})
	return n == 1, err
}

// EndReviewStatusSweep clears the repository's switch once every pull request after after is done, unless another
// switch replaced it or moved on.
func EndReviewStatusSweep(ctx context.Context, repoID int64, sweep string, after int64) error {
	_, err := db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID, "review_status_sweep": sweep, "review_status_sweep_after": after}).
		Cols("review_status_sweep", "review_status_sweep_after").Update(&AgentRepoSetting{})
	return err
}

// ReviewStatusSweepRepos are the repositories whose last switch of their reviews still owes statuses, by ID.
func ReviewStatusSweepRepos(ctx context.Context) ([]int64, error) {
	var ids []int64
	return ids, db.GetEngine(ctx).Table(new(AgentRepoSetting)).Where(builder.Neq{"review_status_sweep": ""}).OrderBy("repo_id").Cols("repo_id").Find(&ids)
}

// AgentHostWorkspace is the server's evidence that a host was given work for a person in a repo, and so may hold
// their workspaces there. Only this evidence lets the server tell a host to remove a workspace. It outlives the repo,
// marked deleted, so the host can still be told to remove what the repo left.
type AgentHostWorkspace struct {
	ID          int64 `xorm:"pk autoincr"`
	HostID      int64 `xorm:"UNIQUE(host_repo_user) NOT NULL"`
	RepoID      int64 `xorm:"UNIQUE(host_repo_user) INDEX NOT NULL"`
	UserID      int64 `xorm:"UNIQUE(host_repo_user) NOT NULL"`
	RepoDeleted bool  `xorm:"NOT NULL DEFAULT false"`
	// SaveFence is written by every save's creation and completion, so they queue behind a repo deletion or host
	// removal that writes or deletes this row, and see it.
	SaveFence   int64              `xorm:"NOT NULL DEFAULT 0"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (*AgentHostWorkspace) TableName() string { return "anorak_agent_host_workspace" }

// FenceAgentSave writes the evidence row a save of the person's work in the repo on the host stands on, in the
// caller's transaction, and reports false when the row is gone or its repo deleted: then no save may be created or
// completed. Writing it waits for a deletion that holds the row, and makes a later one wait for the caller.
func FenceAgentSave(ctx context.Context, hostID, repoID, userID int64) (bool, error) {
	cond := builder.Eq{"host_id": hostID, "repo_id": repoID, "repo_deleted": false}
	if userID != 0 { // a save of no one's needs the host to have been given work in the repo for anyone
		cond["user_id"] = userID
	}
	n, err := db.GetEngine(ctx).Where(cond).Incr("save_fence").Update(new(AgentHostWorkspace))
	return n >= 1 && (userID == 0 || n == 1), err
}

// RecordAgentHostWorkspace records that the host may hold the person's workspaces in the repo. Recording it again is
// harmless.
func RecordAgentHostWorkspace(ctx context.Context, hostID, repoID, userID int64) error {
	key := builder.Eq{"host_id": hostID, "repo_id": repoID, "user_id": userID}
	if has, err := db.Exist[AgentHostWorkspace](ctx, key); err != nil || has {
		return err
	}
	if err := db.Insert(ctx, &AgentHostWorkspace{HostID: hostID, RepoID: repoID, UserID: userID}); err != nil {
		if has, _ := db.Exist[AgentHostWorkspace](ctx, key); has {
			return nil // another process recorded it first
		}
		return err
	}
	return nil
}

// GetAgentHostWorkspace returns the evidence that the host may hold the person's workspaces in the repo.
func GetAgentHostWorkspace(ctx context.Context, hostID, repoID, userID int64) (*AgentHostWorkspace, bool, error) {
	return db.Get[AgentHostWorkspace](ctx, builder.Eq{"host_id": hostID, "repo_id": repoID, "user_id": userID})
}

// DeleteAgentHosts deletes the hosts matching cond with what belongs to them: the people they map, their engine
// connections and plan limits, the evidence of their workspaces, their terminal control claims, and the repos' assignments to them. Their attempts keep their host's ID for attribution.
func DeleteAgentHosts(ctx context.Context, cond builder.Cond) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		var ids []int64
		if err := db.GetEngine(ctx).Table(new(AgentRunner)).Where(cond).Cols("id").Find(&ids); err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		// the hosts' rows first, as a report replacing their people does, so the two never wait on each other's rows
		if _, err := db.GetEngine(ctx).Table(new(AgentRunner)).In("id", ids).Update(map[string]any{"updated_unix": timeutil.TimeStampNow()}); err != nil {
			return err
		}
		retirements := builder.Select("retirement_id").From("anorak_agent_host_retirement").Where(builder.In("host_id", ids))
		for _, bean := range []any{new(AgentHostRetirementPage), new(AgentHostRetirementRecord)} {
			if _, err := db.GetEngine(ctx).Where(builder.In("retirement_id", retirements)).Delete(bean); err != nil {
				return err
			}
		}
		for _, d := range []struct {
			bean any
			col  string
		}{{new(AgentHostRetirement), "host_id"}, {new(AgentHostUser), "host_id"}, {new(AgentConnection), "runner_id"}, {new(AgentPlanLimit), "runner_id"}, {new(ModelServer), "runner_id"}, {new(ModelServerCheck), "runner_id"}, {new(ModelServerOff), "runner_id"}, {new(AgentHostWorkspace), "host_id"}, {new(AgentTerminalControl), "host_id"}, {new(AgentRunner), "id"}} {
			if _, err := db.GetEngine(ctx).In(d.col, ids).Delete(d.bean); err != nil {
				return err
			}
		}
		// a repo that picked a host gone now has none, as its admin's pick still, and the default goes with its host
		if _, err := db.GetEngine(ctx).Table(new(AgentRepoSetting)).In("host_id", ids).Update(map[string]any{"host_id": 0, "host_set": true}); err != nil {
			return err
		}
		_, err := db.GetEngine(ctx).Table(new(AgentInstance)).In("default_host_id", ids).Update(map[string]any{"default_host_id": 0})
		return err
	})
}

// RetirePersonalAgentHosts invalidates the registration tokens of personal hosts. The hosts themselves stay, for
// attribution, and are refused when they call. It runs at init and is idempotent.
func RetirePersonalAgentHosts(ctx context.Context) error {
	_, err := db.GetEngine(ctx).Where("level = ?", HostLevelPersonal).Delete(new(AgentRunnerToken))
	return err
}

// FenceAgentUser marks the active tasks a deleted user drives to stop, in the deletion's transaction. Reconciliation
// writes the stops, and also stops an active task whose driver it finds gone, which covers one this missed because
// its projection was behind.
func FenceAgentUser(ctx context.Context, userID int64) error {
	_, err := db.GetEngine(ctx).Table(new(AgentTask)).
		Where("driver_id = ? AND pending_stop = '' AND status IN (?, ?, ?)", userID, agent.StatusQueued, agent.StatusRunning, agent.StatusNeedsYou).
		Update(map[string]any{"pending_stop": "driver_deleted"})
	return err
}
