// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package acpinstall

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

var (
	// ErrNoDownload is an agent the list has no download for on this kind of machine.
	ErrNoDownload = errors.New("the ACP list has no download of the agent for this kind of machine")
	// ErrNoProgram is a download without the program the list names, where it names it.
	ErrNoProgram = errors.New("the download has no program where the ACP list says")
)

// An install folder's layout: <root>/<id>/<version>-r<revision>/ holds RecordFile, LockFile and FilesDir, and
// <root>/<id>/current links to the one in use.
const (
	RecordFile = "anorak.json"
	LockFile   = "lock"
	FilesDir   = "files"
	current    = "current"
)

// Record is what an install folder holds besides its files: the pin it was installed from, for which kind of machine,
// the program to run, relative to the folder, and its files as installed.
type Record struct {
	Pin      agent.ACPAgent `json:"pin"`
	Platform string         `json:"platform"`
	Program  string         `json:"program"`
	Manifest Manifest       `json:"manifest"`
	Runtime  string         `json:"runtime,omitzero"` // the runtime of Anorak's it runs on, under the root's .runtimes
}

var revisionRe = regexp.MustCompile(`^[0-9A-Za-z.+-]+-r[0-9]+$`)

func revisionName(pin *agent.ACPAgent) string {
	return pin.Version + "-r" + strconv.FormatInt(pin.Revision, 10)
}

// Install downloads a binary pin's file for platform, checks it, unpacks it and writes its Record, all in a folder of
// its own under root/<id>, which it then makes the one in use; it answers the Record's sha256, which Open checks. A
// download that doesn't match is ErrMismatch, and no download for platform ErrNoDownload.
func Install(ctx context.Context, c *http.Client, root string, pin agent.ACPAgent, platform string, lim Limits) (string, error) {
	if err := pin.Validate(); err != nil {
		return "", err
	}
	if pin.Kind != agent.ACPBinary {
		return installPackageRecord(ctx, c, root, pin, platform, lim)
	}
	return installBinary(ctx, c, root, pin, platform, lim)
}

// InstallEngine installs an engine's agent.EnginePin under root/<engine> as Install does an agent from the list, as the
// revision after every one there, so one a launcher still holds stays until it lets go.
func InstallEngine(ctx context.Context, c *http.Client, root, engine, platform string, lim Limits) (string, error) {
	pin, ok := agent.EnginePin(engine)
	if !ok {
		return "", fmt.Errorf("%q has no pinned download", engine)
	}
	if _, ok := pin.Downloads[platform]; !ok {
		return "", ErrNoDownload
	}
	entries, err := os.ReadDir(filepath.Join(root, engine))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	for _, e := range entries {
		name := e.Name()
		if v, rev, ok := strings.CutLast(name, "-r"); ok && revisionRe.MatchString(name) && v == pin.Version {
			if n, err := strconv.ParseInt(rev, 10, 64); err == nil && n >= pin.Revision {
				pin.Revision = n + 1
			}
		}
	}
	return installBinary(ctx, c, root, pin, platform, lim)
}

// ReuseEngine is the install in use of an engine's agent.EnginePin under root, at any revision, as Reuse is a list
// agent's.
func ReuseEngine(root, engine, platform string) (digest string, ok bool) {
	dir, rec, digest, err := readCurrent(root, engine)
	if err != nil || rec.Pin.ID != engine || rec.Platform != platform || !agent.IsEnginePin(rec.Pin) {
		return "", false
	}
	if Verify(filepath.Join(dir, FilesDir), rec.Manifest) != nil {
		return "", false
	}
	return digest, true
}

func installBinary(ctx context.Context, c *http.Client, root string, pin agent.ACPAgent, platform string, lim Limits) (string, error) {
	d, ok := pin.Downloads[platform]
	if !ok {
		return "", ErrNoDownload
	}
	dir := filepath.Join(root, pin.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		return "", err
	}
	suffix := make([]byte, 8)
	if _, err := rand.Read(suffix); err != nil {
		return "", err
	}
	tmp := filepath.Join(dir, ".tmp-"+hex.EncodeToString(suffix))
	if err := os.Mkdir(tmp, 0o700); err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp) // gone once renamed
	download := filepath.Join(tmp, "download")
	if err := Download(ctx, c, d.URL, d.SHA256, download, lim.Download); err != nil {
		return "", err
	}
	files := filepath.Join(tmp, FilesDir)
	if err := os.Mkdir(files, 0o755); err != nil {
		return "", err
	}
	if err := Extract(download, files, d.Cmd, lim); err != nil {
		return "", err
	}
	if err := os.Remove(download); err != nil {
		return "", err
	}
	program := path.Join(FilesDir, path.Clean(strings.TrimPrefix(d.Cmd, "./")))
	if err := runnable(tmp, program); err != nil {
		return "", err
	}
	m, err := Build(files, lim.Files)
	if err != nil {
		return "", err
	}
	rec, err := json.Marshal(Record{Pin: pin, Platform: platform, Program: program, Manifest: m})
	if err != nil {
		return "", err
	}
	for name, b := range map[string][]byte{RecordFile: rec, LockFile: nil} {
		if err := os.WriteFile(filepath.Join(tmp, name), b, 0o644); err != nil {
			return "", err
		}
		if err := os.Chmod(filepath.Join(tmp, name), 0o644); err != nil {
			return "", err
		}
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return "", err
	}
	final := filepath.Join(dir, revisionName(&pin))
	if err := os.RemoveAll(final); err != nil { // an older try of the same revision, which nothing runs
		return "", err
	}
	if err := os.Rename(tmp, final); err != nil {
		return "", err
	}
	if err := makeCurrent(dir, revisionName(&pin)); err != nil {
		return "", err
	}
	sum := sha256.Sum256(rec)
	return hex.EncodeToString(sum[:]), nil
}

// makeCurrent points dir/current at the revision folder, at once.
func makeCurrent(dir, revision string) error {
	suffix := make([]byte, 8)
	if _, err := rand.Read(suffix); err != nil {
		return err
	}
	link := filepath.Join(dir, ".current-"+hex.EncodeToString(suffix))
	if err := os.Symlink(revision, link); err != nil {
		return err
	}
	if err := os.Rename(link, filepath.Join(dir, current)); err != nil {
		_ = os.Remove(link)
		return err
	}
	return nil
}

// installPackageRecord installs a package agent, writes its record and makes it the one in use.
func installPackageRecord(ctx context.Context, c *http.Client, root string, pin agent.ACPAgent, platform string, lim Limits) (string, error) {
	dir, program, runtime, release, err := installPackage(ctx, c, root, pin, platform, lim)
	if err != nil {
		if dir != "" {
			_ = os.RemoveAll(dir)
		}
		return "", err
	}
	digest, err := finishPackage(dir, pin, platform, program, runtime, lim)
	release()
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return digest, nil
}

func finishPackage(dir string, pin agent.ACPAgent, platform, program, runtime string, lim Limits) (string, error) {
	files := filepath.Join(dir, FilesDir)
	r, err := os.OpenRoot(files)
	if err != nil {
		return "", err
	}
	err = normalize(r)
	r.Close()
	if err != nil {
		return "", err
	}
	if err := runnable(dir, program); err != nil {
		return "", err
	}
	m, err := Build(files, lim.Files)
	if err != nil {
		return "", err
	}
	rec, err := json.Marshal(Record{Pin: pin, Platform: platform, Program: program, Manifest: m, Runtime: runtime})
	if err != nil {
		return "", err
	}
	if err := writeShared(filepath.Join(dir, RecordFile), rec); err != nil {
		return "", err
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		return "", err
	}
	if err := makeCurrent(filepath.Dir(dir), filepath.Base(dir)); err != nil {
		return "", err
	}
	sum := sha256.Sum256(rec)
	return hex.EncodeToString(sum[:]), nil
}

// runnable checks the program is an executable file inside the folder, through links that stay inside.
func runnable(dir, program string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	st, err := root.Stat(program)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrNoProgram, program, err)
	}
	if !st.Mode().IsRegular() || st.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("%w: %s isn't one", ErrNoProgram, program)
	}
	return nil
}

// Reuse is the folder in use for pin under root, and its Record's sha256, when it was installed from that same pin and
// its files are still as installed, as after a host's restart; ok is false otherwise.
func Reuse(root string, pin agent.ACPAgent, platform string) (digest string, ok bool) {
	dir, rec, digest, err := readCurrent(root, pin.ID)
	if err != nil || rec.Platform != platform || agent.ACPAgentsDigest([]agent.ACPAgent{rec.Pin}) != agent.ACPAgentsDigest([]agent.ACPAgent{pin}) {
		return "", false
	}
	if Verify(filepath.Join(dir, FilesDir), rec.Manifest) != nil {
		return "", false
	}
	return digest, true
}

func readCurrent(root, id string) (dir string, rec Record, digest string, err error) {
	if !agent.ValidACPID(id) {
		return "", rec, "", fmt.Errorf("%q isn't an agent's id", id)
	}
	target, err := os.Readlink(filepath.Join(root, id, current))
	if err != nil {
		return "", rec, "", err
	}
	if !revisionRe.MatchString(target) {
		return "", rec, "", fmt.Errorf("%s's install points at %q", id, target)
	}
	dir = filepath.Join(root, id, target)
	b, err := os.ReadFile(filepath.Join(dir, RecordFile))
	if err != nil {
		return "", rec, "", err
	}
	if err := json.Unmarshal(b, &rec); err != nil {
		return "", rec, "", err
	}
	sum := sha256.Sum256(b)
	return dir, rec, hex.EncodeToString(sum[:]), nil
}

// Opened is an install folder a launcher checked and holds, until Release, so it isn't removed while its program runs.
type Opened struct {
	Dir     string
	Record  Record
	Program string // absolute
	release func()
}

// Release lets the folder go.
func (o *Opened) Release() { o.release() }

// Open resolves the agent id's folder in use under root once, checks its Record is the one whose sha256 the runner
// holds, has check approve every folder and file on the way (for who may write them), holds the folder, and checks its
// files are exactly as installed: ErrChanged when they aren't.
func Open(root, id, digest string, check func(path string, info fs.FileInfo) error) (*Opened, error) {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return nil, errors.New("an install folder is an absolute, clean path")
	}
	dir, rec, got, err := readCurrent(root, id)
	if err != nil {
		return nil, err
	}
	if got != digest || rec.Pin.ID != id {
		return nil, fmt.Errorf("%w: %s's record isn't the one installed", ErrChanged, id)
	}
	for p := dir; ; p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("%s isn't a folder", p)
		}
		if err := check(p, info); err != nil {
			return nil, err
		}
		if p == filepath.Dir(p) {
			break
		}
	}
	for _, name := range []string{RecordFile, LockFile} {
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%s/%s isn't a file", dir, name)
		}
		if err := check(filepath.Join(dir, name), info); err != nil {
			return nil, err
		}
	}
	release, err := lockShared(filepath.Join(dir, LockFile))
	if err != nil {
		return nil, err
	}
	files := filepath.Join(dir, FilesDir)
	err = filepath.WalkDir(files, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return check(p, info)
	})
	if err == nil {
		err = Verify(files, rec.Manifest)
	}
	if err == nil && (!strings.HasPrefix(rec.Program, FilesDir+"/") || runnable(dir, rec.Program) != nil) {
		err = fmt.Errorf("%w: %s's program isn't in its files", ErrChanged, id)
	}
	if err != nil {
		release()
		return nil, err
	}
	return &Opened{Dir: dir, Record: rec, Program: filepath.Join(dir, filepath.FromSlash(rec.Program)), release: release}, nil
}

// Sweep removes the agent's install folders other than the one in use, each only once no launcher holds it, and all of
// them when gone is true, as after an admin removed it; what's still held stays for the next sweep.
func Sweep(root, id string, gone bool) error {
	if !agent.ValidACPID(id) {
		return fmt.Errorf("%q isn't an agent's id", id)
	}
	dir := filepath.Join(root, id)
	keep := ""
	if !gone {
		keep, _ = os.Readlink(filepath.Join(dir, current))
	} else if err := os.Remove(filepath.Join(dir, current)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		name := e.Name()
		switch {
		case name == current || name == keep:
		case revisionRe.MatchString(name) && e.IsDir():
			release, err := lockExclusive(filepath.Join(dir, name, LockFile))
			if errors.Is(err, fs.ErrNotExist) { // an install that was cut off before its record, which nothing runs
				errs = append(errs, os.RemoveAll(filepath.Join(dir, name)))
				continue
			}
			if err != nil {
				errs = append(errs, err)
				continue
			}
			errs = append(errs, os.RemoveAll(filepath.Join(dir, name)))
			release()
		case strings.HasPrefix(name, ".tmp-") || strings.HasPrefix(name, ".current-"):
			errs = append(errs, os.RemoveAll(filepath.Join(dir, name))) // left by an install that was cut off
		}
	}
	if gone {
		_ = os.Remove(dir) // fails while a held folder stays
	}
	return errors.Join(errs...)
}
