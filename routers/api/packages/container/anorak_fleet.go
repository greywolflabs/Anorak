// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package container

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	packages_model "gitea.dev/models/packages"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/globallock"
	packages_module "gitea.dev/modules/packages"
	container_module "gitea.dev/modules/packages/container"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	packages_service "gitea.dev/services/packages"
)

// The runner fleet's built images are written here, by the registry's own code, as if pushed by their approver
func init() {
	anorak_service.FleetImages = fleetImages{}
}

type fleetImages struct{}

func (fleetImages) Import(ctx context.Context, owner, creator *user_model.User, tag, archive string, check func(context.Context) error) (_ string, err error) {
	img, err := anorak_service.ReadFleetArchive(archive)
	if err != nil {
		return "", err
	}
	manifestDigest := string(img.ManifestDesc.Digest)
	if err := check(ctx); err != nil { // before any blob is written: the upload version serves blobs by digest too
		return "", err
	}
	before, err := uploadDigests(ctx, owner.ID)
	if err != nil {
		return "", err
	}
	added := map[string]bool{} // blobs this import put in the upload version, which are its own to take back
	published := false
	defer func() {
		if !published && len(added) > 0 { // a refusal or a failure leaves no blob of the image readable by digest
			err = errors.Join(err, dropFleetUploads(context.WithoutCancel(ctx), owner.ID, added))
		}
	}()
	pci := &packages_service.PackageCreationInfo{
		PackageInfo: packages_service.PackageInfo{Owner: owner, PackageType: packages_model.TypeContainer, Name: anorak_model.FleetImagePackage},
		Creator:     creator,
	}
	seen := map[string]bool{}
	if err := anorak_service.EachFleetArchiveBlob(archive, func(d string, r io.Reader) error {
		size, ok := img.Blobs[d]
		if !ok || seen[d] || d == manifestDigest {
			return nil
		}
		seen[d] = true
		buf, err := packages_module.CreateHashedBufferFromReader(io.LimitReader(r, size))
		if err != nil {
			return err
		}
		defer buf.Close()
		if _, _, sum, _ := buf.Sums(); "sha256:"+hex.EncodeToString(sum) != d || buf.Size() != size {
			return fmt.Errorf("the image archive's blob %s doesn't match its digest", d)
		}
		if _, err := saveAsPackageBlob(ctx, buf, pci); err != nil {
			return err
		}
		added[d] = !before[d] // one already there may be another push's, still waiting for its manifest
		return nil
	}); err != nil {
		return "", err
	}
	manifest, err := anorak_service.ReadFleetArchiveBlob(archive, manifestDigest)
	if err != nil {
		return "", err
	}

	releaser, err := globallock.Lock(ctx, containerGlobalLockKey(owner.ID, anorak_model.FleetImagePackage, "manifest"))
	if err != nil {
		return "", err
	}
	defer releaser()
	if err := check(ctx); err != nil { // visibility changed during the upload
		return "", err
	}
	switch held, err := taggedManifest(ctx, owner.ID, tag); {
	case err != nil:
		return "", err
	case held == manifestDigest:
		return manifestDigest, nil // built before, its import cut short after the manifest
	case held != "":
		return "", util.NewInvalidArgumentErrorf("%s:%s holds another image, which a build never replaces", anorak_model.FleetImagePackage, tag)
	}
	buf, err := packages_module.CreateHashedBufferFromReader(bytes.NewReader(manifest))
	if err != nil {
		return "", err
	}
	defer buf.Close()
	got, err := processOciImageManifest(ctx, &manifestCreationInfo{
		MediaType: img.ManifestDesc.MediaType, Owner: owner, Creator: creator,
		Image: anorak_model.FleetImagePackage, Reference: tag, IsTagged: true,
	}, buf)
	if err != nil {
		return "", err
	}
	published = true // the manifest took its blobs out of the upload version
	if got != manifestDigest {
		return "", fmt.Errorf("the registry kept the manifest as %s, not %s", got, manifestDigest)
	}
	return got, nil
}

func (fleetImages) Delete(ctx context.Context, owner *user_model.User, tag, manifestDigest string) error {
	releaser, err := globallock.Lock(ctx, containerGlobalLockKey(owner.ID, anorak_model.FleetImagePackage, "manifest"))
	if err != nil {
		return err
	}
	defer releaser()
	pv, err := packages_model.GetVersionByNameAndVersion(ctx, owner.ID, packages_model.TypeContainer, anorak_model.FleetImagePackage, tag)
	if errors.Is(err, packages_model.ErrPackageNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if held, err := leadDigest(ctx, pv); err != nil || held != manifestDigest {
		return err // someone else's image under that tag by now: theirs to keep
	}
	return packages_service.DeletePackageVersionAndReferences(ctx, pv)
}

// uploadFiles lists the image's upload version, where blobs wait for their manifest
func uploadFiles(ctx context.Context, ownerID int64) ([]*packages_model.PackageFile, error) {
	pv, err := packages_model.GetInternalVersionByNameAndVersion(ctx, ownerID, packages_model.TypeContainer, anorak_model.FleetImagePackage, container_module.UploadVersion)
	if errors.Is(err, packages_model.ErrPackageNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return packages_model.GetFilesByVersionID(ctx, pv.ID)
}

func uploadDigests(ctx context.Context, ownerID int64) (map[string]bool, error) {
	files, err := uploadFiles(ctx, ownerID)
	digests := make(map[string]bool, len(files))
	for _, pf := range files {
		digests["sha256:"+strings.TrimPrefix(pf.LowerName, "sha256_")] = true
	}
	return digests, err
}

// dropFleetUploads removes the blobs an import added to the image's upload version, and only those: a layer other
// images share stays where they keep it
func dropFleetUploads(ctx context.Context, ownerID int64, added map[string]bool) error {
	files, err := uploadFiles(ctx, ownerID)
	if err != nil {
		return err
	}
	for _, pf := range files {
		if added["sha256:"+strings.TrimPrefix(pf.LowerName, "sha256_")] {
			if err := packages_service.DeletePackageFile(ctx, pf); err != nil {
				return err
			}
		}
	}
	return nil
}

// taggedManifest is the manifest digest anorak-fleet:<tag> holds, "" for no such tag
func taggedManifest(ctx context.Context, ownerID int64, tag string) (string, error) {
	pv, err := packages_model.GetVersionByNameAndVersion(ctx, ownerID, packages_model.TypeContainer, anorak_model.FleetImagePackage, tag)
	if errors.Is(err, packages_model.ErrPackageNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	return leadDigest(ctx, pv)
}

func leadDigest(ctx context.Context, pv *packages_model.PackageVersion) (string, error) {
	files, err := packages_model.GetFilesByVersionID(ctx, pv.ID)
	if err != nil {
		return "", err
	}
	for _, pf := range files {
		if pf.IsLead {
			return pf.CompositeKey, nil
		}
	}
	return "", nil
}
