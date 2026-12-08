// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package gittest serves bare repositories over HTTP with git http-backend, for tests of git sources.
package gittest

import (
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// File is a tree entry: a blob (mode 100644 when empty), a symlink (120000, Content its target) or a submodule
// (160000, Content its commit).
type File struct {
	Content string
	Mode    string
}

// Server serves the repositories under its root and records each request's Authorization header and path.
type Server struct {
	URL  string
	root string
	home string

	mu       sync.Mutex
	auth     []string
	requests int
}

// Serve starts a server that allows partial clones and fetching any object, as hosted forges do.
func Serve(t testing.TB) *Server {
	git, err := exec.LookPath("git")
	require.NoError(t, err)
	s := &Server{root: t.TempDir(), home: t.TempDir()}
	backend := &cgi.Handler{Path: git, Args: []string{"http-backend"}, InheritEnv: []string{"PATH"}, Env: []string{
		"GIT_PROJECT_ROOT=" + s.root, "GIT_HTTP_EXPORT_ALL=1", "HOME=" + s.home, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=uploadpack.allowFilter", "GIT_CONFIG_VALUE_0=true",
		"GIT_CONFIG_KEY_1=uploadpack.allowAnySHA1InWant", "GIT_CONFIG_VALUE_1=true",
	}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.auth = append(s.auth, r.Header.Get("Authorization"))
		s.requests++
		s.mu.Unlock()
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	s.URL = srv.URL
	return s
}

// Auth lists the Authorization headers the server got.
func (s *Server) Auth() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.auth...)
}

// Requests counts the requests the server got.
func (s *Server) Requests() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests
}

func (s *Server) git(t testing.TB, dir string, env []string, args ...string) string {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "HOME="+s.home, "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
	return strings.TrimSpace(string(out))
}

// Commit writes files as a new commit on branch of repository name (created when missing), on top of the branch's
// head, and returns the commit and the repository's clone URL. A nil file is removed.
func (s *Server) Commit(t testing.TB, name, branch string, files map[string]*File) (commit, cloneURL string) {
	repo := filepath.Join(s.root, name+".git")
	if _, err := os.Stat(repo); os.IsNotExist(err) {
		s.git(t, s.root, nil, "init", "--bare", "--initial-branch="+branch, repo)
	}
	index := []string{"GIT_INDEX_FILE=" + filepath.Join(t.TempDir(), "index"), "GIT_WORK_TREE=" + t.TempDir()} // an empty tree, for --force-remove
	parent := ""
	if out, err := exec.Command("git", "--git-dir", repo, "rev-parse", "--verify", "-q", "refs/heads/"+branch).Output(); err == nil {
		parent = strings.TrimSpace(string(out))
		s.git(t, repo, index, "read-tree", parent)
	}
	for p, f := range files {
		if f == nil {
			s.git(t, repo, index, "update-index", "--force-remove", p)
			continue
		}
		mode, sha := f.Mode, f.Content
		if mode == "" {
			mode = "100644"
		}
		if mode != "160000" {
			blob := filepath.Join(t.TempDir(), "blob")
			require.NoError(t, os.WriteFile(blob, []byte(f.Content), 0o600))
			sha = s.git(t, repo, nil, "hash-object", "-w", blob)
		}
		s.git(t, repo, index, "update-index", "--add", "--cacheinfo", mode+","+sha+","+p)
	}
	tree := s.git(t, repo, index, "write-tree")
	args := []string{"commit-tree", tree, "-m", "commit"}
	if parent != "" {
		args = append(args, "-p", parent)
	}
	commit = s.git(t, repo, nil, args...)
	s.git(t, repo, nil, "update-ref", "refs/heads/"+branch, commit)
	return commit, s.URL + "/" + name + ".git"
}
