// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"runtime"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	packages_model "gitea.dev/models/packages"
	container_model "gitea.dev/models/packages/container"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/imageref"
	"gitea.dev/modules/json"
	"gitea.dev/modules/util"
	packages_service "gitea.dev/services/packages"

	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

// The fleet's images are the fleet repo owner's anorak-fleet container package, tagged with their recipe hash, written
// by the registry's own code (FleetImages, which the container registry sets) and read back by digest for each load.

const (
	maxArchiveEntries = 2000
	maxImageMeta      = 4 * 1024 * 1024
	maxImageSize      = 16 * 1024 * 1024 * 1024
)

var (
	manifestTypes = []string{oci.MediaTypeImageManifest, "application/vnd.docker.distribution.manifest.v2+json"}
	configTypes   = []string{oci.MediaTypeImageConfig, "application/vnd.docker.container.image.v1+json"}
	layerTypes    = []string{
		oci.MediaTypeImageLayer, oci.MediaTypeImageLayerGzip, oci.MediaTypeImageLayerZstd,
		"application/vnd.docker.image.rootfs.diff.tar.gzip",
	}
)

// FleetImageRegistry writes the fleet's images in the packages registry; the container registry sets FleetImages, as
// only its own code writes a registry image
type FleetImageRegistry interface {
	// Import publishes the OCI archive's image as owner's anorak-fleet:<tag> by creator, refusing a tag that holds another
	// image
	Import(ctx context.Context, owner, creator *user_model.User, tag, archive string) (manifestDigest string, err error)
	// Delete removes owner's anorak-fleet:<tag> while it still holds manifestDigest
	Delete(ctx context.Context, owner *user_model.User, tag, manifestDigest string) error
}

var FleetImages FleetImageRegistry

var (
	errNoImageStore   = errors.New("the image store isn't set up")
	errFleetImageGone = util.NewNotExistErrorf("the image's package was deleted, perhaps by a cleanup rule")
)

// FleetArchive is the one image an OCI archive holds
type FleetArchive struct {
	Manifest     oci.Manifest
	ManifestDesc oci.Descriptor
	Blobs        map[string]int64 // digest → size: the manifest, config and layers
}

// ReadFleetArchive checks an OCI archive: only oci-layout, index.json and blobs/sha256/<hex>, each once; one image
// manifest, for this machine's platform, whose config and layers are all there with their sizes and media types
func ReadFleetArchive(file string) (*FleetArchive, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sizes := map[string]int64{}
	var index []byte
	tr := tar.NewReader(f)
	for n := 0; ; n++ {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, err
		}
		name := path.Clean(strings.TrimPrefix(h.Name, "./"))
		if n >= maxArchiveEntries {
			return nil, errors.New("the image archive has too many entries")
		}
		if h.Typeflag == tar.TypeDir && (name == "blobs" || name == "blobs/sha256") {
			continue
		}
		if h.Typeflag != tar.TypeReg {
			return nil, fmt.Errorf("the image archive holds %s, which isn't a regular file", name)
		}
		if _, dup := sizes[name]; dup {
			return nil, fmt.Errorf("the image archive holds %s twice", name)
		}
		hexDigest, isBlob := strings.CutPrefix(name, "blobs/sha256/")
		switch {
		case name == "oci-layout":
		case name == "index.json":
			if h.Size > maxImageMeta {
				return nil, errors.New("the image archive's index.json is too big")
			}
			if index, err = io.ReadAll(tr); err != nil {
				return nil, err
			}
		case isBlob && imageref.DigestRE.MatchString("sha256:"+hexDigest):
			name = "sha256:" + hexDigest
		default:
			return nil, fmt.Errorf("the image archive holds %s, which an OCI archive doesn't", name)
		}
		sizes[name] = h.Size
	}
	var idx oci.Index
	if err := json.Unmarshal(index, &idx); err != nil || idx.SchemaVersion != 2 || len(idx.Manifests) != 1 {
		return nil, errors.New("the image archive's index.json must name one image manifest")
	}
	img := &FleetArchive{ManifestDesc: idx.Manifests[0], Blobs: map[string]int64{}}
	need := func(d oci.Descriptor, types []string, maxSize int64) error {
		if !imageref.DigestRE.MatchString(string(d.Digest)) || !slices.Contains(types, d.MediaType) {
			return fmt.Errorf("the image archive's %s %s isn't one an image holds", d.MediaType, d.Digest)
		}
		if size, ok := sizes[string(d.Digest)]; !ok || size != d.Size || d.Size > maxSize {
			return fmt.Errorf("the image archive's blob %s is missing or not %d bytes", d.Digest, d.Size)
		}
		img.Blobs[string(d.Digest)] = d.Size
		return nil
	}
	if err := need(img.ManifestDesc, manifestTypes, maxImageMeta); err != nil {
		return nil, err
	}
	data, err := ReadFleetArchiveBlob(file, string(img.ManifestDesc.Digest))
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &img.Manifest); err != nil {
		return nil, fmt.Errorf("the image manifest: %w", err)
	}
	if err := need(img.Manifest.Config, configTypes, maxImageMeta); err != nil {
		return nil, err
	}
	var total int64
	for _, l := range img.Manifest.Layers {
		if err := need(l, layerTypes, maxImageSize); err != nil {
			return nil, err
		}
		total += l.Size
	}
	if total > maxImageSize {
		return nil, errors.New("the image is over 16 GiB")
	}
	data, err = ReadFleetArchiveBlob(file, string(img.Manifest.Config.Digest))
	if err != nil {
		return nil, err
	}
	var cfg oci.Image
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("the image config: %w", err)
	}
	if cfg.OS != "linux" || cfg.Architecture != runtime.GOARCH {
		return nil, fmt.Errorf("the image is for %s/%s, not linux/%s", cfg.OS, cfg.Architecture, runtime.GOARCH)
	}
	return img, nil
}

// EachFleetArchiveBlob walks the archive's blobs, giving each one's digest and content
func EachFleetArchiveBlob(file string, fn func(blobDigest string, r io.Reader) error) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	tr := tar.NewReader(f)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
		if hexDigest, ok := strings.CutPrefix(path.Clean(strings.TrimPrefix(h.Name, "./")), "blobs/sha256/"); ok {
			if err := fn("sha256:"+hexDigest, tr); err != nil {
				return err
			}
		}
	}
}

// ReadFleetArchiveBlob reads a small blob of the archive: its manifest or config
func ReadFleetArchiveBlob(file, want string) ([]byte, error) {
	var data []byte
	err := EachFleetArchiveBlob(file, func(d string, r io.Reader) error {
		if d != want {
			return nil
		}
		var err error
		data, err = io.ReadAll(io.LimitReader(r, maxImageMeta+1))
		return err
	})
	if err == nil && data == nil {
		err = fmt.Errorf("the image archive has no blob %s", want)
	}
	return data, err
}

// importFleetImage publishes the image in the OCI archive file as the fleet repo owner's anorak-fleet:<recipeHash>, by
// the approver
func importFleetImage(ctx context.Context, repoID int64, creator *user_model.User, recipeHash, file string) (manifestDigest string, size int64, _ error) {
	if FleetImages == nil {
		return "", 0, errNoImageStore
	}
	img, err := ReadFleetArchive(file)
	if err != nil {
		return "", 0, err
	}
	for _, n := range img.Blobs {
		size += n
	}
	repo, err := repo_model.GetRepositoryByID(ctx, repoID)
	if err != nil {
		return "", 0, err
	}
	if err := repo.LoadOwner(ctx); err != nil {
		return "", 0, err
	}
	manifestDigest, err = FleetImages.Import(ctx, repo.Owner, creator, recipeHash, file)
	return manifestDigest, size, err
}

// fleetImageBlob finds a blob of ownerID's anorak-fleet image by digest, in any of its versions
func fleetImageBlob(ctx context.Context, ownerID int64, blobDigest string, manifest bool) (*packages_model.PackageFileDescriptor, error) {
	pfd, err := container_model.GetContainerBlob(ctx, &container_model.BlobSearchOptions{
		OwnerID: ownerID, Image: anorak_model.FleetImagePackage, Digest: blobDigest, IsManifest: manifest,
	})
	if errors.Is(err, container_model.ErrContainerBlobNotExist) {
		return nil, errFleetImageGone
	}
	return pfd, err
}

// fleetImageExists reports whether the image's manifest is still in the registry; any other error is the caller's
func fleetImageExists(ctx context.Context, ownerID int64, manifestDigest string) (bool, error) {
	_, err := fleetImageBlob(ctx, ownerID, manifestDigest, true)
	if errors.Is(err, errFleetImageGone) {
		return false, nil
	}
	return err == nil, err
}

// exportFleetImage writes ownerID's image of manifestDigest as an OCI archive whose one image is named name (repo:tag),
// as a runner's Docker loads it. It reads by digest, so it gives that image or fails, whatever tags point at now.
func exportFleetImage(ctx context.Context, ownerID int64, manifestDigest, name string, w io.Writer) error {
	pfd, err := fleetImageBlob(ctx, ownerID, manifestDigest, true)
	if err != nil {
		return err
	}
	manifestData, err := readStoredBlob(pfd.Blob)
	if err != nil {
		return err
	}
	if sum := sha256.Sum256(manifestData); "sha256:"+hex.EncodeToString(sum[:]) != manifestDigest {
		return fmt.Errorf("the stored manifest doesn't match %s", manifestDigest)
	}
	var manifest oci.Manifest
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		return err
	}
	mediaType := manifest.MediaType
	if mediaType == "" {
		mediaType = oci.MediaTypeImageManifest
	}
	repo, tag, _ := strings.Cut(name, ":")
	index, err := json.Marshal(oci.Index{
		Versioned: specs.Versioned{SchemaVersion: 2}, MediaType: oci.MediaTypeImageIndex,
		Manifests: []oci.Descriptor{{
			MediaType: mediaType, Digest: digest.Digest(manifestDigest), Size: int64(len(manifestData)),
			Annotations: map[string]string{"io.containerd.image.name": repo + ":" + tag, oci.AnnotationRefName: tag},
		}},
	})
	if err != nil {
		return err
	}
	tw := tar.NewWriter(w)
	put := func(name string, size int64, r io.Reader) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: size, Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err := io.Copy(tw, r)
		return err
	}
	if err := put("oci-layout", int64(len(ociLayout)), strings.NewReader(ociLayout)); err != nil {
		return err
	}
	if err := put("index.json", int64(len(index)), bytes.NewReader(index)); err != nil {
		return err
	}
	if err := put("blobs/sha256/"+strings.TrimPrefix(manifestDigest, "sha256:"), int64(len(manifestData)), bytes.NewReader(manifestData)); err != nil {
		return err
	}
	for _, d := range append([]oci.Descriptor{manifest.Config}, manifest.Layers...) {
		bf, err := fleetImageBlob(ctx, ownerID, string(d.Digest), false)
		if err != nil {
			return err
		}
		rc, err := packages_service.OpenBlobStream(bf.Blob)
		if err != nil {
			return err
		}
		err = put("blobs/sha256/"+d.Digest.Encoded(), bf.Blob.Size, rc)
		rc.Close()
		if err != nil {
			return err
		}
	}
	return tw.Close()
}

const ociLayout = `{"imageLayoutVersion":"1.0.0"}`

func readStoredBlob(pb *packages_model.PackageBlob) ([]byte, error) {
	rc, err := packages_service.OpenBlobStream(pb)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, maxImageMeta))
}

func init() {
	packages_service.FleetImageGuard = removeUnusedFleetImages
}

var (
	errFleetImageKept      = util.ErrorWrapTranslatable(util.ErrorWrap(util.ErrUnprocessableContent, "the runner fleet still uses this image"), "packages.fleet_image_kept")
	errFleetImagesBuilding = util.ErrorWrapTranslatable(util.ErrorWrap(util.ErrUnprocessableContent, "the runner fleet is building images"), "packages.fleet_images_building")
)

// removeUnusedFleetImages runs remove of pv (nil: every version of p) under the fleet lock, as pruning does, so no apply
// or slot takes the image in between. It refuses while an apply is building or a build still runs, as builds reuse and
// import images outside the lock after a check under it, and when one of them is an image of p's owner the fleet keeps,
// by its tag (the recipe hash) or manifest digest.
func removeUnusedFleetImages(ctx context.Context, p *packages_model.Package, pv *packages_model.PackageVersion, remove func(context.Context) error) error {
	return anorak_model.WithFleet(ctx, func(ctx context.Context) error {
		if busy, err := anorak_model.LatestFleetApply(ctx, 0, anorak_model.FleetApplyBuilding); err != nil {
			return err
		} else if busy != nil || fleetBuildsRunning.Load() > 0 {
			return errFleetImagesBuilding
		}
		keepHash, keepDigest, err := fleetImagesKept(ctx)
		if err != nil {
			return err
		}
		imgs, err := anorak_model.ListFleetImages(ctx, 0)
		if err != nil {
			return err
		}
		keptTag, keptDigest := map[string]bool{}, map[string]bool{}
		for _, img := range imgs {
			if img.PackageOwnerID == p.OwnerID && (keepHash[img.RecipeHash] || keepDigest[img.Digest]) {
				keptTag[img.RecipeHash], keptDigest[img.Digest] = true, true
			}
		}
		pvs := []*packages_model.PackageVersion{pv}
		if pv == nil {
			if pvs, _, err = packages_model.SearchVersions(ctx, &packages_model.PackageSearchOptions{PackageID: p.ID}); err != nil {
				return err
			}
		}
		for _, v := range pvs {
			if keptTag[v.LowerVersion] {
				return errFleetImageKept
			}
			files, err := packages_model.GetFilesByVersionID(ctx, v.ID)
			if err != nil {
				return err
			}
			for _, pf := range files {
				if pf.IsLead && keptDigest[pf.CompositeKey] {
					return errFleetImageKept
				}
			}
		}
		return remove(ctx)
	})
}

// deleteFleetImagePackage removes an image's tag, unless it holds another image by now; its blobs go with the
// packages cleanup
func deleteFleetImagePackage(ctx context.Context, ownerID int64, recipeHash, manifestDigest string) error {
	if FleetImages == nil {
		return errNoImageStore
	}
	owner, err := user_model.GetUserByID(ctx, ownerID)
	if user_model.IsErrUserNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	return FleetImages.Delete(ctx, owner, recipeHash, manifestDigest)
}
