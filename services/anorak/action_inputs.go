// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/proxy"
	"gitea.dev/modules/setting"

	lru "github.com/hashicorp/golang-lru/v2"
	"go.yaml.in/yaml/v4"
	"golang.org/x/sync/singleflight"
)

// ActionInputs is what a step's action declares as inputs, for the node page's step form.
type ActionInputs struct {
	Status string // "ok", "none" (it declares none), "unreadable", or "" for a uses: the page doesn't look up
	Inputs []pipeline.InputSpec
}

const (
	maxActionFile     = 64 * 1024
	maxActionInputs   = 100
	maxActionsPerView = 20
	actionFetchWait   = 3 * time.Second
	actionFoundTTL    = time.Hour
	actionMissTTL     = 5 * time.Minute
)

var (
	remoteUses = regexp.MustCompile(`^([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)((?:/[A-Za-z0-9_.-]+)*)@([A-Za-z0-9_./-]+)$`)

	rawGitHubURL = "https://raw.githubusercontent.com" // tests point it at a local server; nothing a user sends changes it

	actionClient = &http.Client{
		Transport:     &http.Transport{Proxy: proxy.Proxy()},
		Timeout:       actionFetchWait,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	actionCache, _  = lru.New[string, actionCacheEntry](512)
	actionFlight    singleflight.Group
	actionFetchSlot = make(chan struct{}, 8) // fetches and git reads at once, across every request
)

type actionCacheEntry struct {
	inputs ActionInputs
	until  time.Time
}

// ReadActionInputs looks up the inputs of the actions a node's steps use: a local ./ action at the CI commit through
// read, else by DEFAULT_ACTIONS_URL, an action on this instance the doer can read or one on GitHub. Anything it can't
// read is "unreadable"; nothing fails.
func ReadActionInputs(ctx context.Context, doer *user_model.User, read pipeline.Reader, uses []string) map[string]ActionInputs {
	ctx, cancel := context.WithTimeout(ctx, actionFetchWait)
	defer cancel()
	out := make(map[string]ActionInputs, len(uses))
	var distinct []string
	for _, u := range uses {
		if _, seen := out[u]; seen {
			continue
		}
		out[u] = ActionInputs{Status: "unreadable"}
		if len(distinct) < maxActionsPerView {
			distinct = append(distinct, u)
		}
	}
	results := make([]ActionInputs, len(distinct))
	var wg sync.WaitGroup
	for i, u := range distinct {
		if strings.HasPrefix(u, "./") { // read shares the CI repo's git handle, so local actions are read one by one
			results[i] = readActionInputs(ctx, doer, read, u)
			continue
		}
		wg.Go(func() { results[i] = readActionInputs(ctx, doer, read, u) })
	}
	wg.Wait()
	for i, u := range distinct {
		out[u] = results[i]
	}
	return out
}

func readActionInputs(ctx context.Context, doer *user_model.User, read pipeline.Reader, uses string) ActionInputs {
	if p, ok := strings.CutPrefix(uses, "./"); ok {
		if path.Clean(p) != p || strings.HasPrefix(p, "../") || read == nil {
			return ActionInputs{}
		}
		return actionFile(func(name string) ([]byte, error) { return read(path.Join(p, name)) })
	}
	m := remoteUses.FindStringSubmatch(uses)
	if m == nil || strings.Contains(uses, "..") {
		return ActionInputs{}
	}
	owner, repo, sub, ref := m[1], m[2], strings.TrimPrefix(m[3], "/"), m[4]
	if string(setting.Actions.DefaultActionsURL) == "self" {
		return selfActionInputs(ctx, doer, owner, repo, sub, ref)
	}
	if strings.Contains(ref, "/") { // a raw URL can't tell a ref with a slash from a path
		return ActionInputs{Status: "unreadable"}
	}
	base := fmt.Sprintf("%s/%s/%s/%s/", rawGitHubURL, owner, repo, ref)
	if sub != "" {
		base += sub + "/"
	}
	return cachedActionInputs(ctx, fmt.Sprintf("github:%s/%s/%s@%s", owner, repo, sub, ref), func(ctx context.Context) ActionInputs {
		return actionFile(func(name string) ([]byte, error) { return fetchActionFile(ctx, base+name) })
	})
}

// selfActionInputs reads an action of this instance's repo, checking the doer may read its code before the cache, so
// a cached read never reaches someone who can't read the repo, and a refusal is never cached.
func selfActionInputs(ctx context.Context, doer *user_model.User, owner, name, sub, ref string) ActionInputs {
	repo, err := repo_model.GetRepositoryByOwnerAndName(ctx, owner, name)
	if err != nil {
		return ActionInputs{Status: "unreadable"}
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	if err != nil || !perm.CanRead(unit.TypeCode) {
		return ActionInputs{Status: "unreadable"}
	}
	sha, err := resolveActionRef(ctx, repo, ref)
	if err != nil {
		return ActionInputs{Status: "unreadable"}
	}
	return cachedActionInputs(ctx, fmt.Sprintf("self:%d/%s@%s", repo.ID, sub, sha), func(ctx context.Context) ActionInputs {
		gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
		if err != nil {
			return ActionInputs{Status: "unreadable"}
		}
		defer closer.Close()
		commit, err := gitRepo.GetCommit(ctx, sha)
		if err != nil {
			return ActionInputs{Status: "unreadable"}
		}
		return actionFile(func(file string) ([]byte, error) {
			entry, err := commit.GetTreeEntryByPath(ctx, gitRepo, path.Join(sub, file))
			if err != nil {
				return nil, err
			}
			if !entry.IsRegular() || entry.Blob(gitRepo).Size(ctx) > maxActionFile {
				return nil, errors.New("not a readable action file")
			}
			content, err := entry.Blob(gitRepo).GetBlobContent(ctx, maxActionFile)
			return []byte(content), err
		})
	})
}

func resolveActionRef(ctx context.Context, repo *repo_model.Repository, ref string) (string, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return "", err
	}
	defer closer.Close()
	commit, err := gitRepo.GetCommit(ctx, ref)
	if err != nil {
		return "", err
	}
	return commit.ID.String(), nil
}

// cachedActionInputs reads an action's inputs once for everyone waiting on the same key. The read runs on its own
// deadline, so a caller that gives up neither stops it nor caches a miss for the others; each caller waits only until
// its own context ends.
func cachedActionInputs(ctx context.Context, key string, read func(context.Context) ActionInputs) ActionInputs {
	if e, ok := actionCache.Get(key); ok && time.Now().Before(e.until) {
		return e.inputs
	}
	ch := actionFlight.DoChan(key, func() (any, error) {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), actionFetchWait)
		defer cancel()
		select {
		case actionFetchSlot <- struct{}{}:
			defer func() { <-actionFetchSlot }()
		case <-rctx.Done():
			return ActionInputs{Status: "unreadable"}, nil // not cached: the next view tries again
		}
		got := read(rctx)
		ttl := actionFoundTTL
		if got.Status == "unreadable" {
			ttl = actionMissTTL
		}
		actionCache.Add(key, actionCacheEntry{inputs: got, until: time.Now().Add(ttl)})
		return got, nil
	})
	select {
	case r := <-ch:
		got, _ := r.Val.(ActionInputs)
		return got
	case <-ctx.Done():
		return ActionInputs{Status: "unreadable"}
	}
}

func fetchActionFile(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := actionClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxActionFile+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxActionFile {
		return nil, errors.New("action file too large")
	}
	return body, nil
}

// actionFile reads action.yml, else action.yaml, and parses its inputs.
func actionFile(read func(name string) ([]byte, error)) ActionInputs {
	content, err := read("action.yml")
	if err != nil {
		content, err = read("action.yaml")
	}
	if err != nil || len(content) > maxActionFile {
		return ActionInputs{Status: "unreadable"}
	}
	inputs, err := parseActionInputs(content)
	if err != nil {
		return ActionInputs{Status: "unreadable"}
	}
	if len(inputs) == 0 {
		return ActionInputs{Status: "none"}
	}
	return ActionInputs{Status: "ok", Inputs: inputs}
}

// parseActionInputs reads an action.yml's inputs: name, description, required and default, in the file's order. Files
// with anchors or aliases, or more than maxActionInputs inputs, are refused.
func parseActionInputs(content []byte) ([]pipeline.InputSpec, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(content, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("not an action file")
	}
	if anchored(&doc) {
		return nil, errors.New("action files with anchors or aliases aren't read")
	}
	root := doc.Content[0]
	var inputs *yaml.Node
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "inputs" {
			inputs = root.Content[i+1]
		}
	}
	if inputs == nil || inputs.Kind != yaml.MappingNode {
		return nil, nil
	}
	if len(inputs.Content)/2 > maxActionInputs {
		return nil, errors.New("too many inputs")
	}
	specs := make([]pipeline.InputSpec, 0, len(inputs.Content)/2)
	for i := 0; i+1 < len(inputs.Content); i += 2 {
		spec := pipeline.InputSpec{Name: inputs.Content[i].Value, Type: pipeline.InputString}
		if v := inputs.Content[i+1]; v.Kind == yaml.MappingNode {
			for j := 0; j+1 < len(v.Content); j += 2 {
				val := v.Content[j+1]
				if val.Kind != yaml.ScalarNode {
					continue
				}
				switch v.Content[j].Value {
				case "description":
					spec.Description = cutRunes(val.Value, 500)
				case "default":
					spec.Default = cutRunes(val.Value, 1000)
				case "required":
					spec.Required = val.Value == "true"
				}
			}
		}
		specs = append(specs, spec)
	}
	return specs, nil
}

func anchored(n *yaml.Node) bool {
	return n.Anchor != "" || n.Kind == yaml.AliasNode || slices.ContainsFunc(n.Content, anchored)
}

func cutRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
