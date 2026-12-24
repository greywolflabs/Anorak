// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	repo_module "gitea.dev/modules/repository"
	"gitea.dev/modules/util"
)

// projectMerge is a chat's branch merged onto a project's main branch, its commit in a temporary repository that borrows
// the project's objects until close.
type projectMerge struct {
	tmp     git.RepositoryFacade
	close   func()
	commit  string
	files   agent.ProjectFiles
	clash   []string // the files both changed in the same lines, when nothing said which to keep
	nothing bool     // the project has all of it already
}

var (
	sparseSymbols = regexp.MustCompile(`([*[?! \\])`)
	clashSuffix   = regexp.MustCompile(`~[^/~]+$`) // what git adds to a file whose name the other side gave to a folder
)

// mergeForProject merges the commit head onto base, the main branch's head, as one merge commit of the driver's. side is
// whose lines to keep where both changed the same ones.
func mergeForProject(ctx context.Context, repo *repo_model.Repository, driver *user_model.User, title string, index int64, base, head string, side agent.ClashSide) (_ *projectMerge, err error) {
	path, tmp, cancel, err := borrowingRepoAt(ctx, repo, "project-add")
	if err != nil {
		return nil, err
	}
	m := &projectMerge{tmp: tmp, close: cancel}
	defer func() {
		if err != nil {
			cancel()
		}
	}()
	info := filepath.Join(path, ".git", "info")

	author := gitAuthor(driver)
	if author == nil {
		sig := driver.NewGitSig()
		author = &agent.LeaseAuthor{Name: sig.Name, Email: sig.Email}
	}
	now := time.Now().Format(time.RFC3339)
	env := append(os.Environ(), "GIT_AUTHOR_NAME="+author.Name, "GIT_AUTHOR_EMAIL="+author.Email, "GIT_AUTHOR_DATE="+now,
		"GIT_COMMITTER_NAME="+author.Name, "GIT_COMMITTER_EMAIL="+author.Email, "GIT_COMMITTER_DATE="+now)
	run := func(cmd *gitcmd.Command, stdin string) (string, error) {
		out, _, err := cmd.WithEnv(env).WithRepo(tmp).WithStdinBytes([]byte(stdin)).RunStdString(ctx)
		return out, err
	}

	changed, err := run(gitcmd.NewCommand("diff-tree", "-r", "-z", "--name-only", "--no-renames").AddDynamicArguments(base, head), "")
	if err != nil {
		return nil, err
	}
	var sparse strings.Builder // only what differs is written to the folder
	for file := range nulFields(changed) {
		sparse.WriteString("/" + sparseSymbols.ReplaceAllString(file, `\$1`) + "\n")
	}
	if err := os.WriteFile(filepath.Join(info, "sparse-checkout"), []byte(sparse.String()), 0o600); err != nil {
		return nil, err
	}
	for _, kv := range [][2]string{
		{"filter.lfs.process", ""},
		{"filter.lfs.required", "false"},
		{"filter.lfs.clean", ""},
		{"filter.lfs.smudge", ""}, // a pointer stays one
		{"core.sparseCheckout", "true"},
		{"merge.directoryRenames", "false"}, // it calls a new file in a folder the other side renamed a clash
	} {
		if _, err := run(gitcmd.NewCommand("config", "--local").AddDynamicArguments(kv[0], kv[1]), ""); err != nil {
			return nil, err
		}
	}
	for _, cmd := range []*gitcmd.Command{
		gitcmd.NewCommand("update-ref", "refs/heads/project").AddDynamicArguments(base),
		gitcmd.NewCommand("symbolic-ref", "HEAD", "refs/heads/project"),
		gitcmd.NewCommand("read-tree", "HEAD"),
	} {
		if _, err := run(cmd, ""); err != nil {
			return nil, err
		}
	}

	merge := gitcmd.NewCommand("merge", "--no-ff", "--no-commit", "--allow-unrelated-histories")
	switch side {
	case agent.ClashProject:
		merge.AddArguments("-X", "ours")
	case agent.ClashChat:
		merge.AddArguments("-X", "theirs")
	}
	_, mergeErr := run(merge.AddDynamicArguments(head), "")
	unmerged, err := run(gitcmd.NewCommand("ls-files", "-u", "-z"), "")
	if err != nil {
		return nil, err
	}
	if mergeErr != nil && unmerged == "" {
		return nil, mergeErr
	}
	if unmerged != "" {
		if m.clash, err = settleClash(run, unmerged, base, head, side); err != nil {
			return nil, err
		} else if len(m.clash) > 0 {
			return m, nil
		}
	}
	tree, err := run(gitcmd.NewCommand("write-tree"), "")
	if err != nil {
		return nil, err
	}
	tree = strings.TrimSpace(tree)
	baseTree, err := run(gitcmd.NewCommand("rev-parse", "--verify").AddDynamicArguments(base+"^{tree}"), "")
	if err != nil {
		return nil, err
	}
	if m.nothing = side == "" && tree == strings.TrimSpace(baseTree); m.nothing {
		return m, nil
	}

	subject := fmt.Sprintf("Add chat #%d", index)
	if title = agent.CleanLine(title); title != "" {
		subject = fmt.Sprintf(`Add "%s"`, title)
	}
	commit, err := run(gitcmd.NewCommand("commit-tree").AddOptionValues("-p", base).AddOptionValues("-p", head).AddArguments("-F", "-").AddDynamicArguments(tree),
		fmt.Sprintf("%s\n\nAnorak-Task: %d\n", subject, index))
	if err != nil {
		return nil, err
	}
	m.commit = strings.TrimSpace(commit)
	status, err := run(gitcmd.NewCommand("diff-tree", "-r", "-z", "--name-status", "--no-renames").AddDynamicArguments(base, m.commit), "")
	if err != nil {
		return nil, err
	}
	m.files = countFiles(status)
	return m, nil
}

// borrowingRepo is a temporary repository, removed by close, that reads the project's objects without copying them and
// writes its own apart: nothing it does reaches the project but a push.
func borrowingRepo(ctx context.Context, repo *repo_model.Repository, name string) (git.RepositoryFacade, func(), error) {
	_, tmp, cancel, err := borrowingRepoAt(ctx, repo, name)
	return tmp, cancel, err
}

func borrowingRepoAt(ctx context.Context, repo *repo_model.Repository, name string) (_ string, _ git.RepositoryFacade, _ func(), err error) {
	path, tmp, cancel, err := repo_module.CreateTemporaryGitRepo(name)
	if err != nil {
		return "", nil, nil, err
	}
	defer func() {
		if err != nil {
			cancel()
		}
	}()
	if err := git.InitRepositoryLocal(ctx, path, false, repo.ObjectFormatName); err != nil {
		return "", nil, nil, err
	}
	if err := os.MkdirAll(filepath.Join(path, ".git", "info"), 0o700); err != nil {
		return "", nil, nil, err
	}
	alternates := filepath.Join(path, ".git", "objects", "info", "alternates")
	if err := os.WriteFile(alternates, []byte(filepath.Join(gitrepo.RepoLocalPath(repo), "objects")+"\n"), 0o600); err != nil {
		return "", nil, nil, err
	}
	return path, tmp, cancel, nil
}

// settleClash gives each file git left unmerged the kept side's whole version, or takes it out when that side has none.
// It answers the files instead when no side is kept, or when a side can't settle one: a file on one side whose name is a
// folder on the other.
func settleClash(run func(cmd *gitcmd.Command, stdin string) (string, error), unmerged, base, head string, side agent.ClashSide) ([]string, error) {
	type entry struct{ mode, sha string }
	stages := map[string]map[string]entry{} // by file, then by stage
	for line := range nulFields(unmerged) {
		meta, file, _ := strings.Cut(line, "\t")
		f := strings.Fields(meta)
		if len(f) != 3 {
			return nil, fmt.Errorf("git ls-files -u says %q", line)
		}
		if stages[file] == nil {
			stages[file] = map[string]entry{}
		}
		stages[file][f[2]] = entry{mode: f[0], sha: f[1]}
	}
	names := make([]string, 0, len(stages))
	for file := range stages {
		names = append(names, file)
	}
	slices.Sort(names)

	keep := util.Iif(side == agent.ClashChat, "3", "2")
	var index strings.Builder
	var clash []string
	for _, file := range names {
		kept, has := stages[file][keep]
		name := clashSuffix.ReplaceAllString(file, "")
		if name != file { // unless a side has a file of that very name
			for _, rev := range []string{base, head} {
				if out, err := run(gitcmd.NewCommand("ls-tree", "-z", "--name-only").AddDynamicArguments(rev).AddDashesAndList(file), ""); err != nil {
					return nil, err
				} else if out != "" {
					name = file
				}
			}
		}
		if side == "" || has && name != file {
			clash = append(clash, name)
			continue
		}
		fmt.Fprintf(&index, "0 %s\t%s\x00", strings.Repeat("0", len(base)), file)
		if has {
			fmt.Fprintf(&index, "%s %s 0\t%s\x00", kept.mode, kept.sha, file)
		}
	}
	if len(clash) > 0 {
		return slices.Compact(clash), nil
	}
	if _, err := run(gitcmd.NewCommand("update-index", "-z", "--index-info"), index.String()); err != nil {
		if gitcmd.IsErrorExitCode(err, 128) { // an older git's folder in the file's way
			return names, nil
		}
		return nil, err
	}
	return nil, nil
}

// nulFields are the parts of git's -z output.
func nulFields(out string) func(yield func(string) bool) {
	return func(yield func(string) bool) {
		for part := range strings.SplitSeq(out, "\x00") {
			if part != "" && !yield(part) {
				return
			}
		}
	}
}

// countFiles counts what diff-tree -z --name-status --no-renames lists.
func countFiles(out string) (n agent.ProjectFiles) {
	parts := strings.Split(out, "\x00")
	for i := 0; i+1 < len(parts); i += 2 {
		switch parts[i] {
		case "A":
			n.Added++
		case "D":
			n.Deleted++
		default:
			n.Changed++
		}
	}
	return n
}
