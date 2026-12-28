// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package release

import (
	"bytes"
	"debug/elf"
	"debug/macho"
	"encoding/binary"
	"os"
	"os/exec"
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
	heredoc := "helper() {\n  cat <<'ANORAK_UPGRADE_HELPER'\nANORAK_UPGRADE_HELPER\n}\n"
	src := "#!/usr/bin/env bash\nrelease_tag=''\n# release_tag='' is written in\n" + heredoc
	helper := []byte("#!/usr/bin/env bash\necho helper\n")
	got, err := StampInstaller([]byte(src), helper, "v0.1.0-rc.1")
	require.NoError(t, err)
	assert.Equal(t, "#!/usr/bin/env bash\nrelease_tag='v0.1.0-rc.1'\n# release_tag='' is written in\n"+
		"helper() {\n  cat <<'ANORAK_UPGRADE_HELPER'\n#!/usr/bin/env bash\necho helper\nANORAK_UPGRADE_HELPER\n}\n", string(got))
	_, err = StampInstaller([]byte(src), helper, "v0.1.0'; touch x; '")
	assert.Error(t, err)
	for _, bad := range []string{"repo=x\n", "release_tag=''\nrelease_tag=''\n", "release_tag='v1.0.0'\n", " release_tag=''\n"} {
		_, err := StampInstaller([]byte(bad+heredoc), helper, "v0.1.0")
		assert.Error(t, err, "%q", bad)
	}
	for _, bad := range []string{"release_tag=''\n", "release_tag=''\n" + heredoc + heredoc} {
		_, err := StampInstaller([]byte(bad), helper, "v0.1.0")
		assert.Error(t, err, "%q", bad)
	}
	for _, bad := range []string{"", "echo no newline", "echo\nANORAK_UPGRADE_HELPER\n", "release_tag=''\n"} {
		_, err := StampInstaller([]byte(src), []byte(bad), "v0.1.0")
		assert.Error(t, err, "%q", bad)
	}

	script, err := os.ReadFile("../../tools/install.sh")
	require.NoError(t, err)
	helper, err = os.ReadFile("../../tools/upgrade-helper.sh")
	require.NoError(t, err)
	got, err = StampInstaller(script, helper, "v0.1.0")
	require.NoError(t, err)
	// the release's copy prints the helper byte for byte
	cmd := exec.Command("bash", "-c", `eval "$(sed -n '/^helper_script() {$/,/^ANORAK_UPGRADE_HELPER$/p'; echo '}')"; helper_script`)
	cmd.Stdin = bytes.NewReader(got)
	out, err := cmd.Output()
	require.NoError(t, err)
	assert.Equal(t, string(helper), string(out))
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
	assert.Equal(t, "anorak-0.1.0-darwin-arm64", Targets[2].AssetName("0.1.0"))
}

func TestVerifyAssets(t *testing.T) {
	header := func(v any, rest ...uint32) []byte {
		var b bytes.Buffer
		require.NoError(t, binary.Write(&b, binary.LittleEndian, v))
		require.NoError(t, binary.Write(&b, binary.LittleEndian, rest))
		return b.Bytes()
	}
	elfOf := func(m elf.Machine) []byte {
		return header(elf.Header64{Ident: [16]byte{0x7f, 'E', 'L', 'F', 2, 1, 1}, Type: 2, Machine: uint16(m), Version: 1, Ehsize: 64, Phentsize: 56, Shentsize: 64})
	}
	machO := func(loads ...uint32) []byte { // a reserved word, then each load command with its size and two more words
		h := macho.FileHeader{Magic: macho.Magic64, Cpu: macho.CpuArm64, Type: macho.TypeExec, Ncmd: uint32(len(loads)), Cmdsz: 16 * uint32(len(loads))}
		words := []uint32{0}
		for _, cmd := range loads {
			words = append(words, cmd, 16, 0, 0)
		}
		return header(h, words...)
	}
	signed := machO(0x1b, loadCmdCodeSignature) // LC_UUID, LC_CODE_SIGNATURE
	release := func(files ...[]byte) string {
		dir := t.TempDir()
		m := &Manifest{Schema: 1, Tag: "v0.1.0", Version: "0.1.0"}
		for i, target := range Targets {
			name := target.AssetName("0.1.0")
			require.NoError(t, os.WriteFile(filepath.Join(dir, name), files[i], 0o755))
			sum, size, err := FileSHA256(filepath.Join(dir, name))
			require.NoError(t, err)
			m.Assets = append(m.Assets, Asset{Name: name, OS: target.OS, Arch: target.Arch, Level: target.Level, Size: size, SHA256: sum})
		}
		require.NoError(t, WriteManifest(dir, m))
		return dir
	}

	dir := release(elfOf(elf.EM_X86_64), elfOf(elf.EM_AARCH64), signed)
	require.NoError(t, VerifyAssets(dir))
	require.NoError(t, os.WriteFile(filepath.Join(dir, Targets[2].AssetName("0.1.0")), machO(0x1b, 0x1b), 0o755))
	assert.ErrorIs(t, VerifyAssets(dir), ErrAsset, "a changed binary")

	assert.ErrorContains(t, VerifyAssets(release(elfOf(elf.EM_X86_64), elfOf(elf.EM_AARCH64), machO(0x1b))), "isn't signed")
	assert.ErrorIs(t, VerifyAssets(release(elfOf(elf.EM_X86_64), elfOf(elf.EM_X86_64), signed)), ErrAsset, "amd64 as arm64")
	assert.ErrorIs(t, VerifyAssets(release(elfOf(elf.EM_X86_64), elfOf(elf.EM_AARCH64), elfOf(elf.EM_AARCH64))), ErrAsset, "ELF for macOS")
}
