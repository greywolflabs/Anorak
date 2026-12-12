// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"slices"
	"time"

	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// ModelServerStatus is what a model server's last check found.
type ModelServerStatus string

const (
	ModelServerUnchecked  ModelServerStatus = ""
	ModelServerAnswers    ModelServerStatus = "answers"
	ModelServerNoAnswer   ModelServerStatus = "no_answer"
	ModelServerKeyRefused ModelServerStatus = "key_refused"
	ModelServerError      ModelServerStatus = "error"
)

// MaxOwnModelServers bounds a person's own model servers on one host.
const MaxOwnModelServers = 8

// ModelServer is a model server on an agent host, which the host's engines can run on beside a sign-in
//: a person's own, or for OwnerID 0 the host admin's for
// everyone on it. Revision changes with every edit of its address, key, name or ticks, so a check queued before one
// never lands on it.
type ModelServer struct {
	ID             int64                   `xorm:"pk autoincr"`
	RunnerID       int64                   `xorm:"UNIQUE(runner_owner_name) INDEX NOT NULL"`
	OwnerID        int64                   `xorm:"UNIQUE(runner_owner_name) INDEX NOT NULL"`
	Name           string                  `xorm:"VARCHAR(64) NOT NULL"`
	LowerName      string                  `xorm:"VARCHAR(64) UNIQUE(runner_owner_name) NOT NULL"`
	URL            string                  `xorm:"TEXT NOT NULL"` // as agent.CleanServerURL keeps it
	KeyEnc         string                  `xorm:"TEXT"`          // "" for none
	Engines        []string                `xorm:"JSON TEXT"`     // the engines ticked to use it
	Kinds          []agent.ModelServerKind `xorm:"JSON TEXT"`     // what worked in the last full check
	Models         []agent.ModelInfo       `xorm:"JSON TEXT"`
	Status         ModelServerStatus       `xorm:"VARCHAR(16) NOT NULL DEFAULT ''"`
	Problem        string                  `xorm:"VARCHAR(32) NOT NULL DEFAULT ''"`
	CheckedUnix    timeutil.TimeStamp      `xorm:"NOT NULL DEFAULT 0"`
	AnsweredUnix   timeutil.TimeStamp      `xorm:"NOT NULL DEFAULT 0"`
	Revision       int64                   `xorm:"NOT NULL DEFAULT 0"`
	AppliedCheckID int64                   `xorm:"NOT NULL DEFAULT 0"` // the newest check it took, which an older one's late result never replaces
	CreatedUnix    timeutil.TimeStamp      `xorm:"created"`
	UpdatedUnix    timeutil.TimeStamp      `xorm:"updated"`
}

func (*ModelServer) TableName() string { return "anorak_model_server" }

// Uses reports whether engine runs on the server: ticked, and its kind worked in the last full check.
func (s *ModelServer) Uses(engine string) bool {
	kind := agent.ModelServerKindOf(engine)
	return kind != "" && slices.Contains(s.Engines, engine) && slices.Contains(s.Kinds, kind)
}

type ModelServerCheckState string

const (
	ModelCheckQueued  ModelServerCheckState = "queued"
	ModelCheckClaimed ModelServerCheckState = "claimed"
	ModelCheckDone    ModelServerCheckState = "done"
)

// ModelServerCheck is a check of a model server a host runs (agent.ModelServerCheck): of a saved server as it was at
// Revision, or of a form's address and key, for a new server (ServerID 0) or an edit. The key goes with the row, which
// goes 10 minutes after it ends.
type ModelServerCheck struct {
	ID          int64                        `xorm:"pk autoincr"`
	ServerID    int64                        `xorm:"INDEX NOT NULL DEFAULT 0"`
	Revision    int64                        `xorm:"NOT NULL DEFAULT 0"`
	RunnerID    int64                        `xorm:"INDEX NOT NULL"`
	Person      int64                        `xorm:"INDEX NOT NULL DEFAULT 0"` // whose OS user checks; 0 the host's own account
	URL         string                       `xorm:"TEXT NOT NULL"`
	KeyEnc      string                       `xorm:"TEXT"`
	Full        bool                         `xorm:"NOT NULL DEFAULT false"`
	Form        bool                         `xorm:"NOT NULL DEFAULT false"` // a form's, whose result only its Save applies
	Model       string                       `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	State       ModelServerCheckState        `xorm:"VARCHAR(16) INDEX NOT NULL"`
	ClaimGen    int64                        `xorm:"NOT NULL DEFAULT 0"`
	ExpiresUnix timeutil.TimeStamp           `xorm:"NOT NULL DEFAULT 0"` // the pickup's end while queued, the claim's once claimed
	Result      agent.ModelServerCheckResult `xorm:"JSON TEXT"`
	RequestedBy int64                        `xorm:"NOT NULL DEFAULT 0"` // 0 for Anorak's own
	CreatedUnix timeutil.TimeStamp           `xorm:"created"`
	UpdatedUnix timeutil.TimeStamp           `xorm:"updated"`
}

func (*ModelServerCheck) TableName() string { return "anorak_model_server_check" }

// ModelServerOff is a person who turned the host admin's model server off for their own agents.
type ModelServerOff struct {
	ID          int64              `xorm:"pk autoincr"`
	ServerID    int64              `xorm:"UNIQUE(server_user) NOT NULL"`
	UserID      int64              `xorm:"UNIQUE(server_user) INDEX NOT NULL"`
	RunnerID    int64              `xorm:"INDEX NOT NULL"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (*ModelServerOff) TableName() string { return "anorak_model_server_off" }

func init() {
	db.RegisterModel(new(ModelServer))
	db.RegisterModel(new(ModelServerCheck))
	db.RegisterModel(new(ModelServerOff))
}

// ModelServerOffFor are the people who turned the admin's server off.
func ModelServerOffFor(ctx context.Context, serverID int64) ([]int64, error) {
	var ids []int64
	return ids, db.GetEngine(ctx).Table(new(ModelServerOff)).Where(builder.Eq{"server_id": serverID}).Cols("user_id").Find(&ids)
}

// SetModelServerOff turns the admin's server off for the person's agents, or back on.
func SetModelServerOff(ctx context.Context, s *ModelServer, userID int64, off bool) error {
	if !off {
		_, err := db.GetEngine(ctx).Where(builder.Eq{"server_id": s.ID, "user_id": userID}).Delete(new(ModelServerOff))
		return err
	}
	has, err := db.Exist[ModelServerOff](ctx, builder.Eq{"server_id": s.ID, "user_id": userID})
	if err != nil || has {
		return err
	}
	return db.Insert(ctx, &ModelServerOff{ServerID: s.ID, UserID: userID, RunnerID: s.RunnerID})
}

// ModelServerCheckKept is how long an ended or lapsed check stays, for the page that asked.
const ModelServerCheckKept = 10 * time.Minute

// DeleteOldModelServerChecks deletes the checks that ended or lapsed long enough ago, their keys with them.
func DeleteOldModelServerChecks(ctx context.Context) error {
	old := timeutil.TimeStamp(time.Now().Add(-ModelServerCheckKept).Unix())
	_, err := db.GetEngine(ctx).Where(builder.Or(
		builder.Eq{"state": ModelCheckDone}.And(builder.Lt{"updated_unix": old}),
		builder.Neq{"state": ModelCheckDone}.And(builder.Lt{"expires_unix": old}),
	)).Delete(new(ModelServerCheck))
	return err
}

// SyncModelServerConnections keeps the server's connection rows on host, one per person and engine the host runs on
// model servers, connected while the server Uses it: for a person's own server its owner's, for the admin's those of
// people, the host's, who left it on. It returns the people whose rows changed.
func SyncModelServerConnections(ctx context.Context, s *ModelServer, host *AgentRunner, people []int64) (changed []int64, err error) {
	err = db.WithTx(ctx, func(ctx context.Context) error {
		owners := []int64{s.OwnerID}
		if s.OwnerID == 0 {
			off, err := ModelServerOffFor(ctx, s.ID)
			if err != nil {
				return err
			}
			owners = slices.DeleteFunc(slices.Clone(people), func(id int64) bool { return id == 0 || slices.Contains(off, id) })
		}
		var rows []*AgentConnection
		if err := db.GetEngine(ctx).Where(builder.Eq{"model_server_id": s.ID}).Find(&rows); err != nil {
			return err
		}
		var engines []string
		if host.Active() {
			for _, e := range host.Capabilities.Engines {
				if host.Capabilities.RunsModelServers(e.Name) {
					engines = append(engines, e.Name)
				}
			}
		}
		touched := func(owner int64) {
			if !slices.Contains(changed, owner) {
				changed = append(changed, owner)
			}
		}
		now := timeutil.TimeStampNow()
		for _, owner := range owners {
			for _, engine := range engines {
				status := ConnectionDisconnected
				if s.Uses(engine) {
					status = ConnectionConnected
				}
				i := slices.IndexFunc(rows, func(c *AgentConnection) bool { return c.Engine == engine && c.OwnerID == owner })
				if i < 0 {
					touched(owner)
					if err := db.Insert(ctx, &AgentConnection{
						OwnerID: owner, RunnerID: s.RunnerID, Engine: engine, ModelServerID: s.ID, Login: agent.LoginModelServer, Status: status, CheckedUnix: now,
					}); err != nil {
						return err
					}
					continue
				}
				c := rows[i]
				rows = slices.Delete(rows, i, i+1)
				if c.Status == status {
					continue
				}
				touched(owner)
				if _, err := db.GetEngine(ctx).ID(c.ID).Cols("status", "checked_unix").Update(&AgentConnection{Status: status, CheckedUnix: now}); err != nil {
					return err
				}
			}
		}
		for _, c := range rows {
			touched(c.OwnerID)
			if _, err := db.DeleteByID[AgentConnection](ctx, c.ID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return changed, nil
}

// DeleteModelServer deletes the server, its connection rows and who turned it off. Its checks lapse on their own, and
// a result for it lands on the check only.
func DeleteModelServer(ctx context.Context, id int64) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		if _, err := db.GetEngine(ctx).Where(builder.Eq{"model_server_id": id}).Delete(new(AgentConnection)); err != nil {
			return err
		}
		if _, err := db.GetEngine(ctx).Where(builder.Eq{"server_id": id}).Delete(new(ModelServerOff)); err != nil {
			return err
		}
		_, err := db.DeleteByID[ModelServer](ctx, id)
		return err
	})
}

// oldConnectionIndex is the sign-in's unique index from before model servers, one row per person, host and engine.
const oldConnectionIndex = "owner_runner_engine"

// DropOldConnectionIndex drops oldConnectionIndex, which would refuse a model server's row beside a sign-in, where
// table sync left it. It runs at init and is idempotent.
func DropOldConnectionIndex(ctx context.Context) error {
	sess, ok := db.GetEngine(ctx).(db.Session)
	if !ok {
		return errors.New("DropOldConnectionIndex must not run in a transaction")
	}
	engine := sess.Engine()
	table := new(AgentConnection).TableName()
	indexes, err := engine.Dialect().GetIndexes(engine.DB(), ctx, table)
	if err != nil {
		return err
	}
	for _, index := range indexes {
		if index.Name == oldConnectionIndex {
			if _, err := sess.Exec(engine.Dialect().DropIndexSQL(table, index)); err != nil {
				return err
			}
		}
	}
	return nil
}
