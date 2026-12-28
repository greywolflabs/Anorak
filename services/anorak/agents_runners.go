// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	websocket_service "gitea.dev/services/websocket"

	"xorm.io/builder"
)

const (
	runnerTokenTTL         = time.Hour
	maxPendingRunnerTokens = 10
	runnerOnlineWrite      = 10 * time.Second // last_online is written at most this often
)

var (
	errRunnerUnauthorized   = agentErr(http.StatusUnauthorized, "unauthorized", "unknown runner or wrong token")
	errRegistrationRefused  = agentErr(http.StatusUnauthorized, "invalid_token", "the registration token is unknown, used or expired")
	errRunnerNotFound       = agentErr(http.StatusNotFound, "not_found", "no such runner")
	errRunnerTokenNotFound  = agentErr(http.StatusNotFound, "not_found", "no such registration token")
	errTooManyRunnerTokens  = agentErr(http.StatusConflict, "too_many", "revoke an unused registration token first")
	errUnsupportedProtocol  = agentErr(http.StatusUnprocessableEntity, "unsupported_protocol", "the server speaks runner protocol %d to %d", agent.ProtocolMin, agent.ProtocolMax)
	errInvalidRunnerVersion = agentErr(http.StatusUnprocessableEntity, "invalid", "version is at most 64 bytes of UTF-8")
)

// CreateRunnerRegistrationToken issues a single-use token that registers one agent host at the scope's level. The
// token is returned only here. The scope's lock keeps racing requests within the limit.
func CreateRunnerRegistrationToken(ctx context.Context, scope anorak_model.HostScope) (row *anorak_model.AgentRunnerToken, token string, err error) {
	err = globallock.LockAndDo(ctx, anorak_model.HostScopeLockKey(scope), func(ctx context.Context) error {
		if err := checkRegistrationScope(ctx, scope); err != nil { // under the lock its deletion takes, so never for a scope being deleted
			return err
		}
		n, err := db.GetEngine(ctx).Where(scope.Cond()).And("expires_unix > ?", timeutil.TimeStampNow()).Count(new(anorak_model.AgentRunnerToken))
		if err != nil {
			return err
		}
		if n >= maxPendingRunnerTokens {
			return errTooManyRunnerTokens
		}
		token = "anorak-reg-" + hex.EncodeToString(util.CryptoRandomBytes(20))
		row = &anorak_model.AgentRunnerToken{
			Level: scope.Level, OwnerID: scope.OwnerID, RepoID: scope.RepoID,
			TokenHash: anorak_model.HashRunnerRegistrationToken(token), ExpiresUnix: timeutil.TimeStamp(time.Now().Add(runnerTokenTTL).Unix()),
		}
		return db.Insert(ctx, row)
	})
	if err != nil {
		return nil, "", err
	}
	return row, token, nil
}

// ListRunnerRegistrationTokens lists the scope's tokens that can still register a host.
func ListRunnerRegistrationTokens(ctx context.Context, scope anorak_model.HostScope) ([]*anorak_model.AgentRunnerToken, error) {
	var rows []*anorak_model.AgentRunnerToken
	return rows, db.GetEngine(ctx).Where(scope.Cond()).And("expires_unix > ?", timeutil.TimeStampNow()).OrderBy("id").Find(&rows)
}

func RevokeRunnerRegistrationToken(ctx context.Context, scope anorak_model.HostScope, id int64) error {
	n, err := db.GetEngine(ctx).Where(scope.Cond()).And("id = ?", id).Delete(new(anorak_model.AgentRunnerToken))
	if err != nil {
		return err
	}
	if n == 0 {
		return errRunnerTokenNotFound
	}
	return nil
}

func validRunnerVersion(v string) bool {
	return len(v) <= 64 && utf8.ValidString(v)
}

// RegisterRunner registers an agent host at its token's level. The request is checked before the token is spent, and
// spending it, creating the host and recording the people it maps commit together, so a token registers exactly one
// host.
func RegisterRunner(ctx context.Context, req *agent.RegisterRequest) (*agent.RegisterResponse, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 255 {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "name is 1 to 255 characters")
	}
	if !validRunnerVersion(req.Version) {
		return nil, errInvalidRunnerVersion
	}
	if err := req.Capabilities.Validate(); err != nil {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%v", err)
	}
	format := agent.FormatOf(req.ReportFormat)
	if format == 0 {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "an unknown report format %d", req.ReportFormat)
	}
	if err := checkHostUsers(req.Users, format); err != nil {
		return nil, err
	}
	protocol, err := agent.Negotiate(req.Capabilities.Protocol)
	if err != nil {
		return nil, errUnsupportedProtocol
	}
	row, has, err := db.Get[anorak_model.AgentRunnerToken](ctx, builder.Eq{"token_hash": anorak_model.HashRunnerRegistrationToken(req.Token)})
	if err != nil {
		return nil, err
	}
	if !has || row.ExpiresUnix <= timeutil.TimeStampNow() {
		return nil, errRegistrationRefused
	}
	if row.Level == anorak_model.HostLevelPersonal || row.Level == anorak_model.HostLevelPerson {
		return nil, errRegistrationRefused
	}
	token := hex.EncodeToString(util.CryptoRandomBytes(20))
	runner := &anorak_model.AgentRunner{
		Level: row.Level, OwnerID: row.OwnerID, RepoID: row.RepoID,
		UUID: newAgentID(), Name: name, Version: req.Version, Protocol: protocol, Capabilities: req.Capabilities,
		TokenSalt: util.CryptoRandomString(10), TokenLastEight: token[len(token)-8:], LastOnlineUnix: timeutil.TimeStampNow(), State: anorak_model.HostActive,
	}
	runner.TokenHash = auth_model.HashToken(token, runner.TokenSalt)
	if err := globallock.LockAndDo(ctx, anorak_model.HostScopeLockKey(row.Scope()), func(ctx context.Context) error {
		if err := checkRegistrationScope(ctx, row.Scope()); err != nil { // under the lock its deletion takes
			return err
		}
		return db.WithTx(ctx, func(ctx context.Context) error {
			return registerRunnerTx(ctx, row, runner, req.Users, format)
		})
	}); err != nil {
		return nil, err
	}
	return &agent.RegisterResponse{UUID: runner.UUID, Token: token, RunnerConfig: runnerConfig(runner)}, nil
}

// registerRunnerTx uses up the token and stores the host, in a transaction under its scope's lock.
func registerRunnerTx(ctx context.Context, row *anorak_model.AgentRunnerToken, runner *anorak_model.AgentRunner, users []agent.HostUser, format int) error {
	n, err := db.GetEngine(ctx).Where("id = ? AND expires_unix > ?", row.ID, timeutil.TimeStampNow()).Delete(new(anorak_model.AgentRunnerToken))
	if err != nil {
		return err
	}
	if n == 0 {
		return errRegistrationRefused
	}
	if err := db.Insert(ctx, runner); err != nil {
		return err
	}
	return anorak_model.SetAgentHostUsers(ctx, runner, users, format)
}

// AuthenticateRunner checks a host's credentials and its level on every call, and records that it is online. A
// personal host from before hosts were shared is told it is retired.
func AuthenticateRunner(ctx context.Context, uuid, token string) (*anorak_model.AgentRunner, error) {
	if uuid == "" || token == "" {
		return nil, errRunnerUnauthorized
	}
	runner, has, err := db.Get[anorak_model.AgentRunner](ctx, builder.Eq{"uuid": uuid})
	if err != nil {
		return nil, err
	}
	if !has || !util.CryptoConstTimeEqual(runner.TokenHash, auth_model.HashToken(token, runner.TokenSalt)) {
		return nil, errRunnerUnauthorized
	}
	if runner.Active() { // a retiring host's organization or repo may be gone: it may still clean up, and only that
		if err := checkHostScope(ctx, runner.Scope()); err != nil {
			return nil, err
		}
	}
	if now := time.Now(); now.Sub(runner.LastOnlineUnix.AsTime()) >= runnerOnlineWrite {
		runner.LastOnlineUnix = timeutil.TimeStamp(now.Unix())
		if _, err := db.GetEngine(ctx).ID(runner.ID).Cols("last_online_unix").NoAutoTime().Update(runner); err != nil {
			return nil, err
		}
	}
	return runner, nil
}

// beforeHostUsersReplace lets a test look inside a host's report replacement.
var beforeHostUsersReplace func()

// blockersFresh is how often an unchanged list of a host's blockers is written again, to say it still holds.
const blockersFresh = 10 * time.Minute

func hostUsersLockKey(hostID int64) string { return fmt.Sprintf("anorak_agents_host_users_%d", hostID) }

// RunnerHeartbeat records a host's version, the people it maps and, when it reports them, its new capabilities, which
// dispatch matches from then on. A refused report changes nothing.
func RunnerHeartbeat(ctx context.Context, runner *anorak_model.AgentRunner, req *agent.HeartbeatRequest) (*agent.RunnerConfig, error) {
	if !validRunnerVersion(req.Version) {
		return nil, errInvalidRunnerVersion
	}
	if err := agent.ValidateReport(req); err != nil || req.Blocked < 0 {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%v", cmp.Or(err, errors.New("a negative count of blocked workspaces")))
	}
	if len(req.Terminals) > agent.MaxTerminalWindows || slices.ContainsFunc(req.Terminals, func(w agent.TerminalWindowReport) bool { return !w.Valid() }) {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "a report of terminal windows the host can't have")
	}
	format := agent.FormatOf(req.ReportFormat)
	if err := checkHostUsers(req.Users, format); err != nil {
		return nil, err
	}
	if runner.Active() && !AgentsOn(ctx) { // only for the apps and windows it must end
		closures, err := terminalClosures(ctx, runner, req.Terminals)
		if err != nil {
			return nil, err
		}
		cfg := runnerConfig(runner)
		cfg.ConnectionNotes, cfg.PlanLimits, cfg.CloseTerminals = true, true, closures
		cfg.StopApps, err = appStops(ctx, runner, req.Apps, req.AppsAll)
		return &cfg, err
	}
	var cols []string
	if req.Blocked != runner.BlockedWorkspaces {
		runner.BlockedWorkspaces = req.Blocked
		cols = append(cols, "blocked_workspaces")
	}
	if b := req.Blockers; b != nil { // absent says nothing: the last list stays, as of when it came
		if err := b.Validate(); err != nil {
			log.Warn("agent host %d listed blockers the server doesn't keep: %v", runner.ID, err)
		} else if !reflect.DeepEqual(b, runner.Blockers) || time.Since(runner.BlockersUnix.AsTime()) > blockersFresh {
			runner.Blockers, runner.BlockersUnix = b, timeutil.TimeStampNow()
			cols = append(cols, "blockers", "blockers_unix")
		}
	}
	if req.Version != "" && req.Version != runner.Version {
		runner.Version = req.Version
		cols = append(cols, "version")
	}
	if req.Capabilities != nil {
		if err := req.Capabilities.Validate(); err != nil {
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%v", err)
		}
		protocol, err := agent.Negotiate(req.Capabilities.Protocol)
		if err != nil {
			return nil, errUnsupportedProtocol
		}
		if protocol != runner.Protocol || !sameCapabilities(runner.Capabilities, *req.Capabilities) {
			runner.Capabilities, runner.Protocol = *req.Capabilities, protocol
			cols = append(cols, "capabilities", "protocol")
		}
	}
	if len(cols) > 0 {
		if _, err := db.GetEngine(ctx).ID(runner.ID).Cols(cols...).Update(runner); err != nil {
			return nil, err
		}
	}
	if slices.Contains(cols, "capabilities") {
		if err := syncHostModelServers(ctx, runner); err != nil {
			return nil, err
		}
	}
	// only a host that says so this time takes saves, saved removals and answers for mirrors and quarantines
	intake := req.Capabilities != nil && slices.Contains(req.Capabilities.Extensions, agent.ExtensionSaveIntake) && runner.Protocol >= agent.ReportFormat3
	remove, save, err := heartbeatAnswer(ctx, runner, req, format, answerRules{savedWork: intake, inventory: intake})
	if err != nil {
		return nil, err
	}
	cfg := runnerConfig(runner)
	// after the answer, which takes the people the host maps now
	if cfg.CloseTerminals, err = terminalClosures(ctx, runner, req.Terminals); err != nil {
		return nil, err
	}
	if cfg.StopApps, err = appStops(ctx, runner, req.Apps, req.AppsAll); err != nil {
		return nil, err
	}
	if slices.Contains(runner.Capabilities.Extensions, agent.ExtensionPreviews) {
		cfg.ReservedPorts = ReservedPorts()
	}
	if err := recordConnections(ctx, runner, req.Connections); err != nil {
		return nil, err
	}
	if err := recordLimits(ctx, runner, req.Limits); err != nil { // after the sign-ins they need
		return nil, err
	}
	cfg.Remove, cfg.Save, cfg.Clears, cfg.ConnectionNotes, cfg.PlanLimits = remove, save, intake, true, true
	if !runner.Active() {
		cfg.Retirement = runner.RetirementID
	}
	if runner.Protocol >= agent.ReportFormat3 {
		cfg.SaveLimits = saveLimits()
	}
	if req.TitleRoom == 1 {
		cfg.Titles = heartbeatTitleJobs(ctx, runner)
	}
	if req.MCPRoom == 1 {
		cfg.MCPJobs = heartbeatMCPJobs(ctx, runner)
	}
	cfg.ModelServerChecks = offerModelServerChecks(ctx, runner, req.ModelCheckRoom)
	cfg.ACPAgents = acpAgentsFor(ctx, runner, req.ACPAgents)
	cfg.ACPChecks = offerACPChecks(ctx, runner, req.ACPCheckRoom)
	return &cfg, nil
}

// sameCapabilities reports whether two reports say the same, as stored.
func sameCapabilities(a, b agent.Capabilities) bool {
	ja, errA := json.Marshal(a)
	jb, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(ja, jb)
}

// recordConnections keeps what an active host found of its people's engine sign-ins as the connections dispatch runs
// turns on: for the people it may run, and the engines and logins it runs. Signing in happens on the host, through
// the engine's own program; the server keeps metadata only.
func recordConnections(ctx context.Context, runner *anorak_model.AgentRunner, reports []agent.ConnectionReport) error {
	if !runner.Active() {
		return nil
	}
	for _, r := range reports {
		runs := slices.ContainsFunc(runner.Capabilities.Engines, func(e agent.EngineInfo) bool { return e.Name == r.Engine })
		if !runs || r.Connected && !runner.Capabilities.Supports(r.Engine, r.Login) {
			continue
		}
		if listed, err := hostLists(ctx, runner, r.Person); err != nil {
			return err
		} else if !listed {
			continue
		}
		changed, err := anorak_model.SetAgentConnection(ctx, r.Person, runner.ID, r)
		if err != nil {
			return err
		}
		noPlan := !r.Connected && r.Result != agent.CheckFailed || r.Connected && r.Login != agent.LoginSubscription
		if noPlan || changed && r.Connected { // a new sign-in starts afresh: the host sends what it read after it
			if err := anorak_model.DeleteAgentPlanLimits(ctx, r.Person, runner.ID, r.Engine); err != nil {
				return err
			}
		}
		if changed {
			ForgetAgentsPill(r.Person)
			websocket_service.PublishAgentConnections(r.Person)
		}
	}
	return nil
}

// recordLimits keeps an active host's reports of its people's plan limits, for the people it maps who are signed in on a
// plan there as the server has it. A report the server can't take is left out, and the rest of the heartbeat goes on.
func recordLimits(ctx context.Context, runner *anorak_model.AgentRunner, reports []agent.LimitReport) error {
	if !runner.Active() || len(reports) == 0 {
		return nil
	}
	if len(reports) > agent.MaxLimitReports {
		log.Warn("agent host %d reported more than %d plan limits, none taken", runner.ID, agent.MaxLimitReports)
		return nil
	}
	now := timeutil.TimeStampNow()
	for _, r := range reports {
		if err := agent.ValidateLimitReport(r); err != nil {
			log.Warn("agent host %d reported plan limits the server doesn't take: %v", runner.ID, err)
			continue
		}
		if !slices.ContainsFunc(runner.Capabilities.Engines, func(e agent.EngineInfo) bool { return e.Name == r.Engine }) {
			continue
		}
		// with the host, its mapping and the sign-in they need, whose removal deletes them
		err := db.WithTx(ctx, func(ctx context.Context) error {
			if on, err := db.Exist[anorak_model.AgentRunner](ctx, builder.Eq{"id": runner.ID}); err != nil || !on {
				return err
			}
			if listed, err := hostLists(ctx, runner, r.Person); err != nil || !listed {
				return err
			}
			if on, err := db.Exist[anorak_model.AgentConnection](ctx, builder.Eq{
				"owner_id": r.Person, "runner_id": runner.ID, "engine": r.Engine, "model_server_id": 0, "status": anorak_model.ConnectionConnected, "login": agent.LoginSubscription,
			}); err != nil || !on {
				return err
			}
			return anorak_model.SetAgentPlanLimits(ctx, r.Person, runner.ID, r, now)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// runnerConfig tells a runner its protocol and the admin's redaction rules, so it redacts what it sends and logs with
// the same rules as the server.
func runnerConfig(runner *anorak_model.AgentRunner) agent.RunnerConfig {
	cfg := agent.RunnerConfig{ID: runner.ID, Protocol: runner.Protocol, Redact: []agent.RedactRule{}}
	for _, r := range agentsRedactRules[min(len(agent.BuiltinRules), len(agentsRedactRules)):] {
		cfg.Redact = append(cfg.Redact, agent.RedactRule{Name: r.Name, Pattern: r.Pattern})
	}
	return cfg
}

// ListAgentRunners lists the hosts of a scope.
func ListAgentRunners(ctx context.Context, scope anorak_model.HostScope) ([]*anorak_model.AgentRunner, error) {
	var runners []*anorak_model.AgentRunner
	return runners, db.GetEngine(ctx).Where(scope.Cond()).OrderBy("id").Find(&runners)
}

// GetScopedAgentRunner returns one host of a scope.
func GetScopedAgentRunner(ctx context.Context, scope anorak_model.HostScope, id int64) (*anorak_model.AgentRunner, error) {
	runner, has, err := db.Get[anorak_model.AgentRunner](ctx, builder.And(scope.Cond(), builder.Eq{"id": id}))
	if err != nil {
		return nil, err
	}
	if !has {
		return nil, errRunnerNotFound
	}
	return runner, nil
}

// GetRemovableAgentRunner returns a host the scope's admins may remove: the scope's own, and at the instance level also
// a person's host on the server, which no other page lists.
func GetRemovableAgentRunner(ctx context.Context, scope anorak_model.HostScope, id int64) (*anorak_model.AgentRunner, error) {
	cond := scope.Cond()
	if scope.Level == anorak_model.HostLevelInstance {
		cond = builder.Or(cond, builder.Eq{"level": anorak_model.HostLevelPerson})
	}
	runner, has, err := db.Get[anorak_model.AgentRunner](ctx, builder.And(cond, builder.Eq{"id": id}))
	if err != nil {
		return nil, err
	}
	if !has {
		return nil, errRunnerNotFound
	}
	return runner, nil
}

// deleteExpiredRunnerTokens removes registration tokens that can no longer register anything.
func deleteExpiredRunnerTokens(ctx context.Context) error {
	_, err := db.GetEngine(ctx).Where("expires_unix <= ?", timeutil.TimeStampNow()).Delete(new(anorak_model.AgentRunnerToken))
	return err
}
