// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package release

import (
	"os"
	"path/filepath"
	"testing"

	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseTag(t *testing.T) {
	for tag, want := range map[string]struct {
		version    string
		prerelease bool
	}{
		"v0.1.0":         {"0.1.0", false},
		"v1.22.333":      {"1.22.333", false},
		"v0.1.0-rc.1":    {"0.1.0-rc.1", true},
		"v2.0.0-alpha.0": {"2.0.0-alpha.0", true},
		"v2.0.0-beta.12": {"2.0.0-beta.12", true},
	} {
		version, prerelease, err := ParseTag(tag)
		require.NoError(t, err, tag)
		assert.Equal(t, want.version, version, tag)
		assert.Equal(t, want.prerelease, prerelease, tag)
	}
	for _, tag := range []string{"", "0.1.0", "v0.1", "v01.1.0", "v0.1.0-rc", "v0.1.0-rc.01", "v0.1.0-dev.1", "v0.1.0+build.1", "v0.1.0-rc.1 ", "vv0.1.0", "release/v0.1.0"} {
		_, _, err := ParseTag(tag)
		assert.Error(t, err, "%q", tag)
	}
}

func TestStampInstaller(t *testing.T) {
	src := "#!/usr/bin/env bash\nrelease_tag=''\n# release_tag='' is written in\n"
	got, err := StampInstaller([]byte(src), "v0.1.0-rc.1")
	require.NoError(t, err)
	assert.Equal(t, "#!/usr/bin/env bash\nrelease_tag='v0.1.0-rc.1'\n# release_tag='' is written in\n", string(got))
	_, err = StampInstaller([]byte(src), "v0.1.0'; touch x; '")
	assert.Error(t, err)
	for _, bad := range []string{"repo=x\n", "release_tag=''\nrelease_tag=''\n", "release_tag='v1.0.0'\n", " release_tag=''\n"} {
		_, err := StampInstaller([]byte(bad), "v0.1.0")
		assert.Error(t, err, "%q", bad)
	}

	script, err := os.ReadFile("../../tools/install.sh")
	require.NoError(t, err)
	_, err = StampInstaller(script, "v0.1.0")
	assert.NoError(t, err)
}

func TestSums(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644))
	}
	write("b", "second")
	write("a", "first")
	require.NoError(t, WriteSums(dir, []string{"b", "a"}))
	data, err := os.ReadFile(filepath.Join(dir, SumsName))
	require.NoError(t, err)
	assert.Equal(t, "a7937b64b8caa58f03721bb6bacf5c78cb235febe0e70b1b84cd99541461a08e  a\n"+
		"16367aacb67a4a017c8da8ab95682ccb390863780f7114dda0a0e0c55644c7c4  b\n", string(data), "sha256sum's format, sorted")
	require.NoError(t, VerifyDir(dir))

	write("a", "changed")
	require.ErrorIs(t, VerifyDir(dir), ErrSums, "a changed file")
	write("a", "first")
	write("stray", "left from before")
	require.ErrorIs(t, VerifyDir(dir), ErrSums, "a file it doesn't list")
	require.NoError(t, os.Remove(filepath.Join(dir, "stray")))
	require.NoError(t, os.Remove(filepath.Join(dir, "b")))
	require.Error(t, VerifyDir(dir), "a file it lists that's gone")

	require.Error(t, WriteSums(dir, []string{"../a"}))
	require.Error(t, WriteSums(dir, []string{SumsName}))
	for _, bad := range []string{
		"A7937B64B8CAA58F03721BB6BACF5C78CB235FEBE0E70B1B84CD99541461A08E  a\n",
		"a7937b64b8caa58f03721bb6bacf5c78cb235febe0e70b1b84cd99541461a08e a\n",
		"a7937b64b8caa58f03721bb6bacf5c78cb235febe0e70b1b84cd99541461a08e  dir/a\n",
		"a7937b64b8caa58f03721bb6bacf5c78cb235febe0e70b1b84cd99541461a08e  a\na7937b64b8caa58f03721bb6bacf5c78cb235febe0e70b1b84cd99541461a08e  a\n",
	} {
		_, err := ReadSums([]byte(bad))
		assert.ErrorIs(t, err, ErrSums, "%q", bad)
	}
}

func TestManifest(t *testing.T) {
	dir := t.TempDir()
	asset := Asset{Name: Targets[0].AssetName("0.1.0"), OS: "linux", Arch: "amd64", Level: "v1", Size: 3, SHA256: "00"}
	m := &Manifest{Schema: 1, Tag: "v0.1.0", Version: "0.1.0", Commit: "abc", Go: "go1.27.4", BuildTags: BuildTags, Assets: []Asset{asset}}
	require.NoError(t, WriteManifest(dir, m))
	data, err := os.ReadFile(filepath.Join(dir, ManifestName))
	require.NoError(t, err)
	var read Manifest
	require.NoError(t, json.Unmarshal(data, &read))
	assert.Equal(t, *m, read)
	assert.Equal(t, "anorak-0.1.0-linux-amd64", read.Assets[0].Name)
	assert.Equal(t, "anorak-0.1.0-rc.1-linux-arm64", Targets[1].AssetName("0.1.0-rc.1"))
}
