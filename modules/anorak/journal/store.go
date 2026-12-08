// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package journal

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
)

// A repo's journals live in its hidden agents store, which
// records the code repo's ID and a random incarnation the code repo records too, so a store left at a reused path never
// matches a new repo, also one a restored database gives the old ID.
const (
	storeRepoKey        = "anorak.repo"
	storeIncarnationKey = "anorak.incarnation"
	codeIncarnationKey  = "anorak.agentsincarnation"
	// codeActivationKey makes the bound store the repo's journal: "1 <incarnation> <manifest digest>"
	codeActivationKey = "anorak.journalstore"
)

var (
	// ErrStoreCollision is something at the store's path that isn't the repo's own store: a file, a link, a directory
	// that isn't a store, or another repo's store.
	ErrStoreCollision = errors.New("the agents store's path holds something that isn't this repo's store")
	// ErrStoreMissing is a code repo bound to a store that is gone.
	ErrStoreMissing = errors.New("the repo's agents store is missing")
	// ErrActivation is an activation record that can't be read, or that names a store other than the one bound.
	ErrActivation = errors.New("the repo's agents store activation is inconsistent")
)

// Routing is what a code repo records about its store: the incarnation it is bound to, and the activation that made
// that store its journal, each empty when absent. Readers compare Activation again to see that routing changed.
type Routing struct {
	Incarnation, Activation string
}

// ReadRouting reads the code repo's routing in one git call.
func ReadRouting(ctx context.Context, code git.RepositoryFacade) (Routing, error) {
	values, err := configValues(ctx, code, `^anorak\.(agentsincarnation|journalstore)$`)
	return Routing{Incarnation: values[codeIncarnationKey], Activation: values[codeActivationKey]}, err
}

// Activated reports whether the routing makes the bound store the journal.
func (r Routing) Activated() (bool, error) {
	if r.Activation == "" {
		return false, nil
	}
	version, rest, _ := strings.Cut(r.Activation, " ")
	incarnation, digest, _ := strings.Cut(rest, " ")
	if version != "1" || incarnation == "" || incarnation != r.Incarnation || len(digest) != sha256.Size*2 {
		return false, ErrActivation
	}
	return true, nil
}

// Activate makes the repo's bound store its journal, recording the digest of the manifest of journals the store was
// filled from. The caller holds the repo's agent lock and has checked that the store is the repo's own.
func Activate(ctx context.Context, code git.RepositoryFacade, incarnation, digest string) error {
	return git.ManagedConfigSet(ctx, code, codeActivationKey, "1 "+incarnation+" "+digest)
}

// ManifestDigest is the digest of a manifest of task journal heads, by index, which an activation records.
func ManifestDigest(heads map[int64]string) string {
	h := sha256.New()
	for _, index := range slices.Sorted(maps.Keys(heads)) {
		fmt.Fprintf(h, "%d %s\n", index, heads[index])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// HasRefs reports whether a store holds any ref.
func HasRefs(ctx context.Context, store git.RepositoryFacade) (bool, error) {
	refs, _, err := gitcmd.NewCommand("for-each-ref", "--count=1", "--format=%(refname)").WithRepo(store).RunStdString(ctx)
	return strings.TrimSpace(refs) != "", err
}

// CheckStore reports whether the repo with the ID repoID, whose code repo is code, has its own store at store. It
// never makes one.
func CheckStore(ctx context.Context, code, store git.RepositoryFacade, repoID int64) (bool, error) {
	routing, err := ReadRouting(ctx, code)
	if err != nil {
		return false, err
	}
	return CheckStoreOf(ctx, routing, store, repoID)
}

// CheckStoreOf is CheckStore with the code repo's routing already read.
func CheckStoreOf(ctx context.Context, routing Routing, store git.RepositoryFacade, repoID int64) (bool, error) {
	codeIncarnation := routing.Incarnation
	info, err := os.Lstat(gitrepo.RepoLocalPath(store))
	switch {
	case errors.Is(err, fs.ErrNotExist) && codeIncarnation != "":
		return false, ErrStoreMissing
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, err
	case !info.IsDir():
		return false, ErrStoreCollision
	}
	owner, incarnation, err := storeIdentity(ctx, store)
	if err != nil {
		return false, err
	}
	if owner != strconv.FormatInt(repoID, 10) || incarnation == "" || incarnation != codeIncarnation {
		return false, ErrStoreCollision
	}
	return true, nil
}

// CreateStore makes the repo's store, with the code repo's object format, unless it has it already. The caller holds
// the repo's agent lock, which also keeps the path from appearing between its check and the rename. The code repo
// records the incarnation last, so a crash leaves at most the repo's own empty store, which the next call adopts.
func CreateStore(ctx context.Context, code, store git.RepositoryFacade, repoID int64, objectFormat string) error {
	if !git.IsValidObjectFormat(objectFormat) || objectFormat != git.Sha1ObjectFormat.Name() && !git.DefaultFeatures().SupportHashSha256 {
		return fmt.Errorf("an agents store can't have the object format %q here", objectFormat)
	}
	has, err := CheckStore(ctx, code, store, repoID)
	switch {
	case has:
		return nil
	case errors.Is(err, ErrStoreCollision):
		return adoptStore(ctx, code, store, repoID)
	case err != nil:
		return err
	}
	path := gitrepo.RepoLocalPath(store)
	temp, err := os.MkdirTemp(filepath.Dir(path), filepath.Base(path)+".tmp-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	incarnation := rand.Text()
	staged := gitrepo.RepositoryUnmanaged(temp)
	cmd := gitcmd.NewCommand("init", "--bare", "--quiet", "--template=")
	if git.DefaultFeatures().SupportHashSha256 {
		cmd.AddOptionValues("--object-format", objectFormat)
	}
	if err := cmd.AddDynamicArguments(temp).Run(ctx); err != nil {
		return err
	}
	if err := stagedConfigSet(ctx, staged, storeRepoKey, strconv.FormatInt(repoID, 10)); err != nil {
		return err
	}
	if err := stagedConfigSet(ctx, staged, storeIncarnationKey, incarnation); err != nil {
		return err
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		return ErrStoreCollision // also for a path that appeared since: rename would replace an empty directory
	}
	if err := os.Rename(temp, path); err != nil {
		return err
	}
	return git.ManagedConfigSet(ctx, code, codeIncarnationKey, incarnation)
}

// adoptStore binds the repo's code repo to a store that names the repo but that the code repo doesn't, as a crash in
// CreateStore leaves it, when it holds no refs. Anything else at the path stays a collision.
func adoptStore(ctx context.Context, code, store git.RepositoryFacade, repoID int64) error {
	if info, err := os.Lstat(gitrepo.RepoLocalPath(store)); err != nil || !info.IsDir() {
		return ErrStoreCollision // never through a link
	}
	codeIncarnation, err := configGet(ctx, code, codeIncarnationKey)
	if err != nil {
		return err
	}
	owner, incarnation, err := storeIdentity(ctx, store)
	if err != nil || codeIncarnation != "" || owner != strconv.FormatInt(repoID, 10) || incarnation == "" {
		return ErrStoreCollision
	}
	if hasRefs, err := HasRefs(ctx, store); err != nil || hasRefs {
		return ErrStoreCollision
	}
	return git.ManagedConfigSet(ctx, code, codeIncarnationKey, incarnation)
}

// storeIdentity is the code repo ID and incarnation a store records, both empty for a directory that records none.
func storeIdentity(ctx context.Context, store git.RepositoryFacade) (owner, incarnation string, err error) {
	if _, statErr := os.Lstat(filepath.Join(gitrepo.RepoLocalPath(store), "config")); statErr != nil {
		return "", "", nil // no config, so not a store: a collision to the callers
	}
	values, err := configValues(ctx, store, `^anorak\.(repo|incarnation)$`)
	return values[storeRepoKey], values[storeIncarnationKey], err
}

// configGet is a repo's git config value of key, empty when it has none.
func configGet(ctx context.Context, repo git.RepositoryFacade, key string) (string, error) {
	stdout, _, err := gitcmd.NewCommand("config", "--local", "--get").AddDynamicArguments(key).WithRepo(repo).RunStdString(ctx)
	if gitcmd.IsErrorExitCode(err, 1) {
		return "", nil
	}
	return strings.TrimSpace(stdout), err
}

// configValues is a repo's git config values of the keys pattern matches, by key, none when it has none.
func configValues(ctx context.Context, repo git.RepositoryFacade, pattern string) (map[string]string, error) {
	stdout, _, err := gitcmd.NewCommand("config", "--local", "--get-regexp").AddDynamicArguments(pattern).WithRepo(repo).RunStdString(ctx)
	values := map[string]string{}
	if gitcmd.IsErrorExitCode(err, 1) {
		return values, nil
	}
	if err != nil {
		return nil, err
	}
	for line := range strings.SplitSeq(strings.TrimSpace(stdout), "\n") {
		if key, value, ok := strings.Cut(line, " "); ok {
			values[key] = value
		}
	}
	return values, nil
}

// stagedConfigSet sets a git config value of the store before it is in place, which nothing else can see yet.
func stagedConfigSet(ctx context.Context, staged git.RepositoryFacade, key, value string) error {
	_, _, err := gitcmd.NewCommand("config", "--local").AddDynamicArguments(key, value).WithRepo(staged).RunStdString(ctx)
	return err
}
