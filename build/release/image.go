// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package release

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"

	"gitea.dev/modules/json"

	"github.com/klauspost/compress/zstd"
)

// ImageTargets are the platforms a release carries the personal agent host image for (docker/agent-host,
// issue 351): amd64 only for now, arm64 later.
var ImageTargets = []Target{{OS: "linux", Arch: "amd64"}}

// ImageName is the target's agent host image in the release of version: an OCI archive with zstd layers.
func (t Target) ImageName(version string) string {
	return "anorak-agent-host-" + version + "-" + t.OS + "-" + t.Arch + ".oci.tar"
}

// Image is one agent host image of a release.
type Image struct {
	Name         string `json:"name"`
	OS           string `json:"os"`
	Arch         string `json:"arch"`
	Size         int64  `json:"size"`
	SHA256       string `json:"sha256"`
	ID           string `json:"id"`            // the config's digest, which is the ID Podman gives the loaded image
	UnpackedSize int64  `json:"unpacked_size"` // its layers' bytes once loaded, so an install can check the space first
	Contract     string `json:"contract"`      // its start contract's version, the sh.anorak.agent-host.contract label
}

const (
	ContractLabel = "sh.anorak.agent-host.contract"
	versionLabel  = "org.opencontainers.image.version"

	mediaManifest  = "application/vnd.oci.image.manifest.v1+json"
	mediaConfig    = "application/vnd.oci.image.config.v1+json"
	mediaZstdLayer = "application/vnd.oci.image.layer.v1.tar+zstd"
	maxMetadata    = 4 * 1024 * 1024 // index, manifest and config are a few KiB
)

var (
	blobPath   = regexp.MustCompile(`^blobs/sha256/([0-9a-f]{64})$`)
	digestForm = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	contractV  = regexp.MustCompile(`^[1-9][0-9]*$`)
)

type descriptor struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
	Platform  *struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
	} `json:"platform,omitempty"`
}

type blob struct {
	size int64
	data []byte // kept only when small enough to be metadata
}

// InspectImage checks the OCI archive at path is one image of version for t, whole and as its descriptors say, with zstd
// layers that unpack to the config's diff_ids, and gives what release.json records of it (without name, size and
// digest of the file).
func InspectImage(path string, t Target, version string) (Image, error) {
	img := Image{OS: t.OS, Arch: t.Arch}
	blobs, layout, index, err := readArchive(path)
	if err != nil {
		return img, err
	}
	var l struct {
		Version string `json:"imageLayoutVersion"`
	}
	if err := json.Unmarshal(layout, &l); err != nil || l.Version != "1.0.0" {
		return img, fmt.Errorf("oci-layout isn't version 1.0.0: %s", layout)
	}
	var idx struct {
		SchemaVersion int          `json:"schemaVersion"`
		Manifests     []descriptor `json:"manifests"`
	}
	if err := json.Unmarshal(index, &idx); err != nil {
		return img, fmt.Errorf("index.json: %w", err)
	}
	if idx.SchemaVersion != 2 || len(idx.Manifests) != 1 {
		return img, fmt.Errorf("index.json must list exactly one manifest, it lists %d", len(idx.Manifests))
	}
	md := idx.Manifests[0]
	if p := md.Platform; p != nil && (p.OS != t.OS || p.Architecture != t.Arch) {
		return img, fmt.Errorf("the manifest is for %s/%s", p.OS, p.Architecture)
	}
	used := map[string]bool{}
	manifestData, err := described(blobs, md, mediaManifest, used)
	if err != nil {
		return img, fmt.Errorf("manifest: %w", err)
	}
	var m struct {
		SchemaVersion int          `json:"schemaVersion"`
		MediaType     string       `json:"mediaType"`
		Config        descriptor   `json:"config"`
		Layers        []descriptor `json:"layers"`
	}
	if err := json.Unmarshal(manifestData, &m); err != nil {
		return img, fmt.Errorf("manifest: %w", err)
	}
	if m.SchemaVersion != 2 || m.MediaType != mediaManifest || len(m.Layers) == 0 {
		return img, errors.New("the manifest isn't an OCI image manifest with layers")
	}
	configData, err := described(blobs, m.Config, mediaConfig, used)
	if err != nil {
		return img, fmt.Errorf("config: %w", err)
	}
	var c struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
		Config       struct {
			Labels map[string]string `json:"Labels"`
		} `json:"config"`
		RootFS struct {
			Type    string   `json:"type"`
			DiffIDs []string `json:"diff_ids"`
		} `json:"rootfs"`
	}
	if err := json.Unmarshal(configData, &c); err != nil {
		return img, fmt.Errorf("config: %w", err)
	}
	if c.OS != t.OS || c.Architecture != t.Arch {
		return img, fmt.Errorf("the image is for %s/%s", c.OS, c.Architecture)
	}
	if got := c.Config.Labels[versionLabel]; got != version {
		return img, fmt.Errorf("the image's %s is %q, not %q", versionLabel, got, version)
	}
	img.Contract = c.Config.Labels[ContractLabel]
	if !contractV.MatchString(img.Contract) {
		return img, fmt.Errorf("the image's %s is %q, not a version", ContractLabel, img.Contract)
	}
	if c.RootFS.Type != "layers" || len(c.RootFS.DiffIDs) != len(m.Layers) {
		return img, fmt.Errorf("the config has %d diff_ids for %d layers", len(c.RootFS.DiffIDs), len(m.Layers))
	}
	layers := map[string]string{} // blob path → the diff_id it must unpack to
	for i, d := range m.Layers {
		if _, err := described(blobs, d, mediaZstdLayer, used); err != nil {
			return img, fmt.Errorf("layer %d: %w", i, err)
		}
		layers[blobName(d.Digest)] = c.RootFS.DiffIDs[i]
	}
	if len(used) != len(blobs) {
		return img, fmt.Errorf("it holds %d blobs the image doesn't use", len(blobs)-len(used))
	}
	if img.UnpackedSize, err = unpackLayers(path, layers); err != nil {
		return img, err
	}
	img.ID = m.Config.Digest
	return img, nil
}

// readArchive reads the archive's entries once: every blob hashed against its name, the small ones kept, and the
// layout and index. Anything but those, a path twice or a path that isn't clean is refused.
func readArchive(file string) (map[string]blob, []byte, []byte, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, nil, nil, err
	}
	defer f.Close()
	blobs := map[string]blob{}
	seen := map[string]bool{}
	var layout, index []byte
	r := tar.NewReader(f)
	for {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, nil, err
		}
		name := h.Name
		if h.Typeflag == tar.TypeDir {
			name = path.Clean(name)
		}
		if name != path.Clean(name) || path.IsAbs(name) || name == ".." || seen[name] {
			return nil, nil, nil, fmt.Errorf("the archive holds %q twice or not as a clean path", h.Name)
		}
		seen[name] = true
		switch {
		case h.Typeflag == tar.TypeDir && (name == "blobs" || name == "blobs/sha256"):
		case h.Typeflag != tar.TypeReg:
			return nil, nil, nil, fmt.Errorf("%s isn't a regular file", name)
		case name == "oci-layout" || name == "index.json":
			data, err := io.ReadAll(io.LimitReader(r, maxMetadata+1))
			if err != nil {
				return nil, nil, nil, err
			}
			if len(data) > maxMetadata {
				return nil, nil, nil, fmt.Errorf("%s is too big", name)
			}
			if name == "index.json" {
				index = data
			} else {
				layout = data
			}
		case blobPath.MatchString(name):
			h256 := sha256.New()
			var kept bytes.Buffer
			w := io.Writer(h256)
			if h.Size <= maxMetadata {
				w = io.MultiWriter(h256, &kept)
			}
			if _, err := io.Copy(w, r); err != nil {
				return nil, nil, nil, err
			}
			if hex.EncodeToString(h256.Sum(nil)) != blobPath.FindStringSubmatch(name)[1] {
				return nil, nil, nil, fmt.Errorf("%s doesn't match its digest", name)
			}
			blobs[name] = blob{size: h.Size, data: kept.Bytes()}
		default:
			return nil, nil, nil, fmt.Errorf("the archive holds %s, which isn't part of an OCI image layout", name)
		}
	}
	if layout == nil || index == nil {
		return nil, nil, nil, errors.New("the archive lacks oci-layout or index.json")
	}
	return blobs, layout, index, nil
}

func blobName(digest string) string {
	return "blobs/sha256/" + digest[len("sha256:"):]
}

// described gives the blob d names, checking its media type, digest form, size and presence, and marks it used.
func described(blobs map[string]blob, d descriptor, mediaType string, used map[string]bool) ([]byte, error) {
	if d.MediaType != mediaType {
		return nil, fmt.Errorf("its media type is %q, not %q", d.MediaType, mediaType)
	}
	if !digestForm.MatchString(d.Digest) {
		return nil, fmt.Errorf("%q isn't a sha256 digest", d.Digest)
	}
	name := blobName(d.Digest)
	b, ok := blobs[name]
	if !ok {
		return nil, fmt.Errorf("%s isn't in the archive", name)
	}
	if b.size != d.Size {
		return nil, fmt.Errorf("%s has %d bytes, its descriptor says %d", name, b.size, d.Size)
	}
	if used[name] {
		return nil, fmt.Errorf("%s is used twice", name)
	}
	used[name] = true
	return b.data, nil
}

// unpackLayers decompresses each layer, checking it unpacks to its diff_id, and gives their unpacked bytes together.
func unpackLayers(file string, layers map[string]string) (int64, error) {
	f, err := os.Open(file)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return 0, err
	}
	defer dec.Close()
	var total int64
	r := tar.NewReader(f)
	for {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, err
		}
		diffID, ok := layers[h.Name]
		if !ok {
			continue
		}
		if err := dec.Reset(r); err != nil {
			return 0, err
		}
		h256 := sha256.New()
		n, err := io.Copy(h256, dec)
		if err != nil {
			return 0, fmt.Errorf("%s doesn't unpack as zstd: %w", h.Name, err)
		}
		if "sha256:"+hex.EncodeToString(h256.Sum(nil)) != diffID {
			return 0, fmt.Errorf("%s doesn't unpack to its diff_id %s", h.Name, diffID)
		}
		total += n
	}
	return total, nil
}

// ErrImage is an agent host image that release.json doesn't describe, or one that isn't whole or built for its platform.
var ErrImage = errors.New("the release's agent host images don't match release.json")

// VerifyImages checks that release.json in dir names one agent host image per ImageTargets, in order, each there with
// its size and digest and, inspected, with the ID, unpacked size and contract release.json gives.
func VerifyImages(dir string, m *Manifest) error {
	if len(m.Images) != len(ImageTargets) {
		return fmt.Errorf("%w: it lists %d images, not one for each of the %d targets", ErrImage, len(m.Images), len(ImageTargets))
	}
	for i, t := range ImageTargets {
		want := m.Images[i]
		if want.Name != t.ImageName(m.Version) || want.OS != t.OS || want.Arch != t.Arch {
			return fmt.Errorf("%w: %s isn't the %s-%s image of %s", ErrImage, want.Name, t.OS, t.Arch, m.Version)
		}
		file := filepath.Join(dir, want.Name)
		sum, size, err := FileSHA256(file)
		if err != nil {
			return err
		}
		if sum != want.SHA256 || size != want.Size {
			return fmt.Errorf("%w: %s has another size or digest", ErrImage, want.Name)
		}
		got, err := InspectImage(file, t, m.Version)
		if err != nil {
			return fmt.Errorf("%w: %s: %w", ErrImage, want.Name, err)
		}
		got.Name, got.Size, got.SHA256 = want.Name, want.Size, want.SHA256
		if got != want {
			return fmt.Errorf("%w: %s is %+v, release.json says %+v", ErrImage, want.Name, got, want)
		}
	}
	return nil
}
