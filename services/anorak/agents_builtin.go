// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"github.com/google/uuid"
	"xorm.io/builder"
)

// builtinHostLockKey serializes setting up the built-in host, so two installs never make two.
const builtinHostLockKey = "anorak_builtin_host"

var builtinTokenRe = regexp.MustCompile(`^[0-9a-f]{40}$`)

// ErrBuiltinHostTaken is a built-in host set up already with other credentials than those given.
var ErrBuiltinHostTaken = errors.New("the instance has a built-in agent host with other credentials already: remove it in Site Administration > Agents first")

// ProvisionBuiltinHost records the instance's own agent host, which the install sets up on the server
//, with the UUID and token the install made and keeps in the
// host's config, and makes it the default host of every repo that never chose one. It is idempotent: the same UUID
// and token find the host again. No registration token is made, and the token is kept as a hash only.
func ProvisionBuiltinHost(ctx context.Context, hostUUID, token, name string) (*anorak_model.AgentRunner, error) {
	name = strings.TrimSpace(name)
	if _, err := uuid.Parse(hostUUID); err != nil || len(hostUUID) != 36 {
		return nil, errors.New("the host's UUID must be a UUID")
	}
	if !builtinTokenRe.MatchString(token) {
		return nil, errors.New("the host's token must be 40 lowercase hex characters")
	}
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 255 {
		return nil, errors.New("the host's name is 1 to 255 characters")
	}
	var host *anorak_model.AgentRunner
	err := globallock.LockAndDo(ctx, builtinHostLockKey, func(ctx context.Context) error {
		return db.WithTx(ctx, func(ctx context.Context) error {
			instance, err := anorak_model.GetAgentInstance(ctx)
			if err != nil {
				return err
			}
			existing, has, err := db.Get[anorak_model.AgentRunner](ctx, builder.Eq{"uuid": hostUUID})
			if err != nil {
				return err
			}
			if has {
				if !existing.Builtin || !existing.Active() || !util.CryptoConstTimeEqual(existing.TokenHash, auth_model.HashToken(token, existing.TokenSalt)) {
					return ErrBuiltinHostTaken
				}
				host = existing
			} else {
				if taken, err := db.Exist[anorak_model.AgentRunner](ctx, builder.Eq{"builtin": true, "state": anorak_model.HostActive}); err != nil || taken {
					return util.Iif(err != nil, err, ErrBuiltinHostTaken)
				}
				host = &anorak_model.AgentRunner{
					Level: anorak_model.HostLevelInstance, UUID: hostUUID, Name: name, Builtin: true, State: anorak_model.HostActive,
					TokenSalt: util.CryptoRandomString(10), TokenLastEight: token[len(token)-8:], LastOnlineUnix: timeutil.TimeStamp(0),
				}
				host.TokenHash = auth_model.HashToken(token, host.TokenSalt)
				if err := db.Insert(ctx, host); err != nil {
					return err
				}
			}
			// the default the transaction read must still be there, which fences a provisioning in another process
			err = anorak_model.SetAgentDefaultHost(ctx, instance.DefaultHostID, host.ID)
			if errors.Is(err, anorak_model.ErrAgentInstanceChanged) {
				return ErrBuiltinHostTaken
			}
			return err
		})
	})
	return host, err
}
