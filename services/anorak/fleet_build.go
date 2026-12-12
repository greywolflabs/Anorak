// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/imageref"
	"gitea.dev/modules/anorak/runnerfleet"
	"gitea.dev/modules/git"
	"gitea.dev/modules/log"
	"gitea.dev/modules/proxy"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	"gitea.dev/services/anorak/runners"
)

// The build worker builds the images of approved fleets, one apply at a time, then applies them. It is the only caller
// of the builder, and it takes only building applies, which only a site admin's merge or Apply records.

var (
	buildKick = make(chan struct{}, 1)
	// FleetBuildsEvery is how often building applies are looked for without a kick
	FleetBuildsEvery = 30 * time.Second
	// ResolveBase looks up the digest of a base image; tests swap it
	ResolveBase = func(ctx context.Context, r imageref.Ref) (string, error) {
		return imageref.Resolve(ctx, registryClient(), r)
	}
	// registryClient goes out through the instance's proxy, read once settings are loaded, following at most 3
	// redirects, all HTTPS
	registryClient = sync.OnceValue(func() *http.Client {
		return &http.Client{
			Timeout:   30 * time.Second,
			Transport: &http.Transport{Proxy: proxy.Proxy()},
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 3 || req.URL.Scheme != "https" {
					return errors.New("the registry redirected too often, or away from HTTPS")
				}
				return nil
			},
		}
	})

	buildMu     sync.Mutex
	buildRow    *anorak_model.FleetApply // the apply being built
	buildCancel context.CancelFunc
)

// KickFleetBuilds asks for a build pass soon
func KickFleetBuilds() {
	select {
	case buildKick <- struct{}{}:
	default:
	}
}

// cancelFleetBuildsBefore stops the running build when its apply went stale: older than beforeID, or of another
// commit than keepCommit
func cancelFleetBuildsBefore(beforeID int64, keepCommit string) {
	buildMu.Lock()
	defer buildMu.Unlock()
	if buildRow == nil {
		return
	}
	if beforeID != 0 && buildRow.ID < beforeID || keepCommit != "" && buildRow.CommitSHA != keepCommit {
		buildCancel()
	}
}

func buildsDir() string { return filepath.Join(setting.AppDataPath, "tmp", "anorak-fleet-builds") }

// ClearFleetBuilds removes what a stop left of builds: builder containers and build folders. A building image is
// then built again, and a building apply resumed, by the next pass.
func ClearFleetBuilds(ctx context.Context) {
	passMu.Lock()
	defer passMu.Unlock()
	if runners.Enabled() {
		if err := runners.RemoveBuilders(ctx); err != nil {
			log.Error("%s fleet builds: %v", logPrefix, err)
		}
	}
	if err := os.RemoveAll(buildsDir()); err != nil {
		log.Error("%s fleet builds: %v", logPrefix, err)
	}
}

// buildsCleared closes once what a stop left of builds is cleared, before which no trial builds either
var buildsCleared = make(chan struct{})

// StartFleetBuilds runs the build worker, after clearing what a stop left
func StartFleetBuilds(ctx context.Context) {
	go func() {
		ClearFleetBuilds(ctx)
		close(buildsCleared)
		t := time.NewTicker(FleetBuildsEvery)
		defer t.Stop()
		for {
			if err := FleetBuildPass(ctx); err != nil {
				log.Error("%s fleet builds: %v", logPrefix, err)
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			case <-buildKick:
			}
		}
	}()
}

var passMu sync.Mutex // one pass at a time, a test's beside the worker's

// FleetBuildPass builds and applies the newest building apply; older ones are stale
func FleetBuildPass(ctx context.Context) error {
	passMu.Lock()
	defer passMu.Unlock()
	rows, err := anorak_model.ListFleetApplies(ctx, 0, anorak_model.FleetApplyBuilding)
	if err != nil || len(rows) == 0 {
		return err
	}
	row := rows[len(rows)-1]
	if len(rows) > 1 {
		if err := anorak_model.WithFleet(ctx, func(ctx context.Context) error {
			return anorak_model.SkipFleetBuilds(ctx, 0, row.ID, "", "a newer commit was approved")
		}); err != nil {
			return err
		}
	}
	bctx, cancel := context.WithCancel(ctx)
	defer cancel()
	buildMu.Lock()
	buildRow, buildCancel = row, cancel
	buildMu.Unlock()
	defer func() {
		buildMu.Lock()
		buildRow, buildCancel = nil, nil
		buildMu.Unlock()
	}()

	doer, err := user_model.GetUserByID(ctx, row.DoerID)
	if err == nil && !doer.IsAdmin {
		err = errMergerNoAdmin
	}
	var built map[string]*builtImage
	if err == nil {
		built, err = buildFleetImages(bctx, doer, row)
	}
	if bctx.Err() != nil && ctx.Err() == nil {
		return nil // went stale: whatever made it so recorded why
	} else if ctx.Err() != nil {
		return ctx.Err() // stopping: resumed at the next start
	}
	if err == nil {
		_, err = applyFleet(ctx, doer, row, built)
	}
	settleFleetApply(ctx, row, err)
	if err == nil {
		return pruneFleetImages(ctx)
	}
	return nil
}

// errImageFailed is a build that failed; its log is on the image's row
type errImageFailed struct{ template string }

func (e errImageFailed) Error() string {
	return fmt.Sprintf("%s/%s.yaml: the image failed to build: its log is on the Fleet page", runnerfleet.TemplatesDir, e.template)
}

func (errImageFailed) Unwrap() error { return util.ErrInvalidArgument }

// buildFleetImages builds the recipe templates' images of a building apply's commit, each only when no image of its
// recipe hash is there yet. The apply must still be building and its commit the head before each build.
func buildFleetImages(ctx context.Context, doer *user_model.User, row *anorak_model.FleetApply) (map[string]*builtImage, error) {
	fleetBuildsRunning.Add(1)
	defer fleetBuildsRunning.Add(-1)
	var repo *repo_model.Repository
	var fleet *runnerfleet.Fleet
	check := func() error {
		return anorak_model.WithFleet(ctx, func(ctx context.Context) error {
			if err := checkFleetBuildCurrent(ctx, row); err != nil {
				return err
			}
			r, gone, err := FleetRepo(ctx)
			if err != nil {
				return err
			} else if gone || r == nil || r.ID != row.RepoID {
				return ErrFleetNoRepo
			}
			f, head, err := ReadFleet(ctx, r)
			if problems, ok := errors.AsType[runnerfleet.Errors](err); ok {
				return FleetRefused{Problems: strings.Split(problems.Error(), "\n")}
			} else if err != nil {
				return err
			} else if head != row.CommitSHA {
				return ErrFleetMoved
			}
			repo, fleet = r, f
			return nil
		})
	}
	if err := check(); err != nil {
		return nil, err
	}
	built := map[string]*builtImage{}
	if row.Images == nil {
		row.Images = map[string]string{}
	}
	for _, t := range fleet.Templates {
		if !t.Image.HasRecipe() {
			continue
		}
		if err := check(); err != nil {
			return nil, err
		}
		b, err := buildFleetImage(ctx, repo, doer, row, t)
		if err != nil {
			return nil, err
		}
		built[t.Name] = b
		row.Images[t.Name] = b.Recipe
		if err := anorak_model.UpdateFleetApply(ctx, row, "images"); err != nil {
			return nil, err
		}
	}
	return built, nil
}

// fleetBuildsRunning counts buildFleetImages calls still running, a cancelled one included, as they reuse and import
// images outside the fleet lock. It goes up before their first check under the lock.
var fleetBuildsRunning atomic.Int32

// buildFleetImage resolves a template's bases, renders its Containerfile and builds it, unless its recipe hash is
// built already, then publishes the image as the fleet repo owner's anorak-fleet:<recipe hash>
func buildFleetImage(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, row *anorak_model.FleetApply, t *runnerfleet.Template) (*builtImage, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	dir := filepath.Join(buildsDir(), hex.EncodeToString(b))
	contextDir, out := filepath.Join(dir, "context"), filepath.Join(dir, "out")
	for _, d := range []string{contextDir, out} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	defer os.RemoveAll(dir)

	recipe, contextTree, bases, err := renderFleetRecipe(ctx, repo, row.CommitSHA, t, contextDir, ResolveBase)
	if err != nil {
		return nil, err
	}
	hash := runnerfleet.RecipeHash(runners.BuilderImage, runtime.GOARCH, contextTree, recipe)

	img, err := anorak_model.GetFleetImage(ctx, 0, hash)
	if err == nil && img.State == anorak_model.FleetImageReady && img.PackageOwnerID == repo.OwnerID {
		exists, err := fleetImageExists(ctx, img.PackageOwnerID, img.Digest)
		if err != nil {
			return nil, err // not gone, only unreadable now: retried, not rebuilt
		} else if exists {
			return &builtImage{Recipe: hash, Bases: bases, Digest: img.Digest}, nil
		}
	}
	switch {
	case errors.Is(err, util.ErrNotExist):
		img = &anorak_model.FleetImage{RecipeHash: hash}
	case err != nil:
		return nil, err
	}
	img.PackageOwnerID, img.CommitSHA, img.Template, img.Bases = repo.OwnerID, row.CommitSHA, t.Name, bases
	img.State, img.Log, img.Digest, img.Size = anorak_model.FleetImageBuilding, "", "", 0
	if err := saveFleetImage(ctx, img); err != nil {
		return nil, err
	}
	containerfile := filepath.Join(dir, "Containerfile")
	if err := os.WriteFile(containerfile, []byte(recipe), 0o600); err != nil {
		return nil, err
	}
	logText, err := runners.Build(ctx, contextDir, containerfile, out)
	if err == nil {
		img.Digest, img.Size, err = importFleetImage(ctx, repo.ID, doer, hash, filepath.Join(out, "image.tar"))
		if err != nil {
			logText += "\nkeeping the image: " + err.Error()
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err() // a stale or stopping build fails nothing: a later pass builds it again
	}
	img.Log = logText
	if err != nil {
		img.State = anorak_model.FleetImageFailed
		if serr := anorak_model.UpdateFleetImage(ctx, img, "state", "log"); serr != nil {
			return nil, serr
		}
		return nil, errImageFailed{t.Name}
	}
	img.State = anorak_model.FleetImageReady
	if err := anorak_model.UpdateFleetImage(ctx, img, "state", "log", "digest", "size"); err != nil {
		return nil, err
	}
	return &builtImage{Recipe: hash, Bases: bases, Digest: img.Digest}, nil
}

// renderFleetRecipe resolves a template's bases with lookup and renders its Containerfile; a containerfile template's
// context folder at commitSHA is exported into contextDir, and contextTree is its tree ID
func renderFleetRecipe(ctx context.Context, repo *repo_model.Repository, commitSHA string, t *runnerfleet.Template, contextDir string,
	lookup func(context.Context, imageref.Ref) (string, error),
) (recipe, contextTree string, bases map[string]string, _ error) {
	file := runnerfleet.TemplatesDir + "/" + t.Name + ".yaml"
	bases = map[string]string{}
	resolve := func(r imageref.Ref) (string, error) {
		d, err := lookup(ctx, r)
		if err != nil {
			return "", util.NewInvalidArgumentErrorf("%s: %v", file, err)
		}
		bases[r.String()] = d
		return d, nil
	}
	if t.Image.Containerfile != "" {
		var err error
		if contextTree, err = exportFleetContext(ctx, repo, commitSHA, t.Name, contextDir); err != nil {
			return "", "", nil, err
		}
		cfPath := runnerfleet.TemplatesDir + "/" + t.Name + "/" + t.Image.Containerfile
		data, err := os.ReadFile(filepath.Join(contextDir, t.Image.Containerfile))
		if err != nil {
			return "", "", nil, err
		}
		cf, errs := runnerfleet.CheckContainerfile(cfPath, data)
		if errs != nil {
			return "", "", nil, FleetRefused{Problems: []string{errs.Error()}}
		}
		for _, r := range cf.Bases() {
			if _, err := resolve(r); err != nil {
				return "", "", nil, err
			}
		}
		recipe = cf.Render(bases)
	} else {
		from, err := imageref.Parse(t.Image.From)
		if err != nil {
			return "", "", nil, util.NewInvalidArgumentErrorf("%s: %v", file, err)
		}
		d, err := resolve(from)
		if err != nil {
			return "", "", nil, err
		}
		recipe = runnerfleet.Generated(&t.Image, from, d)
	}
	return recipe, contextTree, bases, nil
}

func saveFleetImage(ctx context.Context, img *anorak_model.FleetImage) error {
	if img.ID == 0 {
		return anorak_model.InsertFleetImage(ctx, img)
	}
	return anorak_model.UpdateFleetImage(ctx, img, "package_owner_id", "commit_sha", "template", "bases", "state", "log", "digest", "size")
}

// exportFleetContext writes a template's build context folder at commit into dir, with the checks ReadFleet made, and
// gives the folder's tree ID
func exportFleetContext(ctx context.Context, repo *repo_model.Repository, commitSHA, template, dir string) (string, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return "", err
	}
	defer closer.Close()
	commit, err := gitRepo.GetCommit(ctx, commitSHA)
	if err != nil {
		return "", err
	}
	te, files, problems, err := fleetContext(ctx, gitRepo, commit, runnerfleet.TemplatesDir+"/"+template)
	if err != nil {
		return "", err
	} else if len(problems) > 0 {
		return "", FleetRefused{Problems: strings.Split(problems.Error(), "\n")}
	}
	for _, f := range files {
		target := filepath.Join(dir, filepath.FromSlash(f.Name()))
		if !isWithin(dir, target) {
			return "", fmt.Errorf("%s leaves its folder", f.Name())
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return "", err
		}
		mode := os.FileMode(0o644)
		if f.IsExecutable() {
			mode = 0o755
		}
		if err := writeBlob(ctx, f.Blob(gitRepo), target, mode); err != nil {
			return "", err
		}
	}
	return te.ID.String(), nil
}

func isWithin(dir, target string) bool {
	rel, err := filepath.Rel(dir, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../") && !filepath.IsAbs(rel)
}

func writeBlob(ctx context.Context, blob *git.Blob, target string, mode os.FileMode) error {
	r, err := blob.DataAsync(ctx)
	if err != nil {
		return err
	}
	defer r.Close()
	f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// pruneFleetImages drops images nothing refers to any more: not a slot, not one of the last three applied fleets, not
// an apply still pending, building or waiting. Failed builds go after 30 days. It runs in the worker under the fleet
// lock, so no apply or new slot can take an image while it goes.
func pruneFleetImages(ctx context.Context) error {
	return anorak_model.WithFleet(ctx, func(ctx context.Context) error {
		keepHash, keepDigest, err := fleetImagesKept(ctx)
		if err != nil {
			return err
		}
		imgs, err := anorak_model.ListFleetImages(ctx, 0)
		if err != nil {
			return err
		}
		monthAgo := timeutil.TimeStampNow().Add(-30 * 24 * 3600)
		for _, img := range imgs {
			switch {
			case img.State == anorak_model.FleetImageReady && (keepHash[img.RecipeHash] || keepDigest[img.Digest]):
				continue
			case img.State == anorak_model.FleetImageBuilding:
				continue
			case img.State == anorak_model.FleetImageFailed && (keepHash[img.RecipeHash] || img.UpdatedUnix > monthAgo):
				continue
			}
			if err := deleteFleetImagePackage(ctx, img.PackageOwnerID, img.RecipeHash, img.Digest); err != nil {
				return err
			}
			if err := anorak_model.DeleteFleetImage(ctx, img.ID); err != nil {
				return err
			}
			log.Info("%s fleet: image %s of %s removed", logPrefix, img.RecipeHash[:12], img.Template)
		}
		return nil
	})
}

// fleetImagesKept are the recipe hashes and digests of the images something refers to: a slot, one of the last three
// applied fleets, an apply still pending, building or waiting. Callers hold the fleet lock.
func fleetImagesKept(ctx context.Context) (keepHash, keepDigest map[string]bool, _ error) {
	keepHash, keepDigest = map[string]bool{}, map[string]bool{}
	applied, err := anorak_model.LatestFleetApplies(ctx, 0, anorak_model.FleetApplyApplied, 3)
	if err != nil {
		return nil, nil, err
	}
	for _, a := range applied {
		spec, err := a.LoadSpec()
		if err != nil {
			return nil, nil, err
		}
		for _, t := range spec.Templates {
			keepHash[t.Recipe] = true
		}
	}
	for _, state := range []string{anorak_model.FleetApplyPending, anorak_model.FleetApplyBuilding, anorak_model.FleetApplyWaiting} {
		rows, err := anorak_model.ListFleetApplies(ctx, 0, state)
		if err != nil {
			return nil, nil, err
		}
		for _, a := range rows {
			for _, h := range a.Images {
				keepHash[h] = true
			}
		}
	}
	slots, err := anorak_model.ListFleetSlots(ctx, 0)
	if err != nil {
		return nil, nil, err
	}
	for _, s := range slots {
		if _, d, ok := cutDigest(s.Image); ok {
			keepDigest[d] = true
		}
	}
	return keepHash, keepDigest, nil
}

func cutDigest(ref string) (name, digest string, ok bool) { return strings.Cut(ref, "@") }

// exportSlotImage streams the image a fleet slot names, name@sha256:…, as an OCI archive for its runner's Docker
func exportSlotImage(ctx context.Context, ref string, w io.Writer) error {
	name, digest, ok := cutDigest(ref)
	if !ok {
		return fmt.Errorf("%q isn't a built image", ref)
	}
	img, err := anorak_model.GetReadyFleetImageByDigest(ctx, 0, digest)
	if err != nil {
		return err
	}
	err = exportFleetImage(ctx, img.PackageOwnerID, digest, name+":"+img.RecipeHash[:12], w)
	if errors.Is(err, errFleetImageGone) { // the Fleet page offers Apply, which builds it again
		img.State, img.Log = anorak_model.FleetImageFailed, errFleetImageGone.Error()+": apply the fleet again to rebuild it"
		if uerr := anorak_model.UpdateFleetImage(ctx, img, "state", "log"); uerr != nil {
			return errors.Join(err, uerr)
		}
	}
	return err
}
