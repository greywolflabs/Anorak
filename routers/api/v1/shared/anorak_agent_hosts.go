// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package shared

import (
	"cmp"
	std_context "context"
	"errors"
	"io"
	"net/http"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	"gitea.dev/routers/api/v1/utils"
	"gitea.dev/routers/common"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// AgentsOn answers 404 while agents are off.
func AgentsOn(ctx *context.APIContext) {
	if !anorak_service.AgentsOn(ctx) {
		ctx.APIErrorNotFound()
	}
}

// WriteAgentError answers an agent service refusal with its status and code.
func WriteAgentError(ctx *context.APIContext, err error) {
	if ae, ok := errors.AsType[*anorak_service.AgentError](err); ok {
		ctx.JSON(ae.Status, api.AgentError{Error: ae.Code, Message: ae.Msg})
		return
	}
	ctx.APIErrorInternal(err)
}

// ToAgentHost is a host as the API shows it.
func ToAgentHost(r *anorak_model.AgentRunner) *api.AgentRunner {
	out := &api.AgentRunner{
		ID: r.ID, Name: r.Name, Level: string(r.Level), Version: r.Version, Protocol: r.Protocol, Sandbox: r.Capabilities.Sandbox,
		MaxParallel: r.Capabilities.MaxParallel, Engines: []*api.AgentRunnerEngine{}, LastOnline: r.LastOnlineUnix.AsTime(), Created: r.CreatedUnix.AsTime(),
		BlockedWorkspaces: r.BlockedWorkspaces, State: string(cmp.Or(r.State, anorak_model.HostActive)), // hosts registered before states were kept hold none
	}
	ks := anorak_service.AgentHostKeepSessionsState(r)
	out.KeepSessions = &api.AgentRunnerKeepSessions{On: ks.On, Source: ks.Source, Switch: ks.Switch, SwitchSet: ks.SwitchSet, File: ks.File}
	for _, e := range r.Capabilities.Engines {
		engine := &api.AgentRunnerEngine{Name: e.Name, Version: e.Version, Logins: []string{}}
		for _, l := range e.Logins {
			engine.Logins = append(engine.Logins, string(l))
		}
		out.Engines = append(out.Engines, engine)
	}
	return out
}

// toAgentHost is a host as the API shows it, with where its retirement stands while it retires.
func toAgentHost(ctx std_context.Context, r *anorak_model.AgentRunner) (*api.AgentRunner, error) {
	out := ToAgentHost(r)
	st, has, err := anorak_service.GetAgentHostRetirementStatus(ctx, r)
	if err != nil || !has {
		return out, err
	}
	out.Retirement = &api.AgentRunnerRetirement{
		ID: st.RetirementID, Since: r.RetiringUnix.AsTime(), Complete: st.Complete, Records: st.Records, Resolved: st.Resolved,
		PendingSaves: st.PendingSaves, Turns: st.Turns, WaitingFor: []string{},
	}
	for _, w := range st.WaitingFor {
		out.Retirement.WaitingFor = append(out.Retirement.WaitingFor, string(w))
	}
	return out, nil
}

func toRetirementRecord(r *anorak_service.AgentHostRetirementRecord, details bool) *api.AgentRunnerRetirementRecord {
	e := r.Current()
	out := &api.AgentRunnerRetirementRecord{
		PersonID: e.Person, OSUser: e.OSUser, RepoID: e.Repo, Kind: string(e.Kind), Task: e.Task, Gen: e.Gen, Quarantine: e.Quarantine,
		State: e.State, Save: string(r.Save),
	}
	if b := e.Blocker; b != nil {
		out.Blocker = &api.AgentBlocker{Code: string(b.Code), Since: time.Unix(b.Since, 0)}
		if details { // the host's own words may hold paths and other people's IDs
			out.Blocker.Detail = b.Detail
		}
	}
	if r.ObservedUnix > 0 {
		at := r.ObservedUnix.AsTime()
		out.ObservedAt = &at
	}
	return out
}

// HostGetter finds a host the caller may see.
type HostGetter func(ctx *context.APIContext, id int64) (*anorak_model.AgentRunner, error)

// ScopedHosts finds the hosts of a level.
func ScopedHosts(scope anorak_model.HostScope) HostGetter {
	return func(ctx *context.APIContext, id int64) (*anorak_model.AgentRunner, error) {
		return anorak_service.GetScopedAgentRunner(ctx, scope, id)
	}
}

// AnyHost finds any host, for site admins.
func AnyHost(ctx *context.APIContext, id int64) (*anorak_model.AgentRunner, error) {
	return anorak_service.GetAgentRunner(ctx, id)
}

// GetAgentHost shows one host, with where its retirement stands while it retires.
func GetAgentHost(ctx *context.APIContext, get HostGetter) {
	host, err := get(ctx, ctx.PathParamInt64("host_id"))
	if err != nil {
		WriteAgentError(ctx, err)
		return
	}
	out, err := toAgentHost(ctx, host)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, out)
}

// SetAgentHostKeepSessions turns a host's kept sessions switch on or off, as its page does, and answers the host.
func SetAgentHostKeepSessions(ctx *context.APIContext, get HostGetter) {
	host, err := get(ctx, ctx.PathParamInt64("host_id"))
	if err != nil {
		WriteAgentError(ctx, err)
		return
	}
	opt, ok := common.DecodeAgentBodyOf[api.SetAgentRunnerKeepSessionsOption](ctx.Base, 4*1024)
	if !ok {
		return
	}
	if opt.On == nil {
		ctx.JSON(http.StatusUnprocessableEntity, api.AgentError{Error: "invalid", Message: "the body must say on, true or false"})
		return
	}
	if err := anorak_service.SetAgentHostKeepSessions(ctx, host, *opt.On); err != nil {
		WriteAgentError(ctx, err)
		return
	}
	out, err := toAgentHost(ctx, host)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, out)
}

// ListAgentHostRetirementRecords lists a page of what a retiring host holds or held that isn't saved or removed yet.
func ListAgentHostRetirementRecords(ctx *context.APIContext, get HostGetter) {
	host, err := get(ctx, ctx.PathParamInt64("host_id"))
	if err != nil {
		WriteAgentError(ctx, err)
		return
	}
	recs, n, err := anorak_service.ListAgentHostRetirementRecords(ctx, host, utils.GetListOptions(ctx))
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	out := make([]*api.AgentRunnerRetirementRecord, 0, len(recs))
	for _, r := range recs {
		out = append(out, toRetirementRecord(r, ctx.Doer.IsAdmin))
	}
	ctx.SetTotalCountHeader(n)
	ctx.JSON(http.StatusOK, out)
}

// ForgetAgentHost gives up a retiring host's retirement under the retirement the body names, and deletes it.
func ForgetAgentHost(ctx *context.APIContext, get HostGetter) {
	host, err := get(ctx, ctx.PathParamInt64("host_id"))
	if err != nil {
		WriteAgentError(ctx, err)
		return
	}
	var opt api.ForgetAgentRunnerOption
	var b []byte
	if ctx.Req.Body != nil {
		b, err = io.ReadAll(http.MaxBytesReader(ctx.Resp, ctx.Req.Body, 4*1024))
	}
	if err != nil || json.Unmarshal(b, &opt) != nil || opt.RetirementID == "" {
		ctx.JSON(http.StatusUnprocessableEntity, api.AgentError{Error: "invalid", Message: "the body must name the host's retirement_id"})
		return
	}
	if err := anorak_service.ForgetAgentHost(ctx, host, opt.RetirementID); err != nil {
		WriteAgentError(ctx, err)
		return
	}
	ctx.Status(http.StatusNoContent)
}

// ListOrphanedAgentHosts lists the retiring hosts whose organization or repo is gone.
func ListOrphanedAgentHosts(ctx *context.APIContext) {
	hosts, err := anorak_service.OrphanedAgentHosts(ctx)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	writeAgentHosts(ctx, hosts)
}

func writeAgentHosts(ctx *context.APIContext, hosts []*anorak_model.AgentRunner) {
	out := make([]*api.AgentRunner, 0, len(hosts))
	for _, h := range hosts {
		host, err := toAgentHost(ctx, h)
		if err != nil {
			ctx.APIErrorInternal(err)
			return
		}
		out = append(out, host)
	}
	ctx.JSON(http.StatusOK, out)
}

func toAgentHostToken(t *anorak_model.AgentRunnerToken, token string) *api.AgentRunnerRegistrationToken {
	return &api.AgentRunnerRegistrationToken{ID: t.ID, Token: token, Created: t.CreatedUnix.AsTime(), Expires: t.ExpiresUnix.AsTime()}
}

// ListAgentHosts lists the hosts of a level.
func ListAgentHosts(ctx *context.APIContext, scope anorak_model.HostScope) {
	hosts, err := anorak_service.ListAgentRunners(ctx, scope)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	writeAgentHosts(ctx, hosts)
}

// DeleteAgentHost removes one host of a level, which retires it: it saves or removes what it holds, then goes. It answers
// the host with its retirement.
func DeleteAgentHost(ctx *context.APIContext, scope anorak_model.HostScope) {
	host, err := anorak_service.GetRemovableAgentRunner(ctx, scope, ctx.PathParamInt64("host_id"))
	if err == nil {
		_, err = anorak_service.RetireAgentHost(ctx, host)
	}
	if err != nil {
		WriteAgentError(ctx, err)
		return
	}
	out, err := toAgentHost(ctx, host)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusAccepted, out)
}

// ListAgentHostTokens lists a level's registration tokens that can still register a host.
func ListAgentHostTokens(ctx *context.APIContext, scope anorak_model.HostScope) {
	rows, err := anorak_service.ListRunnerRegistrationTokens(ctx, scope)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	out := make([]*api.AgentRunnerRegistrationToken, 0, len(rows))
	for _, t := range rows {
		out = append(out, toAgentHostToken(t, ""))
	}
	ctx.JSON(http.StatusOK, out)
}

// CreateAgentHostToken creates a single-use token that registers one host at a level.
func CreateAgentHostToken(ctx *context.APIContext, scope anorak_model.HostScope) {
	row, token, err := anorak_service.CreateRunnerRegistrationToken(ctx, scope)
	if err != nil {
		WriteAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusCreated, toAgentHostToken(row, token))
}

// DeleteAgentHostToken revokes one of a level's unused registration tokens.
func DeleteAgentHostToken(ctx *context.APIContext, scope anorak_model.HostScope) {
	if err := anorak_service.RevokeRunnerRegistrationToken(ctx, scope, ctx.PathParamInt64("token_id")); err != nil {
		WriteAgentError(ctx, err)
		return
	}
	ctx.Status(http.StatusNoContent)
}
