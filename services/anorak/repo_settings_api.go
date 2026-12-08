// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"path"
	"slices"
	"strings"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	"gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	"gitea.dev/modules/lfs"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/storage"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
)

// The API of the repository settings pages Gitea has no API for:
// public access, Actions token permissions and collaborative owners, LFS objects.

const (
	publicAccessNotSet        = "not-set"
	publicAccessAnonymousRead = "anonymous-read"
	publicAccessEveryoneRead  = "everyone-read"
	publicAccessEveryoneWrite = "everyone-write"
)

// publicAccessUnits are the units the public access page lists, with the values each takes.
type publicAccessUnit struct {
	unit   unit.Type
	values []string
}

var publicAccessUnits = []publicAccessUnit{
	{unit.TypeCode, []string{publicAccessAnonymousRead, publicAccessEveryoneRead}},
	{unit.TypeIssues, []string{publicAccessAnonymousRead, publicAccessEveryoneRead}},
	{unit.TypePullRequests, []string{publicAccessAnonymousRead, publicAccessEveryoneRead}},
	{unit.TypeReleases, []string{publicAccessAnonymousRead, publicAccessEveryoneRead}},
	{unit.TypeWiki, []string{publicAccessAnonymousRead, publicAccessEveryoneRead, publicAccessEveryoneWrite}},
	{unit.TypeProjects, []string{publicAccessAnonymousRead, publicAccessEveryoneRead}},
	{unit.TypePackages, []string{publicAccessAnonymousRead, publicAccessEveryoneRead}},
	{unit.TypeActions, []string{publicAccessAnonymousRead, publicAccessEveryoneRead}},
}

func repoUnitOf(repo *repo_model.Repository, t unit.Type) *repo_model.RepoUnit {
	for _, u := range repo.Units {
		if u.Type == t {
			return u
		}
	}
	return nil
}

// RepoPublicAccessOf answers what people without access see of each unit the repository has, as the page shows it.
func RepoPublicAccessOf(ctx context.Context, repo *repo_model.Repository) (api.RepoPublicAccess, error) {
	if err := repo.LoadUnits(ctx); err != nil {
		return nil, err
	}
	out := api.RepoPublicAccess{}
	for _, pu := range publicAccessUnits {
		u := repoUnitOf(repo, pu.unit)
		if u == nil {
			continue
		}
		value := publicAccessNotSet
		switch {
		case u.EveryoneAccessMode == perm.AccessModeWrite:
			value = publicAccessEveryoneWrite
		case u.EveryoneAccessMode == perm.AccessModeRead:
			value = publicAccessEveryoneRead
		case u.AnonymousAccessMode == perm.AccessModeRead:
			value = publicAccessAnonymousRead
		}
		out[unitKey(pu.unit)] = value
	}
	return out, nil
}

// SetRepoPublicAccess changes the units given and keeps the others. Unlike the page, which stores "not set" for a value
// it doesn't take, a wrong one changes nothing and answers 422.
func SetRepoPublicAccess(ctx context.Context, repo *repo_model.Repository, set api.RepoPublicAccess) error {
	if err := repo.LoadUnits(ctx); err != nil {
		return err
	}
	changes := make([]*repo_model.RepoUnit, 0, len(set))
	for key, value := range set {
		t := unit.TypeFromKey(key)
		i := slices.IndexFunc(publicAccessUnits, func(pu publicAccessUnit) bool { return pu.unit == t })
		switch {
		case i < 0:
			return agentErr(http.StatusUnprocessableEntity, "invalid", "%q has no public access: use one of %s", key, strings.Join(publicAccessKeys(), ", "))
		case repoUnitOf(repo, t) == nil:
			return agentErr(http.StatusUnprocessableEntity, "invalid", "%s doesn't have %s", repo.FullName(), key)
		case value != publicAccessNotSet && !slices.Contains(publicAccessUnits[i].values, value):
			return agentErr(http.StatusUnprocessableEntity, "invalid", "%s takes %s or %s", key, publicAccessNotSet, strings.Join(publicAccessUnits[i].values, ", "))
		case value != publicAccessNotSet && setting.Repository.ForcePrivate:
			return agentErr(http.StatusUnprocessableEntity, "invalid", "this site keeps every repository private, so public access can only be %s", publicAccessNotSet)
		}
		ru := &repo_model.RepoUnit{RepoID: repo.ID, Type: t, AnonymousAccessMode: perm.AccessModeNone, EveryoneAccessMode: perm.AccessModeNone}
		switch value {
		case publicAccessAnonymousRead:
			ru.AnonymousAccessMode = perm.AccessModeRead
		case publicAccessEveryoneRead:
			ru.EveryoneAccessMode = perm.AccessModeRead
		case publicAccessEveryoneWrite:
			ru.EveryoneAccessMode = perm.AccessModeWrite
		}
		changes = append(changes, ru)
	}
	repo.Units = nil // read again by the answer
	return db.WithTx(ctx, func(ctx context.Context) error {
		for _, ru := range changes {
			if err := repo_model.UpdateRepoUnitPublicAccess(ctx, ru); err != nil {
				return err
			}
		}
		return nil
	})
}

func publicAccessKeys() []string {
	keys := make([]string, 0, len(publicAccessUnits))
	for _, pu := range publicAccessUnits {
		keys = append(keys, unitKey(pu.unit))
	}
	return keys
}

var errActionsOff = agentErr(http.StatusNotFound, "not_found", "Actions is off in this repository")

func repoActionsUnit(ctx context.Context, repo *repo_model.Repository) (*repo_model.RepoUnit, error) {
	u, err := repo.GetUnit(ctx, unit.TypeActions)
	if repo_model.IsErrUnitTypeNotExist(err) {
		return nil, errActionsOff
	}
	return u, err
}

func tokenLimitsAPI(p *repo_model.ActionsTokenPermissions) map[string]string {
	if p == nil {
		return nil
	}
	out := make(map[string]string, len(repo_model.ActionsTokenUnitTypes))
	for _, t := range repo_model.ActionsTokenUnitTypes {
		out[unitKey(t)] = p.UnitAccessModes[t].ToString()
	}
	return out
}

// RepoActionsTokenPermissionsOf answers what a repository's job tokens may do: its owner's settings unless it overrides
// them, as the page shows it.
func RepoActionsTokenPermissionsOf(ctx context.Context, repo *repo_model.Repository) (*api.ActionsTokenPermissions, error) {
	u, err := repoActionsUnit(ctx, repo)
	if err != nil {
		return nil, err
	}
	cfg := u.ActionsConfig()
	override := cfg.OverrideOwnerConfig
	if !override {
		owner, err := actions_model.GetOwnerActionsConfig(ctx, repo.OwnerID)
		if err != nil {
			return nil, err
		}
		mode, _ := util.EnumValue(owner.TokenPermissionMode)
		return &api.ActionsTokenPermissions{OverrideOwnerConfig: &override, TokenPermissionMode: string(mode), MaxTokenPermissions: tokenLimitsAPI(owner.MaxTokenPermissions)}, nil
	}
	return &api.ActionsTokenPermissions{OverrideOwnerConfig: &override, TokenPermissionMode: string(cfg.TokenPermissionMode), MaxTokenPermissions: tokenLimitsAPI(cfg.MaxTokenPermissions)}, nil
}

// ActionsTokenPermissionsEdit is a parsed EditActionsTokenPermissionsOption.
type ActionsTokenPermissionsEdit struct {
	api.EditActionsTokenPermissionsOption
	limitsGiven bool // max_token_permissions was in the body, null included
}

// ParseActionsTokenPermissionsEdit reads the body, telling a null max_token_permissions (no limit) from none.
func ParseActionsTokenPermissionsEdit(r io.Reader) (*ActionsTokenPermissionsEdit, error) {
	body, err := io.ReadAll(io.LimitReader(r, 64*1024))
	if err != nil {
		return nil, err
	}
	var e ActionsTokenPermissionsEdit
	var fields map[string]any
	if err := json.Unmarshal(body, &e.EditActionsTokenPermissionsOption); err != nil {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "the body isn't the JSON object this route takes: %v", err)
	}
	if err := json.Unmarshal(body, &fields); err != nil {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "the body isn't a JSON object")
	}
	_, e.limitsGiven = fields["max_token_permissions"]
	return &e, nil
}

func (e *ActionsTokenPermissionsEdit) mode() (repo_model.ActionsTokenPermissionMode, error) {
	mode, ok := util.EnumValue(repo_model.ActionsTokenPermissionMode(*e.TokenPermissionMode))
	if !ok {
		return "", agentErr(http.StatusUnprocessableEntity, "invalid", "token_permission_mode is permissive or restricted")
	}
	return mode, nil
}

// setLimits sets *limits to the body's max_token_permissions, nil for null (no limit).
func (e *ActionsTokenPermissionsEdit) setLimits(limits **repo_model.ActionsTokenPermissions) error {
	if e.MaxTokenPermissions == nil {
		*limits = nil
		return nil
	}
	parsed := repo_model.MakeActionsTokenPermissions(perm.AccessModeNone)
	for key, value := range e.MaxTokenPermissions {
		t := unit.TypeFromKey(key)
		if !slices.Contains(repo_model.ActionsTokenUnitTypes, t) {
			return agentErr(http.StatusUnprocessableEntity, "invalid", "max_token_permissions has no %q: its units are %s", key, strings.Join(tokenUnitKeys(), ", "))
		}
		if !slices.Contains([]string{"none", "read", "write"}, value) {
			return agentErr(http.StatusUnprocessableEntity, "invalid", "max_token_permissions.%s is none, read or write", key)
		}
		parsed.UnitAccessModes[t] = perm.ParseAccessMode(value, perm.AccessModeRead, perm.AccessModeWrite)
	}
	*limits = &parsed
	return nil
}

func tokenUnitKeys() []string {
	keys := make([]string, 0, len(repo_model.ActionsTokenUnitTypes))
	for _, t := range repo_model.ActionsTokenUnitTypes {
		keys = append(keys, unitKey(t))
	}
	return keys
}

// EditRepoActionsTokenPermissions changes a repository's token settings. Its own mode and limit apply only while it
// overrides its owner's, so changing them needs override_owner_config true; turning it on starts from the owner's
// settings, so the tokens don't change until the mode or limit does.
func EditRepoActionsTokenPermissions(ctx context.Context, repo *repo_model.Repository, e *ActionsTokenPermissionsEdit) error {
	if e.AllowedCrossRepos != nil {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "allowed_cross_repos belongs to the owner's settings: /orgs/{org}/actions/permissions or /user/actions/permissions")
	}
	u, err := repoActionsUnit(ctx, repo)
	if err != nil {
		return err
	}
	cfg := u.ActionsConfig()
	override := cfg.OverrideOwnerConfig
	if e.OverrideOwnerConfig != nil {
		override = *e.OverrideOwnerConfig
	}
	if !override && (e.TokenPermissionMode != nil || e.limitsGiven) {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "the repository follows its owner's settings: send override_owner_config true to give it its own")
	}
	if override && !cfg.OverrideOwnerConfig {
		owner, err := actions_model.GetOwnerActionsConfig(ctx, repo.OwnerID)
		if err != nil {
			return err
		}
		cfg.TokenPermissionMode, _ = util.EnumValue(owner.TokenPermissionMode)
		cfg.MaxTokenPermissions = owner.MaxTokenPermissions
	}
	cfg.OverrideOwnerConfig = override
	if e.TokenPermissionMode != nil {
		if cfg.TokenPermissionMode, err = e.mode(); err != nil {
			return err
		}
	}
	if e.limitsGiven {
		if err := e.setLimits(&cfg.MaxTokenPermissions); err != nil {
			return err
		}
	}
	return repo_model.UpdateRepoUnitConfig(ctx, u)
}

// OwnerActionsTokenPermissionsOf answers an organization's or a user's Actions settings, as their page shows them.
func OwnerActionsTokenPermissionsOf(ctx context.Context, ownerID int64) (*api.ActionsTokenPermissions, error) {
	cfg, err := actions_model.GetOwnerActionsConfig(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	repos, err := repo_model.GetRepositoriesMapByIDs(ctx, cfg.AllowedCrossRepoIDs)
	if err != nil {
		return nil, err
	}
	names := []string{}
	for _, id := range cfg.AllowedCrossRepoIDs {
		if r, ok := repos[id]; ok && r.OwnerID == ownerID {
			names = append(names, r.Name)
		}
	}
	mode, _ := util.EnumValue(cfg.TokenPermissionMode)
	return &api.ActionsTokenPermissions{TokenPermissionMode: string(mode), MaxTokenPermissions: tokenLimitsAPI(cfg.MaxTokenPermissions), AllowedCrossRepos: names}, nil
}

// EditOwnerActionsTokenPermissions changes an organization's or a user's Actions settings.
func EditOwnerActionsTokenPermissions(ctx context.Context, ownerID int64, e *ActionsTokenPermissionsEdit) error {
	if e.OverrideOwnerConfig != nil {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "override_owner_config belongs to a repository's settings")
	}
	cfg, err := actions_model.GetOwnerActionsConfig(ctx, ownerID)
	if err != nil {
		return err
	}
	if e.TokenPermissionMode != nil {
		if cfg.TokenPermissionMode, err = e.mode(); err != nil {
			return err
		}
	}
	if e.limitsGiven {
		if err := e.setLimits(&cfg.MaxTokenPermissions); err != nil {
			return err
		}
	}
	if e.AllowedCrossRepos != nil {
		ids := make([]int64, 0, len(e.AllowedCrossRepos))
		for _, name := range e.AllowedCrossRepos {
			r, err := repo_model.GetRepositoryByName(ctx, ownerID, name)
			if repo_model.IsErrRepoNotExist(err) {
				return agentErr(http.StatusUnprocessableEntity, "invalid", "allowed_cross_repos: the owner has no repository %q", name)
			} else if err != nil {
				return err
			}
			if !slices.Contains(ids, r.ID) {
				ids = append(ids, r.ID)
			}
		}
		cfg.AllowedCrossRepoIDs = ids
	}
	return actions_model.SetOwnerActionsConfig(ctx, ownerID, cfg)
}

// CollaborativeOwnersOf lists the owners whose private repositories' workflows may use this private repository's
// Actions.
func CollaborativeOwnersOf(ctx context.Context, repo *repo_model.Repository) ([]*user_model.User, error) {
	u, err := repoActionsUnit(ctx, repo)
	if err != nil {
		return nil, err
	}
	return user_model.GetUsersByIDs(ctx, u.ActionsConfig().CollaborativeOwnerIDs)
}

// SetCollaborativeOwner adds or removes a collaborative owner. The page offers them only for a private repository.
func SetCollaborativeOwner(ctx context.Context, repo *repo_model.Repository, name string, add bool) error {
	if !repo.IsPrivate {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "only a private repository has collaborative owners")
	}
	u, err := repoActionsUnit(ctx, repo)
	if err != nil {
		return err
	}
	owner, err := user_model.GetUserByName(ctx, name)
	if errors.Is(err, util.ErrNotExist) {
		return agentErr(http.StatusNotFound, "not_found", "no user or organization %q", name)
	} else if err != nil {
		return err
	}
	cfg := u.ActionsConfig()
	switch {
	case add:
		cfg.AddCollaborativeOwner(owner.ID)
	case !cfg.IsCollaborativeOwner(owner.ID):
		return agentErr(http.StatusNotFound, "not_found", "%s isn't a collaborative owner of %s", owner.Name, repo.FullName())
	default:
		cfg.RemoveCollaborativeOwner(owner.ID)
	}
	return repo_model.UpdateRepoUnitConfig(ctx, u)
}

var errLFSOff = agentErr(http.StatusNotFound, "not_found", "this site doesn't serve Git LFS")

// LFSObjectsOf lists a page of the LFS objects stored for a repository, and how many there are.
func LFSObjectsOf(ctx context.Context, repo *repo_model.Repository, opts db.ListOptions) ([]api.LFSObject, int64, error) {
	if !setting.LFS.StartServer {
		return nil, 0, errLFSOff
	}
	total, err := git_model.CountLFSMetaObjects(ctx, repo.ID)
	if err != nil {
		return nil, 0, err
	}
	objects, err := git_model.GetLFSMetaObjects(ctx, repo.ID, opts.Page, opts.PageSize)
	if err != nil {
		return nil, 0, err
	}
	out := make([]api.LFSObject, 0, len(objects))
	for _, o := range objects {
		out = append(out, api.LFSObject{Oid: o.Oid, Size: o.Size, Created: o.CreatedUnix.AsTime()})
	}
	return out, total, nil
}

// DeleteLFSObject deletes a repository's LFS object as the settings page does: its content goes from the store too once
// no repository has it.
func DeleteLFSObject(ctx context.Context, repo *repo_model.Repository, oid string) error {
	if !setting.LFS.StartServer {
		return errLFSOff
	}
	if !(lfs.Pointer{Oid: oid}).IsValid() {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "%q isn't an LFS object ID", oid)
	}
	if _, err := git_model.GetLFSMetaObjectByOid(ctx, repo.ID, oid); errors.Is(err, util.ErrNotExist) {
		return agentErr(http.StatusNotFound, "not_found", "%s has no LFS object %s", repo.FullName(), oid)
	} else if err != nil {
		return err
	}
	count, err := git_model.RemoveLFSMetaObjectByOid(ctx, repo.ID, oid)
	if err != nil {
		return err
	}
	if count == 0 { // the store can't be locked, as on the page
		return storage.LFS.Delete(path.Join(oid[0:2], oid[2:4], oid[4:]))
	}
	return nil
}

func unitKey(t unit.Type) string {
	return unit.Units[t].NameKey
}

// publicAccessWords say what a public access change shows, unit by unit.
func publicAccessWords(names map[string]string, body map[string]any) string {
	meaning := map[string]string{
		publicAccessNotSet:        "only people with access",
		publicAccessAnonymousRead: "everyone reads it, signed in or not",
		publicAccessEveryoneRead:  "every signed-in user reads it",
		publicAccessEveryoneWrite: "every signed-in user edits it",
	}
	parts := make([]string, 0, len(body))
	for _, k := range slices.Sorted(maps.Keys(body)) {
		v, _ := body[k].(string)
		parts = append(parts, strings.TrimPrefix(k, "repo.")+": "+cmp.Or(meaning[v], bodyWord(body, k)))
	}
	return "Change what people without access see of " + names["repo"] + ", private or not: " + cmp.Or(strings.Join(parts, "; "), "nothing")
}

// actionsTokenWords say what an Actions token settings change sets, for a repository, an organization or the driver.
func actionsTokenWords(target string) func(map[string]string, map[string]any) string {
	return func(names map[string]string, body map[string]any) string {
		whose := "your repositories"
		switch target {
		case "repo":
			whose = names["repo"]
		case "org":
			whose = "organization " + names["org"] + "'s repositories"
		}
		return editWords("Change what the Actions job tokens of "+whose+" may do", "", "", body, map[string]string{
			"override_owner_config": "own settings instead of the owner's %s", "token_permission_mode": "mode %s",
			"max_token_permissions": "at most %s", "allowed_cross_repos": "repositories whose tokens may read the others %s",
		})
	}
}
