// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"encoding/hex"
	"net/http"

	anorak_model "gitea.dev/models/anorak"
	audit_model "gitea.dev/models/audit"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	"gitea.dev/services/audit"

	"xorm.io/builder"
)

var (
	errNotMulti           = agentErr(http.StatusConflict, "not_multi", "people get their own agent hosts only on a multi-user install")
	errNoPersonHost       = agentErr(http.StatusUnprocessableEntity, "invalid", "only an active person who may sign in gets an agent host")
	errPersonHostRetiring = agentErr(http.StatusConflict, "retiring", "the person's agent host is still retiring: a new one comes once it is gone")
)

// PersonHostScope is the scope, and so the lock, of a person's host on the server.
func PersonHostScope(userID int64) anorak_model.HostScope {
	return anorak_model.HostScope{Level: anorak_model.HostLevelPerson, OwnerID: userID}
}

// EnsurePersonHost returns the person's own agent host on a multi-user server, making it the first time
//. Only a new host comes with its token, once, for the container
// that will run it; Anorak keeps the hash only. An existing host is returned as it is, never with a new token, so
// asking again never cuts off a running container. While the person's last host is still retiring it is refused: the
// new one would take over its container before it finished.
func EnsurePersonHost(ctx context.Context, userID int64) (host *anorak_model.AgentRunner, token string, err error) {
	err = globallock.LockAndDo(ctx, anorak_model.HostScopeLockKey(PersonHostScope(userID)), func(ctx context.Context) error {
		release, err := globallock.Lock(ctx, anorak_model.AgentModeLockKey)
		if err != nil {
			return err
		}
		defer release()
		return db.WithTx(ctx, func(ctx context.Context) error {
			instance, err := anorak_model.GetAgentInstance(ctx)
			if err != nil {
				return err
			}
			if !instance.Multi() {
				return errNotMulti
			}
			person, err := user_model.GetUserByID(ctx, userID)
			if user_model.IsErrUserNotExist(err) {
				return errNoPersonHost
			}
			if err != nil {
				return err
			}
			if !person.IsIndividual() || !person.IsActive || person.ProhibitLogin {
				return errNoPersonHost
			}
			var hosts []*anorak_model.AgentRunner
			if err := db.GetEngine(ctx).Where(PersonHostScope(userID).Cond()).OrderBy("id").Find(&hosts); err != nil {
				return err
			}
			if len(hosts) > 1 {
				log.Error("%s agents: person %d has %d hosts, using the oldest", logPrefix, userID, len(hosts))
			}
			if len(hosts) > 0 {
				if !hosts[0].Active() {
					return errPersonHostRetiring
				}
				host = hosts[0]
				return nil
			}
			token = hex.EncodeToString(util.CryptoRandomBytes(20))
			host = &anorak_model.AgentRunner{
				Level: anorak_model.HostLevelPerson, OwnerID: userID, UUID: newAgentID(), Name: person.Name, State: anorak_model.HostActive,
				TokenSalt: util.CryptoRandomString(10), TokenLastEight: token[len(token)-8:], LastOnlineUnix: timeutil.TimeStamp(0),
			}
			host.TokenHash = auth_model.HashToken(token, host.TokenSalt)
			return db.Insert(ctx, host)
		})
	})
	if err != nil {
		return nil, "", err
	}
	if token != "" {
		audit.Record(ctx, audit_model.SystemAnorakPersonHostCreate, nil, "agent_host", host.Name, "agent_host_id", host.ID, "person_id", userID)
	}
	return host, token, nil
}

// IsPersonHost reports whether the host is a person's own host on the server.
func IsPersonHost(host *anorak_model.AgentRunner) bool {
	return host.Level == anorak_model.HostLevelPerson
}

// PersonAgentHosts lists every person's host on the server, active and retiring, oldest first.
func PersonAgentHosts(ctx context.Context) ([]*anorak_model.AgentRunner, error) {
	var hosts []*anorak_model.AgentRunner
	return hosts, db.GetEngine(ctx).Where(builder.Eq{"level": anorak_model.HostLevelPerson}).OrderBy("id").Find(&hosts)
}
