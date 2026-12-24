// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git/gitcmd"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// commitFiles is a commit on parent, none for "", that gives each file its content, or takes out one with none.
func commitFiles(ctx context.Context, t *testing.T, repo *repo_model.Repository, parent string, files map[string]string) string {
	t.Helper()
	return commitAs(ctx, t, repo, parent, &agent.LeaseAuthor{Name: "t", Email: "t@example.com"}, "files", files)
}

// commitAs is commitFiles by who, with the message.
func commitAs(ctx context.Context, t *testing.T, repo *repo_model.Repository, parent string, who *agent.LeaseAuthor, message string, files map[string]string) string {
	t.Helper()
	env := append(os.Environ(), "GIT_INDEX_FILE="+filepath.Join(t.TempDir(), "index"),
		"GIT_AUTHOR_NAME="+who.Name, "GIT_AUTHOR_EMAIL="+who.Email, "GIT_COMMITTER_NAME="+who.Name, "GIT_COMMITTER_EMAIL="+who.Email)
	run := func(cmd *gitcmd.Command, stdin string) string {
		t.Helper()
		out, _, err := cmd.WithEnv(env).WithRepo(repo).WithStdinBytes([]byte(stdin)).RunStdString(ctx)
		require.NoError(t, err)
		return strings.TrimSpace(out)
	}
	if parent != "" {
		run(gitcmd.NewCommand("read-tree").AddDynamicArguments(parent), "")
	}
	var index strings.Builder
	for file, content := range files {
		if content == "" {
			index.WriteString("0 " + strings.Repeat("0", 40) + "\t" + file + "\n")
			continue
		}
		index.WriteString("100644 " + run(gitcmd.NewCommand("hash-object", "-w", "--stdin"), content) + "\t" + file + "\n")
	}
	run(gitcmd.NewCommand("update-index", "--index-info"), index.String())
	commit := gitcmd.NewCommand("commit-tree").AddOptionValues("-m", message)
	if parent != "" {
		commit.AddOptionValues("-p", parent)
	}
	return run(commit.AddDynamicArguments(run(gitcmd.NewCommand("write-tree"), "")), "")
}

// TestMergeForProject: both sides' changes are kept, a clash names its files, and keeping a side settles every clash but
// a file against a folder, taking that side's lines or its whole file.
func TestMergeForProject(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	driver := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	lines := func(first, last string) string { return first + "\n" + strings.Repeat("same\n", 20) + last + "\n" }
	bin := func(s string) string { return "\x00\x01" + strings.Repeat(s, 50) }
	base := map[string]string{
		"a.txt": lines("a", "z"), "gone.txt": lines("g", "g"), "logo.bin": bin("x"), "dir/[odd] name!.txt": "odd\n", "old/one.txt": lines("one", "1"),
	}
	from := commitFiles(ctx, t, repo, "", base)
	for name, c := range map[string]struct {
		project, chat map[string]string
		clash         []string
		keepProject   map[string]string // what each file then holds, "" for none; nil when a side can't settle it
		keepChat      map[string]string
	}{
		"apart": {
			project: map[string]string{"a.txt": lines("a project", "z"), "p.txt": "p\n"},
			chat:    map[string]string{"a.txt": lines("a", "z chat"), "dir/[odd] name!.txt": "odder\n", "gone.txt": ""},
			keepProject: map[string]string{
				"a.txt": lines("a project", "z chat"), "p.txt": "p\n", "dir/[odd] name!.txt": "odder\n", "gone.txt": "", "logo.bin": base["logo.bin"],
			},
		},
		"a file in a folder the project renamed": {
			project:     map[string]string{"old/one.txt": "", "new/one.txt": base["old/one.txt"]},
			chat:        map[string]string{"old/two.txt": "two\n"},
			keepProject: map[string]string{"new/one.txt": base["old/one.txt"], "old/two.txt": "two\n"},
		},
		"same lines": {
			project:     map[string]string{"a.txt": lines("a project", "z"), "p.txt": "p\n"},
			chat:        map[string]string{"a.txt": lines("a chat", "z chat"), "c.txt": "c\n"},
			clash:       []string{"a.txt"},
			keepProject: map[string]string{"a.txt": lines("a project", "z chat"), "p.txt": "p\n", "c.txt": "c\n"},
			keepChat:    map[string]string{"a.txt": lines("a chat", "z chat"), "p.txt": "p\n", "c.txt": "c\n"},
		},
		"deleted in the project": {
			project:     map[string]string{"gone.txt": ""},
			chat:        map[string]string{"gone.txt": lines("g chat", "g")},
			clash:       []string{"gone.txt"},
			keepProject: map[string]string{"gone.txt": ""},
			keepChat:    map[string]string{"gone.txt": lines("g chat", "g")},
		},
		"deleted in the chat": {
			project:     map[string]string{"gone.txt": lines("g project", "g")},
			chat:        map[string]string{"gone.txt": ""},
			clash:       []string{"gone.txt"},
			keepProject: map[string]string{"gone.txt": lines("g project", "g")},
			keepChat:    map[string]string{"gone.txt": ""},
		},
		"binary": {
			project:     map[string]string{"logo.bin": bin("p")},
			chat:        map[string]string{"logo.bin": bin("c")},
			clash:       []string{"logo.bin"},
			keepProject: map[string]string{"logo.bin": bin("p")},
			keepChat:    map[string]string{"logo.bin": bin("c")},
		},
		"renamed twice": {
			project:     map[string]string{"gone.txt": "", "p-name.txt": base["gone.txt"]},
			chat:        map[string]string{"gone.txt": "", "c-name.txt": base["gone.txt"]},
			clash:       []string{"c-name.txt", "gone.txt", "p-name.txt"},
			keepProject: map[string]string{"gone.txt": "", "p-name.txt": base["gone.txt"], "c-name.txt": ""},
			keepChat:    map[string]string{"gone.txt": "", "p-name.txt": "", "c-name.txt": base["gone.txt"]},
		},
		"a file here, a folder there": {
			project:     map[string]string{"notes": "a file\n"},
			chat:        map[string]string{"notes/today.txt": "a folder\n"},
			clash:       []string{"notes"},
			keepProject: nil,
			keepChat:    map[string]string{"notes/today.txt": "a folder\n"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			project, chat := commitFiles(ctx, t, repo, from, c.project), commitFiles(ctx, t, repo, from, c.chat)
			merge := func(side agent.ClashSide) *projectMerge {
				t.Helper()
				m, err := mergeForProject(ctx, repo, driver, "Two\nlines \"quoted\"", 7, project, chat, side)
				require.NoError(t, err)
				t.Cleanup(m.close)
				return m
			}
			holds := func(m *projectMerge, want map[string]string) {
				t.Helper()
				require.Empty(t, m.clash)
				for file, content := range want {
					out, _, err := gitcmd.NewCommand("cat-file", "blob").AddDynamicArguments(m.commit + ":" + file).WithRepo(m.tmp).RunStdString(ctx)
					assert.Equal(t, content == "", err != nil, file)
					assert.Equal(t, content, out, file)
				}
			}
			plain := merge("")
			assert.Equal(t, c.clash, plain.clash)
			if len(c.clash) == 0 {
				holds(plain, c.keepProject)
				return
			}
			for side, want := range map[agent.ClashSide]map[string]string{agent.ClashProject: c.keepProject, agent.ClashChat: c.keepChat} {
				if m := merge(side); want == nil {
					assert.Equal(t, c.clash, m.clash, side)
				} else {
					holds(m, want)
				}
			}
		})
	}

	project := commitFiles(ctx, t, repo, from, map[string]string{"p.txt": "p\n"})
	chat := commitFiles(ctx, t, repo, from, map[string]string{"c.txt": "c\n", "a.txt": lines("a", "changed"), "gone.txt": ""})
	m, err := mergeForProject(ctx, repo, driver, "Two\nlines \"quoted\"", 7, project, chat, "")
	require.NoError(t, err)
	defer m.close()
	assert.Equal(t, agent.ProjectFiles{Added: 1, Changed: 1, Deleted: 1}, m.files)
	out, _, err := gitcmd.NewCommand("log", "-1", "--format=%P|%an|%ae|%cn|%ce|%B").AddDynamicArguments(m.commit).WithRepo(m.tmp).RunStdString(ctx)
	require.NoError(t, err)
	who := gitAuthor(driver)
	assert.Equal(t, strings.Join([]string{project + " " + chat, who.Name, who.Email, who.Name, who.Email, "Add \"Two lines \"quoted\"\"\n\nAnorak-Task: 7"}, "|"), strings.TrimSpace(out))

	same, err := mergeForProject(ctx, repo, driver, "", 7, project, commitFiles(ctx, t, repo, from, map[string]string{"p.txt": "p\n"}), "")
	require.NoError(t, err)
	defer same.close()
	assert.True(t, same.nothing)
}
