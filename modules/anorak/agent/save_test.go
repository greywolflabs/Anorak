// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadBundleHeader(t *testing.T) {
	sha := strings.Repeat("a", 40)
	refs, format, _, err := ReadBundleHeader(strings.NewReader("# v2 git bundle\n" + sha + " refs/anorak/saved/project/1\n\nPACK"))
	require.NoError(t, err)
	assert.Equal(t, "sha1", format)
	assert.Equal(t, []SavedRef{{Name: "refs/anorak/saved/project/1", SHA: sha}}, refs)

	_, _, _, err = ReadBundleHeader(strings.NewReader("# v2 git bundle\n-" + sha + "\n" + sha + " refs/x/y\n\n"))
	require.ErrorContains(t, err, "prerequisites")
	_, _, _, err = ReadBundleHeader(strings.NewReader("# v3 git bundle\n@object-format=sha256\n" + sha + " refs/x/y\n\n"))
	require.Error(t, err, "a sha1 ID in a sha256 bundle")
	_, _, _, err = ReadBundleHeader(strings.NewReader("# v2 git bundle\n" + sha + " refs/x/../y\n\n"))
	require.Error(t, err)

	// a header without a newline is refused once it passes the limit, without reading the rest
	long := io.MultiReader(strings.NewReader("# v2 git bundle\n"), strings.NewReader(strings.Repeat("a", MaxBundleHeaderBytes)), neverEnds{})
	_, _, _, err = ReadBundleHeader(long)
	require.ErrorContains(t, err, "too long")
}

type neverEnds struct{}

func (neverEnds) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'a'
	}
	return len(p), nil
}

// packOf bundles a ref after writing files and a commit message, and returns the bundle's pack.
func packOf(t *testing.T, format, message string, files, edits map[string][]byte) []byte {
	dir := t.TempDir()
	git := func(stdin []byte, args ...string) {
		cmd := exec.Command("git", append([]string{"-c", "user.name=a", "-c", "user.email=a@b.c"}, args...)...)
		cmd.Dir, cmd.Stdin = dir, bytes.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
	}
	git(nil, "init", "-q", "--object-format="+format)
	commit := func(files map[string][]byte, msg string) {
		for name, b := range files {
			require.NoError(t, os.WriteFile(filepath.Join(dir, name), b, 0o644))
		}
		git(nil, "add", "-A")
		git([]byte(msg), "commit", "-q", "-F", "-")
	}
	commit(files, message)
	if edits != nil {
		commit(edits, "edit")
	}
	git(nil, "update-ref", "refs/x/y", "HEAD")
	git(nil, "bundle", "create", "b", "refs/x/y")
	b, err := os.ReadFile(filepath.Join(dir, "b"))
	require.NoError(t, err)
	_, _, n, err := ReadBundleHeader(bytes.NewReader(b))
	require.NoError(t, err)
	return b[n:]
}

// packEntry is one object of a hand-made pack: its type and declared size, the delta offset back to its base, and
// what it inflates to.
type packEntry struct {
	typ  int
	size int64
	back int64
	data []byte
}

func handPack(t *testing.T, entries ...packEntry) []byte {
	var b bytes.Buffer
	b.WriteString("PACK")
	_ = binary.Write(&b, binary.BigEndian, uint32(2))
	_ = binary.Write(&b, binary.BigEndian, uint32(len(entries)))
	for _, e := range entries {
		size := e.size
		c := byte(e.typ<<4) | byte(size&15)
		for size >>= 4; size > 0; size >>= 7 {
			b.WriteByte(c | 0x80)
			c = byte(size & 0x7f)
		}
		b.WriteByte(c)
		if e.typ == packOfs {
			var enc []byte
			off := e.back
			enc = append(enc, byte(off&0x7f))
			for off >>= 7; off > 0; off >>= 7 {
				off--
				enc = append([]byte{byte(0x80 | off&0x7f)}, enc...)
			}
			b.Write(enc)
		}
		z := zlib.NewWriter(&b)
		_, err := z.Write(e.data)
		require.NoError(t, err)
		require.NoError(t, z.Close())
	}
	b.Write(make([]byte, 20))
	return b.Bytes()
}

func deltaOf(base, result uint64) []byte {
	var d []byte
	for _, n := range []uint64{base, result} {
		for ; n >= 0x80; n >>= 7 {
			d = append(d, byte(n|0x80))
		}
		d = append(d, byte(n))
	}
	return append(d, 1, 'x') // insert one byte
}

func TestCheckPackSizes(t *testing.T) {
	const limit = 512 * 1024
	ctx := t.Context()
	check := func(pack []byte, hashLen int) error {
		return CheckPackSizes(ctx, bytes.NewReader(pack), hashLen, limit)
	}
	big := bytes.Repeat([]byte("the quick brown fox jumps over the lazy dog\n"), 2*limit/44)
	small := map[string][]byte{"a": []byte("a")}

	require.NoError(t, check(packOf(t, "sha1", "small", small, nil), 20))
	require.NoError(t, check(packOf(t, "sha256", "small", small, nil), 32))
	err := check(packOf(t, "sha1", string(big), small, nil), 20)
	require.ErrorIs(t, err, ErrPackObjectTooLarge, "a commit git holds in memory")
	require.NoError(t, check(packOf(t, "sha1", "blob", map[string][]byte{"a": big}, nil), 20), "a blob no delta applies to is streamed")
	edited := append(bytes.Clone(big), "one more line\n"...)
	err = check(packOf(t, "sha1", "blob", map[string][]byte{"a": big}, map[string][]byte{"a": edited}), 20)
	require.ErrorIs(t, err, ErrPackObjectTooLarge, "a delta git must apply to a large blob in memory")
	require.NoError(t, CheckPackSizes(ctx, bytes.NewReader(packOf(t, "sha1", "blob", map[string][]byte{"a": big}, map[string][]byte{"a": edited})), 20, 4*limit))

	entryLen := func(e packEntry) int64 { return int64(len(handPack(t, e)) - 12 - 20) } // the delta's offset back to it
	blob := packEntry{typ: packBlob, size: 2 * limit, data: make([]byte, 2*limit)}
	err = check(handPack(t, blob, packEntry{typ: packOfs, size: 4, back: entryLen(blob), data: deltaOf(1, 2)}), 20)
	require.ErrorIs(t, err, ErrPackObjectTooLarge, "a delta's base is checked by its real size, not the size it claims")
	tiny := packEntry{typ: packBlob, size: 1, data: []byte("a")}
	require.NoError(t, check(handPack(t, tiny, packEntry{typ: packOfs, size: 4, back: entryLen(tiny), data: deltaOf(1, 2)}), 20))
	require.ErrorContains(t, check(handPack(t, tiny, packEntry{typ: packOfs, size: 4, back: entryLen(tiny), data: deltaOf(7, 2)}), 20), "wrong base size")
	require.ErrorContains(t, check(handPack(t, tiny, packEntry{typ: packOfs, size: 4, back: entryLen(tiny) + 13, data: deltaOf(1, 2)}), 20), "outside the pack")
	require.ErrorContains(t, check(handPack(t, tiny, packEntry{typ: packOfs, size: 4, back: 1, data: deltaOf(1, 2)}), 20), "isn't an earlier object")
	require.ErrorContains(t, check(handPack(t, tiny, packEntry{typ: packOfs, size: 10, back: entryLen(tiny), data: deltaOf(1, 2)}), 20), "declared size", "a delta shorter than declared")
	require.ErrorContains(t, check(handPack(t, tiny, packEntry{typ: packOfs, size: 3, back: entryLen(tiny), data: deltaOf(1, 2)}), 20), "declared size", "and longer")
	require.ErrorContains(t, check(handPack(t, packEntry{typ: packRef, size: 4, data: deltaOf(1, 2)}), 20), "by ID")
	require.ErrorContains(t, check(handPack(t, packEntry{typ: packBlob, size: 5, data: []byte("a")}), 20), "declared size")
	whole := handPack(t, tiny)
	require.NoError(t, check(whole, 20))
	require.ErrorContains(t, check(whole[:len(whole)-1], 20), "checksum")
	require.ErrorContains(t, check(append(bytes.Clone(whole), 0), 20), "checksum")
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	require.ErrorIs(t, CheckPackSizes(cancelled, bytes.NewReader(whole), 20, limit), context.Canceled)
}

// TestBundleCreateConfig shows why a host exports with BundleCreateConfig: from a bitmapped pack whose deltas name
// their bases by ID, git bundle create copies those deltas, which CheckPackSizes refuses.
func TestBundleCreateConfig(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-c", "user.name=a", "-c", "user.email=a@b.c"}, args...)...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
	}
	git("init", "-q")
	text := bytes.Repeat([]byte("a line that stays the same in every version\n"), 2000)
	for i := range 5 {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "a"), append(bytes.Clone(text), byte('0'+i)), 0o644))
		git("add", "a")
		git("commit", "-qm", "v")
	}
	git("-c", "repack.useDeltaBaseOffset=false", "repack", "-adbq")
	git("update-ref", "refs/x/y", "HEAD")
	walk := func(name string, config ...string) error {
		args := []string{}
		for _, c := range config {
			args = append(args, "-c", c)
		}
		git(append(args, "bundle", "create", name, "refs/x/y")...)
		b, err := os.ReadFile(filepath.Join(dir, name))
		require.NoError(t, err)
		_, _, n, err := ReadBundleHeader(bytes.NewReader(b))
		require.NoError(t, err)
		return CheckPackSizes(t.Context(), bytes.NewReader(b[n:]), 20, 64*1024*1024)
	}
	if err := walk("reused"); err != nil { // git versions differ in what they reuse
		require.ErrorContains(t, err, "by ID")
	}
	require.NoError(t, walk("fresh", BundleCreateConfig...))
}

func TestClearedSaves(t *testing.T) {
	mirror := WorkspaceReport{OSUser: "anorak-u2", OSUID: -1, Repo: 1, Kind: WorkspaceMirror, Gen: 2}
	assert.True(t, ValidClearedSubject(mirror), "a mirror no one could be told of")
	assert.False(t, ValidSaveSubject(mirror))
	folder := WorkspaceReport{OSUser: "anorak-u2", OSUID: 1002, Repo: 1, Kind: WorkspaceBuild, Task: 1, Gen: 2}
	assert.False(t, ValidClearedSubject(folder), "only a mirror may have no person")
	folder.Person = 2
	assert.True(t, ValidClearedSubject(folder))

	refs := make([]SavedRef, MaxSaveRefs+1)
	for i := range refs {
		refs[i] = SavedRef{Name: "refs/anorak/saved/task-1/" + strconv.Itoa(i), SHA: strings.Repeat("a", 40)}
	}
	m := &SaveManifest{Version: SaveManifestVersion, Kind: WorkspaceMirror, Refs: refs}
	require.Error(t, m.ValidateFor(WorkspaceMirror, SaveRetired))
	require.NoError(t, m.ValidateFor(WorkspaceMirror, SaveCleared), "a cleared save holds more")
	m.Tasks = make([]int64, MaxClearedSaveTasks)
	for i := range m.Tasks {
		m.Tasks[i] = int64(MaxClearedSaveTasks - i) // in any order, checked in one pass
	}
	require.NoError(t, m.ValidateFor(WorkspaceMirror, SaveCleared))
	m.Tasks[1] = m.Tasks[0]
	require.ErrorContains(t, m.ValidateFor(WorkspaceMirror, SaveCleared), "repeated")

	entry := InventoryEntry{WorkspaceReport: mirror, State: "ready", Blocker: &Blocker{Code: BlockerUnattributed}}
	require.Error(t, ValidateClears([]InventoryEntry{entry}), "a clear names its attempt")
	entry.Clear = &ClearRequest{Attempt: 1}
	require.NoError(t, ValidateClears([]InventoryEntry{entry}))
	require.Error(t, ValidateClears(slices.Repeat([]InventoryEntry{entry}, MaxClears+1)))
}

func TestFilesSnapshot(t *testing.T) {
	sha := strings.Repeat("b", 40)
	m := &SaveManifest{Version: SaveManifestVersion, Kind: WorkspaceBuild, Refs: []SavedRef{{Name: "refs/anorak/export/2", SHA: sha}}}
	for _, c := range []struct {
		roles, missing []SnapshotRole
		ok             bool
	}{
		{roles: []SnapshotRole{SnapshotFiles, SnapshotHead, SnapshotStaged}, ok: true},
		{roles: []SnapshotRole{SnapshotFiles}, missing: []SnapshotRole{SnapshotHead, SnapshotStaged}, ok: true},
		{roles: []SnapshotRole{SnapshotFiles, SnapshotStaged}, missing: []SnapshotRole{SnapshotHead}, ok: true},
		{roles: []SnapshotRole{SnapshotFiles, SnapshotUntracked}},
		{roles: []SnapshotRole{SnapshotHead, SnapshotFiles}},
		{roles: []SnapshotRole{SnapshotHead}, missing: []SnapshotRole{SnapshotStaged}},
		{roles: []SnapshotRole{SnapshotFiles, SnapshotHead}, missing: []SnapshotRole{SnapshotHead}},
		{roles: []SnapshotRole{SnapshotFiles}, missing: []SnapshotRole{SnapshotUntracked}},
	} {
		m.Snapshot = &SaveSnapshot{Commit: sha, Roles: c.roles, Missing: c.missing}
		assert.Equal(t, c.ok, m.Validate(WorkspaceBuild) == nil, "%v missing %v", c.roles, c.missing)
	}
}
