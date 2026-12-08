// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package journal stores a task's conversation in its repo, as the chain of commits under refs/anorak/tasks/<index>
// that docs/anorak/agents.md ("Git layout") specifies. Only the server writes it, and only through Append and Delete.
package journal

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/json"
)

const (
	SchemaVersion  = 1
	MaxBatchEvents = 256
	MaxBatchBytes  = 4 * 1024 * 1024
	shardSize      = 1000
)

var (
	// ErrConflict means the ref moved since the caller read it. Re-read, re-validate and try again.
	ErrConflict = errors.New("the task's journal moved")
	// ErrDamaged means the history breaks the layout. The valid prefix is still returned, and nothing may be written.
	ErrDamaged = agent.ErrDamaged
)

// Meta is task.json: derivable from the events, cached for readers of the ref alone, and sanitized like them.
type Meta struct {
	Schema           int          `json:"schema"`
	Index            int64        `json:"index"`
	Title            string       `json:"title"`
	BaseBranch       string       `json:"base_branch"`
	Branch           string       `json:"branch,omitzero"`
	Phase            agent.Phase  `json:"phase"`
	Status           agent.Status `json:"status"`
	DriverID         int64        `json:"driver_id"`
	ApprovedRevision int          `json:"approved_revision,omitzero"`
	HeadSeq          int64        `json:"head_seq"`
}

// Commit is one batch of the journal.
type Commit struct {
	ID     string
	Events []agent.Envelope
	Meta   Meta
}

func eventsPath(firstSeq int64) string {
	return fmt.Sprintf("events/%06d/%012d.jsonl", firstSeq/shardSize, firstSeq)
}

var eventsPathRe = regexp.MustCompile(`^events/(\d{6})/(\d{12})\.jsonl$`)

// Append writes events as one commit whose parent is parent (empty for a new task), and moves the task's ref from
// parent to it with a compare-and-swap. The events must continue the parent's sequence. Content goes to git on
// stdin, never as arguments.
func Append(ctx context.Context, repo git.RepositoryFacade, objectFormat git.ObjectFormat, parent string, events []agent.Envelope, meta Meta, sig *git.Signature) (string, error) {
	if len(events) == 0 || len(events) > MaxBatchEvents {
		return "", fmt.Errorf("a batch holds 1 to %d events, not %d", MaxBatchEvents, len(events))
	}
	var lines bytes.Buffer
	for i := range events {
		if err := events[i].Validate(); err != nil {
			return "", err
		}
		if events[i].Kind.IsLive() || events[i].Task != meta.Index || i > 0 && events[i].Seq != events[i-1].Seq+1 {
			return "", fmt.Errorf("%w: event %d does not continue the batch", ErrDamaged, events[i].Seq)
		}
		b, err := json.Marshal(events[i])
		if err != nil {
			return "", err
		}
		lines.Write(b)
		lines.WriteByte('\n')
	}
	if lines.Len() > MaxBatchBytes {
		return "", fmt.Errorf("a batch holds at most %d bytes, not %d", MaxBatchBytes, lines.Len())
	}
	parentSeq := int64(0)
	if parent != "" {
		var parentMeta Meta
		content, err := catBlob(ctx, repo, parent+":task.json")
		if err != nil {
			return "", err
		}
		if err := json.Unmarshal(content, &parentMeta); err != nil {
			return "", fmt.Errorf("%w: task.json of %s: %w", ErrDamaged, parent, err)
		}
		parentSeq = parentMeta.HeadSeq
	}
	if events[0].Seq != parentSeq+1 {
		return "", fmt.Errorf("%w: the batch starts at %d, the journal is at %d", ErrDamaged, events[0].Seq, parentSeq)
	}
	meta.Schema, meta.HeadSeq = SchemaVersion, events[len(events)-1].Seq
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		return "", err
	}

	eventsBlob, err := hashObject(ctx, repo, lines.Bytes())
	if err != nil {
		return "", err
	}
	metaBlob, err := hashObject(ctx, repo, metaJSON)
	if err != nil {
		return "", err
	}
	tree, err := nextTree(ctx, repo, parent, eventsPath(events[0].Seq), eventsBlob, metaBlob)
	if err != nil {
		return "", err
	}
	commit, err := commitTree(ctx, repo, tree, parent, fmt.Sprintf("%s %d-%d\n\nAnorak-Schema: %d\n", events[0].Kind, events[0].Seq, meta.HeadSeq, SchemaVersion), sig)
	if err != nil {
		return "", err
	}
	old := parent
	if old == "" {
		old = objectFormat.EmptyObjectID().String()
	}
	ref := agent.TaskRef(meta.Index)
	if err := gitcmd.NewCommand("update-ref", "--no-deref").AddDynamicArguments(ref, commit, old).WithRepo(repo).Run(ctx); err != nil {
		if head, headErr := Head(ctx, repo, meta.Index); headErr == nil && head != parent {
			return "", ErrConflict
		}
		return "", fmt.Errorf("update %s: %w", ref, err)
	}
	return commit, nil
}

func hashObject(ctx context.Context, repo git.RepositoryFacade, content []byte) (string, error) {
	stdout, _, err := gitcmd.NewCommand("hash-object", "-w", "--stdin").WithRepo(repo).WithStdinBytes(content).RunStdString(ctx)
	return strings.TrimSpace(stdout), err
}

func mktree(ctx context.Context, repo git.RepositoryFacade, entries map[string]string) (string, error) {
	var in strings.Builder
	for name, entry := range entries {
		in.WriteString(entry)
		in.WriteByte('\t')
		in.WriteString(name)
		in.WriteByte('\n')
	}
	stdout, _, err := gitcmd.NewCommand("mktree").WithRepo(repo).WithStdinBytes([]byte(in.String())).RunStdString(ctx)
	return strings.TrimSpace(stdout), err
}

// lsTree lists a tree's entries as name to "mode type id", or none for an empty treeish.
func lsTree(ctx context.Context, repo git.RepositoryFacade, treeish string) (map[string]string, error) {
	entries := map[string]string{}
	if treeish == "" {
		return entries, nil
	}
	stdout, _, err := gitcmd.NewCommand("ls-tree", "-z").AddDynamicArguments(treeish).WithRepo(repo).RunStdString(ctx)
	if err != nil {
		return nil, err
	}
	for line := range strings.SplitSeq(stdout, "\x00") {
		if entry, name, ok := strings.Cut(line, "\t"); ok {
			entries[name] = entry
		}
	}
	return entries, nil
}

// nextTree is the parent's tree with task.json replaced and one new events file, which must not exist yet.
func nextTree(ctx context.Context, repo git.RepositoryFacade, parent, path, eventsBlob, metaBlob string) (string, error) {
	shard := path[len("events/") : len("events/")+6]
	file := path[len("events/")+7:]
	root, err := lsTree(ctx, repo, treeOf(parent, ""))
	if err != nil {
		return "", err
	}
	events := map[string]string{}
	if _, ok := root["events"]; ok {
		if events, err = lsTree(ctx, repo, treeOf(parent, "events")); err != nil {
			return "", err
		}
	}
	shardEntries := map[string]string{}
	if _, ok := events[shard]; ok {
		if shardEntries, err = lsTree(ctx, repo, treeOf(parent, "events/"+shard)); err != nil {
			return "", err
		}
	}
	if _, exists := shardEntries[file]; exists {
		return "", fmt.Errorf("%w: %s already exists", ErrDamaged, path)
	}
	shardEntries[file] = "100644 blob " + eventsBlob
	shardTree, err := mktree(ctx, repo, shardEntries)
	if err != nil {
		return "", err
	}
	events[shard] = "040000 tree " + shardTree
	eventsTree, err := mktree(ctx, repo, events)
	if err != nil {
		return "", err
	}
	root["events"] = "040000 tree " + eventsTree
	root["task.json"] = "100644 blob " + metaBlob
	return mktree(ctx, repo, root)
}

func treeOf(commit, dir string) string {
	if commit == "" {
		return ""
	}
	if dir == "" {
		return commit + "^{tree}"
	}
	return commit + ":" + dir
}

func commitTree(ctx context.Context, repo git.RepositoryFacade, tree, parent, message string, sig *git.Signature) (string, error) {
	when := sig.When.Format(time.RFC3339)
	env := append(os.Environ(),
		"GIT_AUTHOR_NAME="+sig.Name, "GIT_AUTHOR_EMAIL="+sig.Email, "GIT_AUTHOR_DATE="+when,
		"GIT_COMMITTER_NAME="+sig.Name, "GIT_COMMITTER_EMAIL="+sig.Email, "GIT_COMMITTER_DATE="+when,
	)
	cmd := gitcmd.NewCommand("commit-tree", "--no-gpg-sign", "-F", "-").AddDynamicArguments(tree)
	if parent != "" {
		cmd.AddArguments("-p").AddDynamicArguments(parent)
	}
	stdout, _, err := cmd.WithEnv(env).WithRepo(repo).WithStdinBytes([]byte(message)).RunStdString(ctx)
	return strings.TrimSpace(stdout), err
}

// Delete removes the task's journal while its head is still old, or whatever it holds when old is empty.
func Delete(ctx context.Context, repo git.RepositoryFacade, index int64, old string) error {
	cmd := gitcmd.NewCommand("update-ref", "--no-deref", "-d").AddDynamicArguments(agent.TaskRef(index))
	if old != "" {
		cmd.AddDynamicArguments(old)
	}
	if err := cmd.WithRepo(repo).Run(ctx); err != nil {
		if head, headErr := Head(ctx, repo, index); headErr == nil && head != old {
			return ErrConflict
		}
		return fmt.Errorf("delete %s: %w", agent.TaskRef(index), err)
	}
	return nil
}

// Head is the task's journal head, or empty when the task has no ref. A ref that holds anything but a commit is damage.
func Head(ctx context.Context, repo git.RepositoryFacade, index int64) (string, error) {
	ref := agent.TaskRef(index)
	if _, _, err := gitcmd.NewCommand("rev-parse", "--verify", "--quiet").AddDynamicArguments(ref).WithRepo(repo).RunStdString(ctx); err != nil {
		if gitcmd.IsErrorExitCode(err, 1) {
			return "", nil
		}
		return "", err
	}
	stdout, _, err := gitcmd.NewCommand("rev-parse", "--verify", "--quiet").AddDynamicArguments(ref + "^{commit}").WithRepo(repo).RunStdString(ctx)
	if err != nil {
		if gitcmd.IsErrorExitCode(err, 1) {
			return "", fmt.Errorf("%w: %s does not point at a commit", ErrDamaged, ref)
		}
		return "", err
	}
	return strings.TrimSpace(stdout), nil
}

// List gives the indexes of every task with a journal in the repo.
func List(ctx context.Context, repo git.RepositoryFacade) ([]int64, error) {
	stdout, _, err := gitcmd.NewCommand("for-each-ref", "--format=%(refname)").AddDynamicArguments(agent.TaskRefPrefix + "tasks/").WithRepo(repo).RunStdString(ctx)
	if err != nil {
		return nil, err
	}
	var indexes []int64
	for line := range strings.SplitSeq(strings.TrimSpace(stdout), "\n") {
		if index, err := strconv.ParseInt(strings.TrimPrefix(line, agent.TaskRefPrefix+"tasks/"), 10, 64); err == nil && index > 0 && agent.TaskRef(index) == line {
			indexes = append(indexes, index)
		}
	}
	return indexes, nil
}

// Read walks the task's journal from the commit after since (the root when empty) to the head, and checks every
// layout rule on the way. On a violation it returns the valid commits before it and ErrDamaged.
func Read(ctx context.Context, repo git.RepositoryFacade, index int64, since string, sinceSeq int64) ([]Commit, error) {
	return ReadUntil(ctx, repo, index, since, sinceSeq, 0)
}

// ReadUntil is Read that stops at the first commit holding seq until, or at the head when until is 0.
func ReadUntil(ctx context.Context, repo git.RepositoryFacade, index int64, since string, sinceSeq, until int64) ([]Commit, error) {
	head, err := Head(ctx, repo, index)
	if err != nil {
		return nil, err
	}
	if since != "" {
		// a reader that caught up to since must never take a deleted or rolled-back journal for one with nothing new
		if head == "" {
			return nil, fmt.Errorf("%w: the journal is gone", ErrDamaged)
		}
		if _, _, err := gitcmd.NewCommand("merge-base", "--is-ancestor").AddDynamicArguments(since, head).WithRepo(repo).RunStdString(ctx); err != nil {
			if gitcmd.IsErrorExitCode(err, 1) {
				return nil, fmt.Errorf("%w: the journal no longer holds %s", ErrDamaged, since)
			}
			return nil, err
		}
	}
	if head == "" {
		return nil, nil
	}
	revs := head
	if since != "" {
		revs = since + ".." + head
	}
	stdout, _, err := gitcmd.NewCommand("rev-list", "--reverse", "--parents").AddDynamicArguments(revs).WithRepo(repo).RunStdString(ctx)
	if err != nil {
		return nil, err
	}
	var commits []Commit
	prev, prevSeq := since, sinceSeq
	for line := range strings.SplitSeq(strings.TrimSpace(stdout), "\n") {
		if line == "" {
			continue
		}
		c, err := readCommit(ctx, repo, index, line, prev, prevSeq)
		if err != nil {
			return commits, err
		}
		commits = append(commits, c)
		if until > 0 && c.Meta.HeadSeq >= until {
			break
		}
		prev, prevSeq = c.ID, c.Meta.HeadSeq
	}
	return commits, nil
}

func readCommit(ctx context.Context, repo git.RepositoryFacade, index int64, revLine, prev string, prevSeq int64) (Commit, error) {
	ids := strings.Fields(revLine)
	id := ids[0]
	if len(ids) > 2 || prev == "" && len(ids) != 1 || prev != "" && (len(ids) != 2 || ids[1] != prev) {
		return Commit{}, fmt.Errorf("%w: %s does not continue the chain", ErrDamaged, id)
	}
	diff := gitcmd.NewCommand("diff-tree", "--no-commit-id", "-r", "-z", "--name-status")
	if prev == "" {
		diff.AddArguments("--root").AddDynamicArguments(id)
	} else {
		diff.AddDynamicArguments(prev, id)
	}
	changes, _, diffErr := diff.WithRepo(repo).RunStdString(ctx)
	if diffErr != nil {
		return Commit{}, diffErr
	}
	fields := strings.Split(strings.TrimSuffix(changes, "\x00"), "\x00")
	var added string
	metaChanged := false
	for i := 0; i+1 < len(fields); i += 2 {
		status, path := fields[i], fields[i+1]
		switch {
		case path == "task.json" && (status == "M" || status == "A" && prev == ""):
			metaChanged = true
		case status == "A" && eventsPathRe.MatchString(path) && added == "":
			added = path
		default:
			return Commit{}, fmt.Errorf("%w: %s changes %s (%s)", ErrDamaged, id, path, status)
		}
	}
	if added == "" || !metaChanged {
		return Commit{}, fmt.Errorf("%w: %s adds no events file or leaves task.json", ErrDamaged, id)
	}
	if added != eventsPath(prevSeq+1) {
		return Commit{}, fmt.Errorf("%w: %s adds %s, expected %s", ErrDamaged, id, added, eventsPath(prevSeq+1))
	}

	c := Commit{ID: id}
	content, err := catBlob(ctx, repo, id+":"+added)
	if err != nil {
		return Commit{}, err
	}
	if len(content) > MaxBatchBytes {
		return Commit{}, fmt.Errorf("%w: %s is over %d bytes", ErrDamaged, added, MaxBatchBytes)
	}
	for line := range bytes.SplitSeq(bytes.TrimSuffix(content, []byte("\n")), []byte("\n")) {
		var e agent.Envelope
		if err := json.Unmarshal(line, &e); err != nil {
			return Commit{}, fmt.Errorf("%w: %s: %w", ErrDamaged, added, err)
		}
		if err := e.Validate(); err != nil {
			return Commit{}, err
		}
		if e.Kind.IsLive() || e.Task != index || e.Seq != prevSeq+int64(len(c.Events))+1 {
			return Commit{}, fmt.Errorf("%w: %s holds an event out of sequence", ErrDamaged, added)
		}
		c.Events = append(c.Events, e)
	}
	if len(c.Events) == 0 || len(c.Events) > MaxBatchEvents {
		return Commit{}, fmt.Errorf("%w: %s holds %d events", ErrDamaged, added, len(c.Events))
	}
	metaContent, err := catBlob(ctx, repo, id+":task.json")
	if err != nil {
		return Commit{}, err
	}
	if err := json.Unmarshal(metaContent, &c.Meta); err != nil {
		return Commit{}, fmt.Errorf("%w: task.json: %w", ErrDamaged, err)
	}
	if c.Meta.Schema != SchemaVersion || c.Meta.Index != index || c.Meta.HeadSeq != c.Events[len(c.Events)-1].Seq {
		return Commit{}, fmt.Errorf("%w: %s has a task.json that does not match", ErrDamaged, id)
	}
	return c, nil
}

func catBlob(ctx context.Context, repo git.RepositoryFacade, object string) ([]byte, error) {
	stdout, _, err := gitcmd.NewCommand("cat-file", "blob").AddDynamicArguments(object).WithRepo(repo).RunStdBytes(ctx)
	return stdout, err
}

// MirrorPushOptions pushes branches and tags to a push mirror, pruning the ones the repo no longer has. That is what
// push mirrors carried before, and it leaves the conversations, and every other ref, out. The remote's mirror=true
// setting would refuse explicit refspecs, so it is turned off for the push.
func MirrorPushOptions(remote string, timeout time.Duration) git.PushOptions {
	return git.PushOptions{
		Remote:   remote,
		Force:    true,
		Prune:    true,
		Refspecs: []string{"+refs/heads/*:refs/heads/*", "+refs/tags/*:refs/tags/*"},
		Config:   map[string]string{"remote." + remote + ".mirror": "false"},
		Timeout:  timeout,
	}
}

// Heads gives the head of every task journal in the repo, by index, in one git call.
func Heads(ctx context.Context, repo git.RepositoryFacade) (map[int64]string, error) {
	stdout, _, err := gitcmd.NewCommand("for-each-ref", "--format=%(refname) %(objectname)").AddDynamicArguments(agent.TaskRefPrefix + "tasks/").WithRepo(repo).RunStdString(ctx)
	if err != nil {
		return nil, err
	}
	heads := map[int64]string{}
	for line := range strings.SplitSeq(strings.TrimSpace(stdout), "\n") {
		ref, head, _ := strings.Cut(line, " ")
		if index, err := strconv.ParseInt(strings.TrimPrefix(ref, agent.TaskRefPrefix+"tasks/"), 10, 64); err == nil && index > 0 && agent.TaskRef(index) == ref {
			heads[index] = head
		}
	}
	return heads, nil
}
