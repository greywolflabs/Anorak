// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/globallock"
	repo_service "gitea.dev/services/repository"
)

// Projects: repositories Anorak makes from a name (docs/anorak/agents.md, "Projects").

const (
	maxProjectName      = 100
	maxProjectAddresses = 99 // the address itself, then -2 to -99
)

// NewProject is what a person makes a project from.
type NewProject struct {
	Name  string
	Color string // a name of AgentRepoColors, "" for none picked
	Icon  string // a name of AgentRepoIcons, "" for none picked
	About string // Markdown under the README's heading, "" for none
}

var errProjectsOff = agentErr(http.StatusForbidden, "projects_off", "projects are switched off on this instance")

// projectName is a project's name as it is kept: one line of 1 to 100 characters.
func projectName(name string) (string, error) {
	name = strings.TrimSpace(name)
	bad := func(r rune) bool {
		return unicode.IsControl(r) || unicode.In(r, unicode.Bidi_Control, unicode.Zl, unicode.Zp)
	}
	switch {
	case name == "":
		return "", agentErr(http.StatusUnprocessableEntity, "invalid", "give the project a name")
	case !utf8.ValidString(name) || strings.ContainsFunc(name, bad):
		return "", agentErr(http.StatusUnprocessableEntity, "invalid", "a project's name is one line without control characters")
	case utf8.RuneCountInString(name) > maxProjectName:
		return "", agentErr(http.StatusUnprocessableEntity, "invalid", "a project's name has at most %d characters", maxProjectName)
	}
	return name, nil
}

// projectAddress is the address a project's name gives, before looking whether it is free.
func projectAddress(name string) string {
	return cmp.Or(agent.Slug(name), "project")
}

// freeProjectAddress is the first address a project of that name can have at the owner.
func freeProjectAddress(ctx context.Context, owner *user_model.User, name string) (string, error) {
	base := projectAddress(name)
	for n := 1; n <= maxProjectAddresses; n++ {
		address := base
		if n > 1 {
			address = fmt.Sprintf("%s-%d", base, n)
		}
		if repo_model.IsUsableRepoName(address) != nil {
			continue
		}
		if has, err := repo_model.IsRepositoryModelExist(ctx, owner, address); err != nil {
			return "", err
		} else if has {
			continue
		}
		if has, err := git.IsRepositoryExist(ctx, gitrepo.CodeRepoByName(owner.Name, address)); err != nil {
			return "", err
		} else if has {
			continue
		}
		return address, nil
	}
	return "", agentErr(http.StatusConflict, "address_taken", "%s/%s and the addresses after it, up to %s-%d, are taken: pick another name", owner.Name, base, base, maxProjectAddresses)
}

// makesProjects reports whether this instance makes projects.
func makesProjects() bool {
	return !unit_model.TypeCode.UnitGlobalDisabled() && !unit_model.TypeAgents.UnitGlobalDisabled()
}

// CanMakeProjects reports whether pages offer the doer to make a project.
func CanMakeProjects(ctx context.Context, doer *user_model.User) (bool, error) {
	if !makesProjects() || doer == nil || !repo_model.CanCreateRepoIn(ctx, doer, doer) {
		return false, nil
	}
	return CanConnectAgents(ctx, doer)
}

// ProjectAddress is the address a project the doer made of that name now would get, and the one its name gives when
// that is taken; it refuses what MakeProject would refuse of the name.
func ProjectAddress(ctx context.Context, doer *user_model.User, name string) (address, taken string, err error) {
	if name, err = freeProjectName(ctx, doer, name); err != nil {
		return "", "", err
	}
	if address, err = freeProjectAddress(ctx, doer, name); err != nil {
		return "", "", err
	}
	if plain := projectAddress(name); plain != address {
		taken = plain
	}
	return address, taken, nil
}

// freeProjectName is a project's name as it is kept, refused when another project of the doer's has it.
func freeProjectName(ctx context.Context, doer *user_model.User, name string) (string, error) {
	name, err := projectName(name)
	if err != nil {
		return "", err
	}
	if has, err := anorak_model.HasProjectNamed(ctx, doer.ID, name, 0); err != nil {
		return "", err
	} else if has {
		return "", agentErr(http.StatusConflict, "name_taken", "You already have a project called %s.", name)
	}
	return name, nil
}

// MakeProject makes the doer a project from a name: a private repository of theirs with a first commit, and its mark.
func MakeProject(ctx context.Context, doer *user_model.User, opts NewProject) (*repo_model.Repository, error) {
	return makeProject(ctx, doer, opts, nil)
}

// makeProject is MakeProject, with also run in the transaction that makes the repository and its mark.
func makeProject(ctx context.Context, doer *user_model.User, opts NewProject, also func(context.Context, *repo_model.Repository) error) (*repo_model.Repository, error) {
	if !makesProjects() {
		return nil, errProjectsOff
	}
	if can, err := CanConnectAgents(ctx, doer); err != nil {
		return nil, err
	} else if !can {
		return nil, agentErr(http.StatusForbidden, "agents_not_allowed", "you can't use agents on this instance, which a project needs")
	}
	if _, err := projectName(opts.Name); err != nil {
		return nil, err
	}
	if opts.Color != "" && !slices.Contains(anorak_model.AgentRepoColors, opts.Color) {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "color is one of %s", strings.Join(anorak_model.AgentRepoColors, ", "))
	}
	if opts.Icon != "" && !slices.Contains(anorak_model.AgentRepoIcons, opts.Icon) {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "icon is one of %s", strings.Join(anorak_model.AgentRepoIcons, ", "))
	}

	release, err := globallock.Lock(ctx, fmt.Sprintf("anorak_projects_%d", doer.ID)) // no two projects of one name, made at once
	if err != nil {
		return nil, err
	}
	defer release()
	name, err := freeProjectName(ctx, doer, opts.Name)
	if err != nil {
		return nil, err
	}
	for range 3 { // an ordinary repository made meanwhile can take the address
		address, err := freeProjectAddress(ctx, doer, name)
		if err != nil {
			return nil, err
		}
		marked := false
		readme := "# " + markdownText.Replace(name) + "\n"
		if opts.About != "" {
			readme += "\n" + opts.About + "\n"
		}
		repo, err := repo_service.CreateRepository(ctx, doer, doer, repo_service.CreateRepoOptions{
			Name: address, IsPrivate: true, AutoInit: true, TrustModel: repo_model.DefaultTrustModel,
			Project: &repo_service.ProjectOptions{
				Units:  []unit_model.Type{unit_model.TypeCode, unit_model.TypeAgents},
				Readme: readme,
				Mark: func(ctx context.Context, repo *repo_model.Repository) error {
					marked = true
					if err := markNewProject(ctx, doer, repo, name, opts); err != nil || also == nil {
						return err
					}
					return also(ctx, repo)
				},
			},
		})
		if err == nil {
			return repo, nil
		}
		if repo_model.IsErrReachLimitOfRepo(err) {
			return nil, agentErr(http.StatusForbidden, "repo_limit", "you can't make more repositories: the limit is %d, and a project counts as one", doer.MaxCreationLimit())
		}
		if repo_model.IsErrRepoFilesAlreadyExist(err) { // files came after the address was picked
			continue
		}
		if marked {
			return nil, err
		}
		if taken, takenErr := repo_model.IsRepositoryModelExist(ctx, doer, address); takenErr != nil || !taken {
			return nil, err
		}
	}
	return nil, agentErr(http.StatusConflict, "address_taken", "the project's address was taken while it was made: try again")
}

func markNewProject(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, name string, opts NewProject) error {
	if err := anorak_model.MarkProject(ctx, repo, name); err != nil {
		return err
	}
	if opts.Color != "" {
		if err := anorak_model.SaveAgentRepoColor(ctx, doer.ID, repo.ID, opts.Color); err != nil {
			return err
		}
	}
	if opts.Icon != "" {
		return anorak_model.SaveAgentRepoIcon(ctx, doer.ID, repo.ID, opts.Icon)
	}
	return nil
}

// markdownText keeps a typed name what it is in Markdown.
var markdownText = strings.NewReplacer(`\`, `\\`, "`", "\\`", `*`, `\*`, `_`, `\_`, `<`, `\<`, `[`, `\[`, `~`, `\~`, `$`, `\$`, `#`, `\#`, `&`, `\&`)

// RenameProject gives the repository's project a new name, which its admin may do: the name people see. The address
// changes only through the repository's own rename.
func RenameProject(ctx context.Context, perm access_model.Permission, repo *repo_model.Repository, name string) error {
	release, err := globallock.Lock(ctx, fmt.Sprintf("anorak_projects_%d", repo.OwnerID))
	if err != nil {
		return err
	}
	defer release()
	if name, err = CheckProjectRename(ctx, perm, repo, name); err != nil {
		return err
	}
	return anorak_model.RenameProject(ctx, repo.ID, name)
}

// CheckProjectRename is RenameProject's answer without the change, so a form saving more can check it first: the name
// it would save, or why not.
func CheckProjectRename(ctx context.Context, perm access_model.Permission, repo *repo_model.Repository, name string) (string, error) {
	if !perm.IsAdmin() {
		return "", agentErr(http.StatusForbidden, "forbidden", "only the project's admins can rename it")
	}
	name, err := projectName(name)
	if err != nil {
		return "", err
	}
	project, err := anorak_model.ProjectOf(ctx, repo.ID)
	if err != nil {
		return "", err
	} else if project == nil {
		return "", agentErr(http.StatusNotFound, "not_a_project", "the repository is not a project")
	}
	if has, err := anorak_model.HasProjectNamed(ctx, repo.OwnerID, name, repo.ID); err != nil {
		return "", err
	} else if has {
		return "", agentErr(http.StatusConflict, "name_taken", "You already have a project called %s.", name)
	}
	return name, nil
}
