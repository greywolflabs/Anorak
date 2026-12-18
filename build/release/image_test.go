// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package release

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"gitea.dev/modules/json"

	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type entry struct {
	name string
	data []byte
}

// imageFixture is a small OCI archive of one image, changed by each case before it's written
type imageFixture struct {
	arch, version, contract, layerType, diffID, platformArch string
	manifests                                                int
	configSizeDelta                                          int64
	layer                                                    []byte
	extra                                                    []entry
}

func digestOf(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}

func (f *imageFixture) write(t *testing.T) (string, string) {
	t.Helper()
	marshal := func(v any) []byte {
		b, err := json.Marshal(v)
		require.NoError(t, err)
		return b
	}
	enc, err := zstd.NewWriter(nil)
	require.NoError(t, err)
	layer := enc.EncodeAll(f.layer, nil)
	diffID := f.diffID
	if diffID == "" {
		diffID = digestOf(f.layer)
	}
	config := marshal(map[string]any{
		"os": "linux", "architecture": f.arch,
		"config": map[string]any{"Labels": map[string]string{ContractLabel: f.contract, versionLabel: f.version}},
		"rootfs": map[string]any{"type": "layers", "diff_ids": []string{diffID}},
	})
	manifest := marshal(map[string]any{
		"schemaVersion": 2, "mediaType": mediaManifest,
		"config": map[string]any{"mediaType": mediaConfig, "digest": digestOf(config), "size": int64(len(config)) + f.configSizeDelta},
		"layers": []any{map[string]any{"mediaType": f.layerType, "digest": digestOf(layer), "size": len(layer)}},
	})
	desc := map[string]any{"mediaType": mediaManifest, "digest": digestOf(manifest), "size": len(manifest)}
	if f.platformArch != "" {
		desc["platform"] = map[string]string{"os": "linux", "architecture": f.platformArch}
	}
	var manifests []any
	for range f.manifests {
		manifests = append(manifests, desc)
	}
	blob := func(b []byte) entry { return entry{"blobs/sha256/" + digestOf(b)[len("sha256:"):], b} }
	entries := append([]entry{
		{"oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`)},
		{"index.json", marshal(map[string]any{"schemaVersion": 2, "manifests": manifests})},
		blob(manifest), blob(config), blob(layer),
	}, f.extra...)

	var b bytes.Buffer
	w := tar.NewWriter(&b)
	require.NoError(t, w.WriteHeader(&tar.Header{Name: "blobs/", Typeflag: tar.TypeDir, Mode: 0o755}))
	for _, e := range entries {
		require.NoError(t, w.WriteHeader(&tar.Header{Name: e.name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(e.data))}))
		_, err := w.Write(e.data)
		require.NoError(t, err)
	}
	require.NoError(t, w.Close())
	path := filepath.Join(t.TempDir(), ImageTargets[0].ImageName(f.version))
	require.NoError(t, os.WriteFile(path, b.Bytes(), 0o644))
	return path, digestOf(config)
}

func goodImage() *imageFixture {
	return &imageFixture{arch: "amd64", version: "0.1.0", contract: "1", layerType: mediaZstdLayer, manifests: 1, layer: []byte("a layer's tar")}
}

func TestInspectImage(t *testing.T) {
	path, configDigest := goodImage().write(t)
	img, err := InspectImage(path, ImageTargets[0], "0.1.0")
	require.NoError(t, err)
	assert.Equal(t, Image{OS: "linux", Arch: "amd64", ID: configDigest, UnpackedSize: int64(len("a layer's tar")), Contract: "1"}, img)
	assert.Equal(t, "anorak-agent-host-0.1.0-linux-amd64.oci.tar", ImageTargets[0].ImageName("0.1.0"))

	for name, change := range map[string]func(*imageFixture){
		"built for arm64":        func(f *imageFixture) { f.arch = "arm64" },
		"an arm64 descriptor":    func(f *imageFixture) { f.platformArch = "arm64" },
		"two manifests":          func(f *imageFixture) { f.manifests = 2 },
		"no manifest":            func(f *imageFixture) { f.manifests = 0 },
		"a gzip layer":           func(f *imageFixture) { f.layerType = "application/vnd.oci.image.layer.v1.tar+gzip" },
		"no contract":            func(f *imageFixture) { f.contract = "" },
		"another contract form":  func(f *imageFixture) { f.contract = "v1" },
		"another version":        func(f *imageFixture) { f.version = "0.2.0" },
		"a wrong diff_id":        func(f *imageFixture) { f.diffID = digestOf([]byte("other")) },
		"a wrong config size":    func(f *imageFixture) { f.configSizeDelta = 1 },
		"an unused blob":         func(f *imageFixture) { f.extra = []entry{{"blobs/sha256/" + digestOf([]byte("x"))[7:], []byte("x")}} },
		"a blob not its digest":  func(f *imageFixture) { f.extra = []entry{{"blobs/sha256/" + digestOf([]byte("x"))[7:], []byte("y")}} },
		"a path twice":           func(f *imageFixture) { f.extra = []entry{{"oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`)}} },
		"a docker manifest.json": func(f *imageFixture) { f.extra = []entry{{"manifest.json", []byte("[]")}} },
		"an unclean path":        func(f *imageFixture) { f.extra = []entry{{"blobs/../x", []byte("x")}} },
	} {
		f := goodImage()
		change(f)
		path, _ := f.write(t)
		_, err := InspectImage(path, ImageTargets[0], "0.1.0")
		assert.Error(t, err, name)
	}
}

func TestVerifyImages(t *testing.T) {
	src, _ := goodImage().write(t)
	dir := filepath.Dir(src)
	img, err := InspectImage(src, ImageTargets[0], "0.1.0")
	require.NoError(t, err)
	img.Name = filepath.Base(src)
	img.SHA256, img.Size, err = FileSHA256(src)
	require.NoError(t, err)
	m := &Manifest{Schema: 1, Version: "0.1.0", Images: []Image{img}}
	require.NoError(t, VerifyImages(dir, m))

	for name, change := range map[string]func(*Image){
		"another ID":            func(i *Image) { i.ID = digestOf([]byte("other")) },
		"another unpacked size": func(i *Image) { i.UnpackedSize++ },
		"another contract":      func(i *Image) { i.Contract = "2" },
		"another digest":        func(i *Image) { i.SHA256 = digestOf(nil)[7:] },
		"another arch":          func(i *Image) { i.Arch = "arm64" },
	} {
		changed := img
		change(&changed)
		assert.ErrorIs(t, VerifyImages(dir, &Manifest{Version: "0.1.0", Images: []Image{changed}}), ErrImage, name)
	}
	assert.ErrorIs(t, VerifyImages(dir, &Manifest{Version: "0.1.0"}), ErrImage, "no image")
	assert.ErrorIs(t, VerifyImages(dir, &Manifest{Version: "0.1.0", Images: []Image{img, img}}), ErrImage, "two")
}
