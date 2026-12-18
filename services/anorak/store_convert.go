// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/organization"
	perm_model "gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	system_model "gitea.dev/models/system"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"

	"xorm.io/builder"
)

// ownStoreNormalizeKey marks the one-time pick of each repository's own store among the pipeline repos made for it.
const ownStoreNormalizeKey = "anorak_own_store_normalize"

// NormalizeOwnStores leaves every repository at most one own store, once, and links each store kept to its repository.
func NormalizeOwnStores(ctx context.Context) error {
	release, err := globallock.Lock(ctx, ownStoreNormalizeKey)
	if err != nil {
		return err
	}
	defer release()
	if done, err := system_model.GetAppStateContent(ctx, ownStoreNormalizeKey); err != nil || done != "" {
		return err
	}
	kept, err := anorak_model.NormalizeOwnStores(ctx)
	if err != nil {
		return err
	}
	for codeID, storeID := range kept {
		if _, err := anorak_model.AddCILink(ctx, codeID, storeID, 0); err != nil {
			return err
		}
	}
	return system_model.SaveAppStateContent(ctx, ownStoreNormalizeKey, "done")
}

// ConvertStoreFault fails a store's conversion at a step ("access": inside its transaction, "converted": after it), for
// tests of a restart half-way.
var ConvertStoreFault = func(step string) error { return nil }

// ConvertOwnStores makes every hidden pipeline store an ordinary pipeline repository, each with the access it gave, and
// "only admins put changes live" where its code repository didn't let writers promote. Where ordinary rows can't give
// that access exactly, it gives less, never more, and a notice tells site admins what changed (planStoreAccess). One
// that fails stays locked (putlive.Pending) and is tried again at the next start.
func ConvertOwnStores(ctx context.Context) {
	ids, err := anorak_model.ListStoreIDs(ctx)
	if err != nil {
		log.Error("%s list the pipeline stores: %v", logPrefix, err)
		return
	}
	for _, id := range ids {
		if err := convertOwnStore(ctx, id); err != nil {
			log.Error("%s convert the pipeline store %d: %v", logPrefix, id, err)
		}
	}
}

func convertOwnStore(ctx context.Context, storeID int64) error {
	if fleet, err := anorak_model.IsFleetRepo(ctx, storeID); err != nil || fleet {
		return err
	}
	store, err := repo_model.GetRepositoryByID(ctx, storeID)
	if err != nil {
		return err
	}
	codeID, err := anorak_model.CreatedFor(ctx, storeID)
	if err != nil || codeID == 0 {
		return err
	}
	code, err := repo_model.GetRepositoryByID(ctx, codeID)
	if err != nil && !repo_model.IsErrRepoNotExist(err) {
		return err
	}
	if code == nil || code.OwnerID != store.OwnerID { // left behind by a transfer: its own rows already give its access
		err = withStartRulesLock(ctx, store.ID, func() error {
			return db.WithTx(ctx, func(ctx context.Context) error {
				return anorak_model.ConvertStore(ctx, store.ID, codeID, false)
			})
		})
	} else {
		err = globallock.LockAndDo(ctx, fmt.Sprintf("anorak_own_store_%d", code.ID), func(ctx context.Context) error {
			return withLinkLocks(ctx, code.ID, store.ID, func() error { return convertStoreLocked(ctx, store, code) })
		})
	}
	if err != nil {
		return err
	}
	if err := ConvertStoreFault("converted"); err != nil {
		return err
	}
	// its runs-here rows, made off; on a failure ReconcileStartRules tries again, and the flag waits for it
	return SyncStartRules(ctx, store, TriggerChangeBy{}, true)
}

func withStartRulesLock(ctx context.Context, storeID int64, fn func() error) error {
	release, err := startRulesLock(ctx, storeID)
	if err != nil {
		return err
	}
	defer release()
	return fn()
}

// convertStoreLocked converts store, code's own, holding the store's locks.
func convertStoreLocked(ctx context.Context, store, code *repo_model.Repository) error {
	if id, err := anorak_model.CreatedFor(ctx, store.ID); err != nil || id != code.ID {
		return err // converted meanwhile
	}
	a, err := planStoreAccess(ctx, store, code)
	if err != nil {
		return err
	}
	if _, err := anorak_model.AddCILink(ctx, code.ID, store.ID, 0); err != nil { // outside the transaction, as it must
		return err
	}
	return db.WithTx(ctx, func(ctx context.Context) error {
		if err := a.write(ctx, store); err != nil {
			return err
		}
		if err := ConvertStoreFault("access"); err != nil {
			return err
		}
		if err := anorak_model.ClearLinkAuthor(ctx, code.ID, store.ID); err != nil {
			return err
		}
		if err := anorak_model.ConvertStore(ctx, store.ID, code.ID, !a.promote); err != nil {
			return err
		}
		if err := store.LoadOwner(ctx); err != nil {
			return err
		}
		if err := access_model.RecalculateAccesses(ctx, store); err != nil {
			return err
		}
		if changes := a.changes(); len(changes) > 0 {
			return system_model.CreateNotice(ctx, system_model.NoticeRepository, "%s, the pipeline store of %s, is now an ordinary pipeline repository. Its settings couldn't give exactly the store's access, so nobody got more and: %s.", store.FullName(), code.FullName(), strings.Join(changes, "; "))
		}
		return nil
	})
}

// storeAccess is what gives a store's access once it is an ordinary repository: the code repo's collaborators and teams,
// and its Code unit's public modes on Code and Pull requests, each as the store's rule turns it out (expectedMode).
// Where that can't be given exactly, it gives less: the changes say what.
type storeAccess struct {
	promote       bool // the code repo lets writers promote
	collaborators []*repo_model.Collaboration
	teams         []*organization.Team
	units         []*repo_model.RepoUnit // Code and Pull requests, with their public modes to write
	unitsOff      []unit.Type            // the store's other units, turned off
	private       bool                   // made private, as its code repo is
	stayPrivate   bool                   // private while its code repo is public, so its public no longer reads it
	noPublicCode  bool                   // made private, as its public code repo has no Code unit, which the store's public read
	teamsOff      []string               // teams whose people are given access by name instead
	byName        []string               // those people
	codeOff       bool                   // its code repo has Code off, so the store gave only admins anything
	none          []string               // with Code off, the code repo's other people, given nothing as before
}

// changes are what a's conversion gives less of than the store did, as the notice tells them.
func (a *storeAccess) changes() []string {
	var out []string
	if len(a.unitsOff) > 0 {
		names := make([]string, 0, len(a.unitsOff))
		for _, t := range a.unitsOff {
			names = append(names, unitName(t))
		}
		out = append(out, "turned off "+strings.Join(names, ", ")+" (a store has only Code and Pull requests; the data stays, an admin can turn them on again)")
	}
	if a.private {
		out = append(out, "made private, as its code repository is")
	}
	if a.noPublicCode {
		out = append(out, "made private, as its public code repository has Code turned off, so the public never read the store")
	}
	if a.stayPrivate {
		out = append(out, "kept private, as it was set, though its code repository is public: only people given access read it")
	}
	if a.codeOff {
		s := "its code repository has Code turned off, so the store gave only its admins access, and only they have it now"
		if len(a.none) > 0 {
			s += ": " + strings.Join(a.none, ", ") + " read the code repository but get nothing here, as before"
		}
		out = append(out, s)
	}
	if len(a.teamsOff) > 0 && a.codeOff {
		out = append(out, "teams "+strings.Join(a.teamsOff, ", ")+" were left off, as they gave nothing with Code turned off")
	} else if len(a.teamsOff) > 0 {
		out = append(out, "teams "+strings.Join(a.teamsOff, ", ")+" give a different access to Code and Pull requests than the store did, so they were left off and their people ("+strings.Join(a.byName, ", ")+") were given the store's access by name; new members of those teams don't get it")
	}
	return out
}

// expectedMode is what a store gave on its unit t to a non-admin of its code repo with mode c on its Code unit: at most
// read on every unit, write on Code, and on Pull requests too where writers promote. A unit's admin mode is no admin.
func expectedMode(c perm_model.AccessMode, t unit.Type, promote bool) perm_model.AccessMode {
	m := min(c, perm_model.AccessModeWrite)
	if t == unit.TypeCode || t == unit.TypePullRequests && promote {
		return m
	}
	return min(m, perm_model.AccessModeRead)
}

// StoreRule is what a store gave on its unit t to a person with codePerm on its code repo, and whether they could put
// changes live: admins and owners their mode, else expectedMode. For checking a conversion against it.
func StoreRule(codePerm access_model.Permission, t unit.Type, promote bool) (perm_model.AccessMode, bool) {
	if codePerm.IsAdmin() {
		return codePerm.AccessMode, true
	}
	m := expectedMode(codePerm.UnitAccessMode(unit.TypeCode), unit.TypeCode, promote)
	return expectedMode(codePerm.UnitAccessMode(unit.TypeCode), t, promote), m >= perm_model.AccessModeWrite && promote
}

// ordinaryMode is what an ordinary repository with the store's rule gives on t to a non-admin with mode on t and code
// on Code: pull requests at most read where only admins put changes live (onlyAdminsPutLive).
func ordinaryMode(code, mode perm_model.AccessMode, t unit.Type, promote bool) perm_model.AccessMode {
	if t == unit.TypePullRequests && !promote && code >= perm_model.AccessModeWrite {
		return min(mode, perm_model.AccessModeRead)
	}
	return mode
}

// planStoreAccess reads what the store's access comes from and gives it as ordinary rows, never more. Units other than
// Code and Pull requests are turned off, and the store is private when either it or its code repo is. With only those
// two units, collaborators always get what the store gave them, and teams do when their mode on each is what the store
// gave for their Code mode. When a team doesn't, or the code repo has Code off, every team but owner and admin ones is
// left off and each person who read the code repo through a collaborator row or such a team gets one row at what the
// store gave them: a collaborator's repository-wide mode then meets no other team's, which would lift it on every unit.
func planStoreAccess(ctx context.Context, store, code *repo_model.Repository) (*storeAccess, error) {
	setting, err := anorak_model.GetPipelineSetting(ctx, code.ID)
	if err != nil {
		return nil, err
	}
	a := &storeAccess{promote: setting.WritersPromote}
	if err := store.LoadUnits(ctx); err != nil {
		return nil, err
	}
	if err := code.LoadUnits(ctx); err != nil {
		return nil, err
	}
	a.private, a.stayPrivate = code.IsPrivate && !store.IsPrivate, store.IsPrivate && !code.IsPrivate
	var anonymous, everyone perm_model.AccessMode
	if cu, err := code.GetUnit(ctx, unit.TypeCode); err == nil {
		anonymous, everyone = cu.AnonymousAccessMode, cu.EveryoneAccessMode
	} else if !repo_model.IsErrUnitTypeNotExist(err) {
		return nil, err
	} else {
		a.codeOff, a.noPublicCode = true, !code.IsPrivate && !store.IsPrivate // public, it would give everyone read
	}
	var kept []unit.Type
	for _, u := range store.Units {
		if u.Type != unit.TypeCode && u.Type != unit.TypePullRequests {
			a.unitsOff = append(a.unitsOff, u.Type)
			continue
		}
		c := *u
		c.AnonymousAccessMode = expectedMode(anonymous, u.Type, a.promote)
		c.EveryoneAccessMode = expectedMode(everyone, u.Type, a.promote)
		a.units, kept = append(a.units, &c), append(kept, u.Type)
	}

	if err := db.GetEngine(ctx).Where("repo_id = ?", code.ID).Asc("id").Find(&a.collaborators); err != nil {
		return nil, err
	}
	if err := code.LoadOwner(ctx); err != nil {
		return nil, err
	}
	if !code.Owner.IsOrganization() {
		if a.codeOff {
			return a, a.byNameInstead(ctx, code)
		}
		return a, nil
	}
	if a.teams, err = organization.GetRepoTeams(ctx, code.OwnerID, code.ID); err != nil {
		return nil, err
	}
	var off []*organization.Team
	for _, t := range a.teams {
		if t.IsOwnerTeam() || t.AccessMode >= perm_model.AccessModeAdmin {
			continue
		}
		c := t.UnitAccessMode(ctx, unit.TypeCode)
		for _, tp := range kept {
			m := t.UnitAccessMode(ctx, tp)
			if ordinaryMode(c, m, tp, a.promote) != expectedMode(c, tp, a.promote) || m != c { // a store's team lists (reviewers, assignees) followed Code
				off = append(off, t)
				break
			}
		}
	}
	if len(off) == 0 && !a.codeOff {
		return a, nil
	}
	return a, a.byNameInstead(ctx, code)
}

// byNameInstead leaves every team but owner and admin ones off the store and gives each person who read the code repo
// through a collaborator row or such a team one collaborator row at what the store gave them.
func (a *storeAccess) byNameInstead(ctx context.Context, code *repo_model.Repository) error {
	people := map[int64]*repo_model.Collaboration{}
	for _, c := range a.collaborators {
		people[c.UserID] = c
	}
	kept := a.teams[:0]
	var members []int64
	for _, t := range a.teams {
		if t.IsOwnerTeam() || t.AccessMode >= perm_model.AccessModeAdmin {
			kept = append(kept, t)
			continue
		}
		a.teamsOff = append(a.teamsOff, t.Name)
		if err := t.LoadMembers(ctx); err != nil {
			return err
		}
		for _, u := range t.Members {
			members = append(members, u.ID)
		}
	}
	a.teams = kept
	ids := slices.Collect(maps.Keys(people))
	for _, id := range members {
		if _, has := people[id]; !has {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	a.collaborators = a.collaborators[:0]
	for _, id := range ids {
		u, err := user_model.GetUserByID(ctx, id)
		if user_model.IsErrUserNotExist(err) {
			continue
		} else if err != nil {
			return err
		}
		perm, err := access_model.GetIndividualUserRepoPermission(ctx, code, u)
		if err != nil {
			return err
		}
		var mode perm_model.AccessMode
		switch c := people[id]; {
		case u.IsAdmin || perm.IsOwner():
			continue // owners and site admins keep it as the owner
		case perm.IsAdmin():
			if c == nil || c.Mode < perm_model.AccessModeAdmin {
				continue // an admin team, kept, gives it
			}
			mode = c.Mode
		default:
			mode = min(perm.UnitAccessMode(unit.TypeCode), perm_model.AccessModeWrite)
		}
		if mode == perm_model.AccessModeNone {
			if a.codeOff {
				a.none = append(a.none, u.Name)
			}
			continue
		}
		a.collaborators = append(a.collaborators, &repo_model.Collaboration{RepoID: code.ID, UserID: id, Mode: mode})
		if people[id] == nil {
			a.byName = append(a.byName, u.Name)
		}
	}
	return nil
}

func unitName(t unit.Type) string {
	switch t {
	case unit.TypeCode:
		return "Code"
	case unit.TypePullRequests:
		return "Pull requests"
	}
	return strings.TrimPrefix(unit.Units[t].NameKey, "repo.")
}

// write gives the store a's rows: the code repo's collaborators and teams in place of its own, which gave nothing, and
// the public modes.
func (a *storeAccess) write(ctx context.Context, store *repo_model.Repository) error {
	keep := make([]int64, 0, len(a.collaborators))
	for _, c := range a.collaborators {
		keep = append(keep, c.UserID)
		existing := &repo_model.Collaboration{}
		has, err := db.GetEngine(ctx).Where("repo_id = ? AND user_id = ?", store.ID, c.UserID).Get(existing)
		if err != nil {
			return err
		}
		if has {
			if _, err := db.GetEngine(ctx).ID(existing.ID).Cols("mode").Update(&repo_model.Collaboration{Mode: c.Mode}); err != nil {
				return err
			}
		} else if err := db.Insert(ctx, &repo_model.Collaboration{RepoID: store.ID, UserID: c.UserID, Mode: c.Mode}); err != nil {
			return err
		}
	}
	stale := builder.Cond(builder.Eq{"repo_id": store.ID})
	if len(keep) > 0 { // an empty NotIn is an error in builder
		stale = stale.And(builder.NotIn("user_id", keep))
	}
	if _, err := db.GetEngine(ctx).Where(stale).Delete(new(repo_model.Collaboration)); err != nil {
		return err
	}

	var onStore []*organization.TeamRepo
	if err := db.GetEngine(ctx).Where("repo_id = ?", store.ID).Find(&onStore); err != nil {
		return err
	}
	for _, tr := range onStore {
		if !slices.ContainsFunc(a.teams, func(t *organization.Team) bool { return t.ID == tr.TeamID }) {
			if err := organization.RemoveTeamRepo(ctx, tr.TeamID, store.ID); err != nil {
				return err
			}
			if _, err := db.GetEngine(ctx).Decr("num_repos").ID(tr.TeamID).Update(new(organization.Team)); err != nil {
				return err
			}
		}
	}
	for _, t := range a.teams {
		if slices.ContainsFunc(onStore, func(tr *organization.TeamRepo) bool { return tr.TeamID == t.ID }) {
			continue
		}
		if err := organization.AddTeamRepo(ctx, t.OrgID, t.ID, store.ID); err != nil {
			return err
		}
		if err := organization.IncrTeamRepoNum(ctx, t.ID); err != nil {
			return err
		}
	}

	for _, u := range a.units {
		if err := repo_model.UpdateRepoUnitPublicAccess(ctx, u); err != nil {
			return err
		}
	}
	if len(a.unitsOff) > 0 {
		if _, err := db.GetEngine(ctx).Where("repo_id = ?", store.ID).In("type", a.unitsOff).Delete(new(repo_model.RepoUnit)); err != nil {
			return err
		}
		store.Units = nil // RecalculateAccesses reloads them
	}
	if a.private || a.noPublicCode {
		store.IsPrivate = true
		if _, err := db.GetEngine(ctx).ID(store.ID).Cols("is_private").Update(&repo_model.Repository{IsPrivate: true}); err != nil {
			return err
		}
	}
	return nil
}
