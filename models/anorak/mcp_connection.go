// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"gitea.dev/models/db"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// A person's MCP connection, from Connect until Disconnect.
const (
	MCPConnectionPending      = "pending"      // a sign-in started, nothing kept yet
	MCPConnectionConnected    = "connected"    // tokens kept
	MCPConnectionBroken       = "broken"       // the provider stopped accepting the sign-in: needs reconnecting
	MCPConnectionDisconnected = "disconnected" // a tombstone, so a late callback or refresh writes nothing
)

// MCPConnection is a person's sign-in to one MCP server address. Tokens are encrypted with SECRET_KEY. Generation
// goes up on every Connect start and Disconnect: only writes that read the current one land, and a row is never
// deleted and made again while a sign-in could still match it.
type MCPConnection struct {
	ID                 int64              `xorm:"pk autoincr"`
	OwnerID            int64              `xorm:"UNIQUE(owner_url) NOT NULL"`
	URLHash            string             `xorm:"UNIQUE(owner_url) VARCHAR(64) NOT NULL"`
	URL                string             `xorm:"TEXT NOT NULL"` // canonical, as nodes match it
	Name               string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	Resource           string             `xorm:"TEXT"` // RFC 9728's resource, which the tokens are for
	Issuer             string             `xorm:"TEXT"`
	TokenEndpoint      string             `xorm:"TEXT"` // refreshes go only here, as recorded at connect
	RevocationEndpoint string             `xorm:"TEXT"`
	ClientRef          int64              `xorm:"INDEX NOT NULL DEFAULT 0"` // anorak_mcp_client.id
	AccessToken        string             `xorm:"TEXT"`
	RefreshToken       string             `xorm:"TEXT"`
	TokenType          string             `xorm:"VARCHAR(40) NOT NULL DEFAULT ''"`
	ExpiryUnix         timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"` // 0: the provider named no expiry
	Scopes             string             `xorm:"TEXT"`               // granted, space-separated
	Status             string             `xorm:"VARCHAR(20) INDEX NOT NULL"`
	BrokenReason       string             `xorm:"TEXT"`
	Generation         int64              `xorm:"NOT NULL DEFAULT 0"`
	PendingFlow        string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"` // the latest sign-in's state hash
	ConnectedUnix      timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	LastUsedUnix       timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	ChatOff            bool               `xorm:"NOT NULL DEFAULT false"` // its person's chat tasks don't use it
	CreatedUnix        timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix        timeutil.TimeStamp `xorm:"updated INDEX"`
}

func (*MCPConnection) TableName() string { return "anorak_mcp_connection" }

// Shown reports whether the person's list shows it: it holds, or held, a sign-in.
func (c *MCPConnection) Shown() bool {
	return c.Status == MCPConnectionConnected || c.Status == MCPConnectionBroken
}

// MCP clients are the provider apps people sign in through.
const (
	MCPClientRegistered = "dcr"      // Anorak registered it (RFC 7591), shared per issuer
	MCPClientMetadata   = "metadata" // Anorak's client ID metadata document, shared per issuer
	MCPClientPerson     = "person"   // typed by its owner under Advanced
	MCPClientFile       = "file"     // named by a pipeline repo's server file: a reference, the secret stays an Actions secret
)

// MCPClient is a provider app. ClientSecret, encrypted with SECRET_KEY, is kept for registered and person-typed apps
// only; a file app's secret is read from CodeRepoID's (or its owner's) Actions secret SecretName at each use.
type MCPClient struct {
	ID           int64              `xorm:"pk autoincr"`
	Ident        string             `xorm:"UNIQUE VARCHAR(64) NOT NULL"` // MCPClientIdent
	Source       string             `xorm:"VARCHAR(10) NOT NULL"`
	Issuer       string             `xorm:"TEXT NOT NULL"`
	RedirectURI  string             `xorm:"TEXT NOT NULL"`
	ClientID     string             `xorm:"TEXT NOT NULL"`
	ClientSecret string             `xorm:"TEXT"`
	AuthMethod   string             `xorm:"VARCHAR(40) NOT NULL DEFAULT ''"`
	OwnerID      int64              `xorm:"INDEX NOT NULL DEFAULT 0"` // a person-typed app's owner
	CodeRepoID   int64              `xorm:"INDEX NOT NULL DEFAULT 0"`
	CIRepoID     int64              `xorm:"NOT NULL DEFAULT 0"`
	SecretName   string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	CreatedUnix  timeutil.TimeStamp `xorm:"created"`
}

func (*MCPClient) TableName() string { return "anorak_mcp_client" }

func init() {
	db.RegisterModel(new(MCPConnection))
	db.RegisterModel(new(MCPClient))
}

func hashText(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		fmt.Fprintf(h, "%d:%s", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// MCPURLHash keys a canonical server address.
func MCPURLHash(url string) string { return hashText(url) }

// MCPClientIdent is a client's identity: the source and what makes it that app.
func MCPClientIdent(source string, parts ...string) string {
	return hashText(append([]string{source}, parts...)...)
}

// MCPConnectionLockKey serializes every write of one person's connection to one address: connect, callback, refresh,
// disconnect and the sweep.
func MCPConnectionLockKey(ownerID int64, url string) string {
	return fmt.Sprintf("anorak_mcp_connection_%d_%s", ownerID, MCPURLHash(url))
}

// MCPOwnerLockKey serializes starting a person's sign-ins with deleting all their connections, so a sign-in started as
// their account is disabled can't leave a row behind. Take it before any MCPConnectionLockKey.
func MCPOwnerLockKey(ownerID int64) string {
	return fmt.Sprintf("anorak_mcp_owner_%d", ownerID)
}

// GetMCPConnection is the person's connection to the canonical url, nil without one.
func GetMCPConnection(ctx context.Context, ownerID int64, url string) (*MCPConnection, error) {
	c, has, err := db.Get[MCPConnection](ctx, builder.Eq{"owner_id": ownerID, "url_hash": MCPURLHash(url)})
	if err != nil || !has {
		return nil, err
	}
	return c, nil
}

func GetMCPConnectionByID(ctx context.Context, id int64) (*MCPConnection, error) {
	c, has, err := db.Get[MCPConnection](ctx, builder.Eq{"id": id})
	if err != nil || !has {
		return nil, err
	}
	return c, nil
}

// ListMCPConnections lists the person's connections that hold or held a sign-in, by name.
func ListMCPConnections(ctx context.Context, ownerID int64) ([]*MCPConnection, error) {
	cs := make([]*MCPConnection, 0, 4)
	return cs, db.GetEngine(ctx).Where(builder.Eq{"owner_id": ownerID}).
		And(builder.In("status", MCPConnectionConnected, MCPConnectionBroken)).OrderBy("name, id").Find(&cs)
}

// StartMCPConnection makes the person's row for url, pending when new, and moves it to a new generation whose sign-in
// flow is flowHash. Call under MCPConnectionLockKey.
func StartMCPConnection(ctx context.Context, ownerID int64, url, name, flowHash string) (*MCPConnection, error) {
	c, err := GetMCPConnection(ctx, ownerID, url)
	if err != nil {
		return nil, err
	}
	if c == nil {
		c = &MCPConnection{OwnerID: ownerID, URLHash: MCPURLHash(url), URL: url, Name: name, Status: MCPConnectionPending, Generation: 1, PendingFlow: flowHash}
		return c, db.Insert(ctx, c)
	}
	c.Generation++
	c.PendingFlow = flowHash
	cols := []string{"generation", "pending_flow"}
	if !c.Shown() {
		c.Status, c.Name = MCPConnectionPending, name
		cols = append(cols, "status", "name")
	}
	_, err = db.GetEngine(ctx).ID(c.ID).Cols(cols...).Update(c)
	return c, err
}

// UpdateMCPConnection writes cols of c only while its generation is still the one c was read at, and, when flowHash
// isn't empty, while that sign-in is still the latest. false: something newer won, nothing was written.
func UpdateMCPConnection(ctx context.Context, c *MCPConnection, flowHash string, cols ...string) (bool, error) {
	cond := builder.Eq{"id": c.ID, "generation": c.Generation}
	if flowHash != "" {
		cond["pending_flow"] = flowHash
	}
	n, err := db.GetEngine(ctx).Where(cond).Cols(cols...).Update(c)
	return n == 1, err
}

// SetMCPConnectionChatOff switches the person's chat tasks' use of their shown connection; false when it isn't one.
func SetMCPConnectionChatOff(ctx context.Context, ownerID, id int64, off bool) (bool, error) {
	n, err := db.GetEngine(ctx).Where(builder.Eq{"id": id, "owner_id": ownerID}.And(builder.In("status", MCPConnectionConnected, MCPConnectionBroken))).
		Cols("chat_off").Update(&MCPConnection{ChatOff: off})
	return n == 1, err
}

// TombstoneMCPConnection marks the connection disconnected, wipes its tokens and moves it to a new generation, so a
// late callback or refresh writes nothing. Call under MCPConnectionLockKey.
func TombstoneMCPConnection(ctx context.Context, c *MCPConnection) error {
	clientRef := c.ClientRef
	c.Generation++
	c.Status, c.AccessToken, c.RefreshToken, c.PendingFlow, c.BrokenReason, c.ClientRef, c.ChatOff = MCPConnectionDisconnected, "", "", "", "", 0, false
	if _, err := db.GetEngine(ctx).ID(c.ID).Cols("generation", "status", "access_token", "refresh_token", "pending_flow", "broken_reason", "client_ref", "chat_off").Update(c); err != nil {
		return err
	}
	return DeleteUnusedMCPClient(ctx, clientRef)
}

// IterateMCPConnections calls f for every connection, the sweep's walk.
func IterateMCPConnections(ctx context.Context, f func(ctx context.Context, c *MCPConnection) error) error {
	return db.Iterate(ctx, nil, f)
}

// DeleteMCPConnectionLocked deletes the connection under its lock, if it's still the one read.
func DeleteMCPConnectionLocked(ctx context.Context, c *MCPConnection, keep func(*MCPConnection) bool) error {
	return globallock.LockAndDo(ctx, MCPConnectionLockKey(c.OwnerID, c.URL), func(ctx context.Context) error {
		cur, err := GetMCPConnectionByID(ctx, c.ID)
		if err != nil || cur == nil || keep != nil && keep(cur) {
			return err
		}
		if _, err := db.GetEngine(ctx).ID(cur.ID).Delete(new(MCPConnection)); err != nil {
			return err
		}
		return DeleteUnusedMCPClient(ctx, cur.ClientRef)
	})
}

// DeleteMCPConnectionsOf deletes a person's connections, apps and needs, as their account is disabled; each under its lock,
// so a sign-in finishing meanwhile writes nothing.
func DeleteMCPConnectionsOf(ctx context.Context, ownerID int64) error {
	return globallock.LockAndDo(ctx, MCPOwnerLockKey(ownerID), func(ctx context.Context) error {
		cs := make([]*MCPConnection, 0, 4)
		if err := db.GetEngine(ctx).Where(builder.Eq{"owner_id": ownerID}).Find(&cs); err != nil {
			return err
		}
		for _, c := range cs {
			if err := DeleteMCPConnectionLocked(ctx, c, nil); err != nil {
				return err
			}
		}
		if _, err := db.GetEngine(ctx).Where(builder.Eq{"owner_id": ownerID}).Delete(new(MCPClient)); err != nil {
			return err
		}
		return DeleteMCPConnectNeedsOf(ctx, ownerID)
	})
}

// DeleteStaleMCPPersonClients deletes the apps people typed for sign-ins they never finished.
func DeleteStaleMCPPersonClients(ctx context.Context, before timeutil.TimeStamp) error {
	_, err := db.GetEngine(ctx).Where(builder.Eq{"source": MCPClientPerson}).And(builder.Lt{"created_unix": before}).
		And(builder.NotIn("id", builder.Select("client_ref").From("anorak_mcp_connection"))).Delete(new(MCPClient))
	return err
}

func GetMCPClient(ctx context.Context, id int64) (*MCPClient, error) {
	c, has, err := db.Get[MCPClient](ctx, builder.Eq{"id": id})
	if err != nil || !has {
		return nil, err
	}
	return c, nil
}

func GetMCPClientByIdent(ctx context.Context, ident string) (*MCPClient, error) {
	c, has, err := db.Get[MCPClient](ctx, builder.Eq{"ident": ident})
	if err != nil || !has {
		return nil, err
	}
	return c, nil
}

// SaveMCPClient inserts the app, or updates the one with its identity. A person's typed app has an identity per sign-in,
// so its secret replaces nothing before that sign-in finishes.
func SaveMCPClient(ctx context.Context, c *MCPClient) error {
	old, err := GetMCPClientByIdent(ctx, c.Ident)
	if err != nil {
		return err
	}
	if old == nil {
		return db.Insert(ctx, c)
	}
	c.ID = old.ID
	_, err = db.GetEngine(ctx).ID(old.ID).Cols("client_id", "client_secret", "auth_method", "redirect_uri", "secret_name").Update(c)
	return err
}

func DeleteMCPClient(ctx context.Context, id int64) error {
	_, err := db.GetEngine(ctx).ID(id).Delete(new(MCPClient))
	return err
}

// DeleteUnusedMCPClient deletes a person's or a file's app once no connection uses it; shared registrations stay.
func DeleteUnusedMCPClient(ctx context.Context, id int64) error {
	if id == 0 {
		return nil
	}
	used, err := db.GetEngine(ctx).Where(builder.Eq{"client_ref": id}).Exist(new(MCPConnection))
	if err != nil || used {
		return err
	}
	_, err = db.GetEngine(ctx).Where(builder.Eq{"id": id}).And(builder.In("source", MCPClientPerson, MCPClientFile)).Delete(new(MCPClient))
	return err
}
