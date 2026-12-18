// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gitea.dev/modules/json"
)

// StateKeeping is an added repo's folder going: its unsaved work is kept in its repo's mirror first, then it is
// removed. A restart finishes it.
const StateKeeping RecordState = "keeping"

// AddedRecord is the host's record of one of a task folder's added repos' folders, a child of the task folder's
// record: its Key is the task folder's, the rest the child's own. The server never sees it.
type AddedRecord struct {
	Record
	Added  int64  `json:"added"`
	Folder string `json:"folder"`
	// Kept is the ref its work was kept under while it goes, once KeptDone; empty when it held none.
	Kept     string `json:"kept,omitempty"`
	KeptDone bool   `json:"kept_done,omitempty"`
}

func (r *records) addedPath(k Key, added int64) string {
	return filepath.Join(r.dir, fmt.Sprintf("added-%d-%s-%d-%d-%s-%d-%d.json", k.Person, k.OSUser, k.UID, k.Repo, k.Kind, k.Task, added))
}

// listAdded is every added repo's folder's record.
func (r *records) listAdded() ([]*AddedRecord, error) {
	matches, err := filepath.Glob(filepath.Join(r.dir, "added-*.json"))
	if err != nil {
		return nil, err
	}
	all := make([]*AddedRecord, 0, len(matches))
	for _, path := range matches {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var a AddedRecord
		if err := json.Unmarshal(b, &a); err != nil || r.addedPath(a.Key, a.Added) != path {
			return nil, fmt.Errorf("the record %s is damaged", filepath.Base(path))
		}
		all = append(all, &a)
	}
	slices.SortFunc(all, func(a, b *AddedRecord) int { return cmp.Compare(a.Added, b.Added) })
	return all, nil
}

// childrenOf is the records of a task folder's added repos' folders, by repo.
func (r *records) childrenOf(k Key) ([]*AddedRecord, error) {
	all, err := r.listAdded()
	return slices.DeleteFunc(all, func(a *AddedRecord) bool { return a.Key != k }), err
}

// addedInScope reports whether an added repo's folder of the OS user's is made from their mirror of repo, whoever's.
func (r *records) addedInScope(osUser string, repo int64) (bool, error) {
	all, err := r.listAdded()
	return slices.ContainsFunc(all, func(a *AddedRecord) bool { return a.OSUser == osUser && a.Added == repo }), err
}

func (r *records) saveAdded(a *AddedRecord) error {
	b, err := json.Marshal(a)
	if err != nil {
		return err
	}
	return r.write(r.addedPath(a.Key, a.Added), b)
}

// dropAdded forgets a child once its folder is gone; it never reached the server, so it leaves no tombstone.
func (r *records) dropAdded(a *AddedRecord) error {
	if err := os.Remove(r.addedPath(a.Key, a.Added)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDir(r.dir)
}

// isAddedRecord reports whether a file in the records directory is a child's.
func isAddedRecord(name string) bool { return strings.HasPrefix(name, "added-") }
