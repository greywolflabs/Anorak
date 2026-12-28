// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// spoolFile is what a restarted runner needs to carry an attempt on: its sanitized events the server hasn't
// acknowledged, sent again with the same IDs; the lease, so its engine can resume; the delta offsets reserved so far,
// so it never reuses one; and its commands' progress, so none reaches the engine twice. Delivering is the command
// handed to the engine without word yet that it took it. The directory is the runner user's alone, like its
// credentials file, and checked to be.
type spoolFile struct {
	Lease      agent.Lease         `json:"lease"`
	Events     []agent.RunnerEvent `json:"events"`
	NextOffset int64               `json:"next_offset"`
	Ack        int64               `json:"ack"`
	Done       []string            `json:"done"`
	Delivering string              `json:"delivering,omitzero"`
	// EngineState is the engine adapter's own, such as its native session's ID, which a resume after a restart needs.
	EngineState json.Value           `json:"engine_state,omitzero"`
	Close       bool                 `json:"close,omitzero"`    // the agent asked to close the task when the turn ends
	Title       string               `json:"title,omitzero"`    // the title the agent gave the task
	Headline    string               `json:"headline,omitzero"` // the agent's one line for the task list
	Steps       []agent.Step         `json:"steps,omitempty"`   // the agent's last set_steps
	Publish     *agent.PublishAnswer `json:"publish,omitzero"`  // a Before each push task's answer_push
	// TasksRecorded says the turn's context.loaded for the lease's snapshot is queued, so a resume doesn't add another.
	TasksRecorded bool `json:"tasks_recorded,omitzero"`
	// IssuesRecorded says the same of the lease's linked issues.
	IssuesRecorded bool `json:"issues_recorded,omitzero"`
	// Held is a same-files Work turn's turn.completed, which goes out with its save, or after it when nothing is saved.
	Held *agent.RunnerEvent `json:"held,omitzero"`
	Save *turnSave          `json:"save,omitzero"`
}

// turnSave is where a same-files Work turn's save stands, written before each step, so a restart carries it on.
type turnSave struct {
	Title string `json:"title"` // the chat's, the commit's subject
	Tries int    `json:"tries"` // the main branch moved under this many
	// Built is the commit whose bundle the spool keeps beside the attempt, with its size and SHA-256.
	Built    *TurnSaveBuilt `json:"built,omitzero"`
	Size     int64          `json:"size,omitzero"`
	Checksum string         `json:"checksum,omitzero"`
	Taken    bool           `json:"taken,omitzero"` // the server took it: only the folder's update is left
}

type spool struct{ dir string }

// check requires the directory, when it exists, to be a real directory that only the runner's user can use.
func (s *spool) check() error {
	fi, err := os.Lstat(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("the spool %s is not a directory", s.dir)
	}
	return checkPrivate(s.dir, fi)
}

func (s *spool) path(attempt string) (string, error) {
	if !agent.ValidID(attempt) {
		return "", errors.New("not an attempt ID: " + attempt)
	}
	return filepath.Join(s.dir, attempt+".json"), nil
}

// save writes the file through a new temporary file of its own, so an existing file or link is never written into.
func (s *spool) save(f *spoolFile) error {
	path, err := s.path(f.Lease.Attempt)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	if err := s.check(); err != nil {
		return err
	}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, ".spool-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (s *spool) remove(attempt string) {
	if path, err := s.path(attempt); err == nil {
		_ = os.Remove(path)
		_ = os.Remove(saveBundlePath(path))
	}
}

// saveBundlePath is where the bundle of the attempt whose spool is at path waits for its save call.
func saveBundlePath(path string) string { return strings.TrimSuffix(path, ".json") + ".bundle" }

// load reads the attempts a previous run left, refusing a directory or file others could have changed.
func (s *spool) load() ([]*spoolFile, error) {
	if err := s.check(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var files []*spoolFile
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		path := filepath.Join(s.dir, e.Name())
		fi, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if !fi.Mode().IsRegular() {
			return nil, fmt.Errorf("%s is not a regular file", path)
		}
		if err := checkPrivate(path, fi); err != nil {
			return nil, err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var f spoolFile
		if json.Unmarshal(b, &f) == nil && agent.ValidID(f.Lease.Attempt) && e.Name() == f.Lease.Attempt+".json" {
			files = append(files, &f)
		}
	}
	return files, nil
}

// retirementFile keeps the server's word that the host is retiring, so a restart or a downgrade never polls again.
const retirementFile = "retirement"

// saveRetirement keeps the host's retirement ID, synced, before the runner acts on it.
func (s *spool) saveRetirement(id string) error {
	if !agent.ValidID(id) {
		return errors.New("not a retirement ID: " + id)
	}
	if err := MkdirAllSynced(s.dir); err != nil {
		return err
	}
	if err := s.check(); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, ".retirement-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(id); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), filepath.Join(s.dir, retirementFile)); err != nil {
		return err
	}
	d, err := os.Open(s.dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// retirement is the retirement ID a previous run kept, or "" when the host isn't retiring.
func (s *spool) retirement() (string, error) {
	if err := s.check(); err != nil {
		return "", err
	}
	path := filepath.Join(s.dir, retirementFile)
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", path)
	}
	if err := checkPrivate(path, fi); err != nil {
		return "", err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if !agent.ValidID(string(b)) {
		return "", fmt.Errorf("%s holds no retirement ID", path)
	}
	return string(b), nil
}

// MkdirAllSynced makes dir and its missing parents, private, and syncs the parent of each one it made, so the new
// directories survive a power loss with what goes into them.
func MkdirAllSynced(dir string) error {
	var made []string
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		if _, err := os.Lstat(d); !errors.Is(err, os.ErrNotExist) {
			break
		}
		made = append(made, d)
		if filepath.Dir(d) == d {
			break
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for _, d := range made {
		p, err := os.Open(filepath.Dir(d))
		if err != nil {
			return err
		}
		err = p.Sync()
		p.Close()
		if err != nil {
			return err
		}
	}
	return nil
}
