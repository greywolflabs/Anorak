// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"
)

// maxDiffFiles bounds the files read_diff names, and diffTimeout how long its git may take.
const (
	maxDiffFiles = 3000
	diffTimeout  = time.Minute
)

// diff answers a pull request turn's read_diff from the workspace's mirror, with the sandbox's own git and none of the
// account's config: the diff cut at runner.MaxDiffBytes, the files it changes and the range's commits.
func (l layout) diff(ctx context.Context, c *AdminConfig, osUser, dir string, req *runner.DiffRequest, stdout io.Writer) error {
	if !l.isWorkspace(dir) {
		return fmt.Errorf("%s is not a workspace of this sandbox", dir)
	}
	if !shaRe.MatchString(req.Base) || !shaRe.MatchString(req.Head) || !runner.CleanDiffFile(req.File) {
		return errors.New("diff needs two commits and an optional clean path")
	}
	repo, _, _ := strings.Cut(strings.TrimPrefix(dir, filepath.Join(l.root, "worktrees")+"/"), "/")
	id, _ := strconv.ParseInt(repo, 10, 64) // isWorkspace checked it
	mirror := l.mirror(id)
	if err := l.realDirs(mirror); err != nil {
		return err
	}
	rng := req.Base + ".." + req.Head
	if req.Full {
		rng = req.Base + "..." + req.Head
	}
	ctx, cancel := context.WithTimeout(ctx, diffTimeout)
	defer cancel()
	env := append(l.exportEnv(c, osUser), "GIT_LITERAL_PATHSPECS=1") // a file is a path, never a pattern or magic
	git := func(args ...string) []string {
		full := []string{"--git-dir=" + mirror}
		for _, kv := range l.gitConfig() {
			full = append(full, "-c", kv[0]+"="+kv[1])
		}
		full = append(full, args...)
		if req.File != "" {
			full = append(full, "--", req.File)
		}
		return full
	}
	for _, sha := range []string{req.Base, req.Head} {
		if _, err := l.gitOut(ctx, env, mirror, "--git-dir="+mirror, "cat-file", "-e", sha+"^{commit}"); err != nil {
			return fmt.Errorf("the commit %s isn't in the repository (a force-push may have removed it): review the files as they are", sha)
		}
	}
	names, err := l.gitRaw(ctx, env, mirror, "", git("diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--name-only", "-z", "--end-of-options", rng)...)
	if err != nil {
		return err
	}
	answer := runner.DiffAnswer{Files: []string{}}
	for name := range strings.SplitSeq(strings.TrimSuffix(names, "\x00"), "\x00") {
		if name != "" && len(answer.Files) < maxDiffFiles {
			answer.Files = append(answer.Files, name)
		}
	}
	if answer.Log, err = l.gitOut(ctx, env, mirror, "--git-dir="+mirror, "log", "--no-color", "--format=%h %s", "-n", "200", "--end-of-options", req.Base+".."+req.Head); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "git", git("diff", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames", "--end-of-options", rng)...) //nolint:forbidigo,gosec // no server process wrappers here; the commits are checked hex and the file a literal path
	said := &headBuffer{n: 1024}
	cmd.Dir, cmd.Env, cmd.Stderr = mirror, env, said
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	b, err := io.ReadAll(io.LimitReader(out, runner.MaxDiffBytes+1))
	if answer.Truncated = len(b) > runner.MaxDiffBytes; answer.Truncated {
		b = b[:runner.MaxDiffBytes]
		_ = cmd.Process.Kill() // the rest isn't read
	}
	waitErr := cmd.Wait()
	if err != nil || !answer.Truncated && waitErr != nil {
		return fmt.Errorf("git diff: %w: %s", errors.Join(err, waitErr), strings.TrimSpace(said.String()))
	}
	answer.Diff = strings.ToValidUTF8(string(b), "�")
	return json.NewEncoder(stdout).Encode(answer)
}

// Diff reads the turn's range through the launcher's diff, as the workspace's OS user.
func (w *workspace) Diff(ctx context.Context, req runner.DiffRequest) (*runner.DiffAnswer, error) {
	b, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	out, err := run(w.u.command(ctx, w.osUser, w.person, "diff", "--dir", w.dir), b)
	if err != nil {
		return nil, err
	}
	var answer runner.DiffAnswer
	if err := json.Unmarshal(out, &answer); err != nil {
		return nil, fmt.Errorf("the launcher's diff answered: %w", err)
	}
	return &answer, nil
}
