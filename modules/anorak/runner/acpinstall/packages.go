// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package acpinstall

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/process"
)

var (
	// ErrInstallScript is an npm package set with a package that runs a step of its own while it installs.
	ErrInstallScript = errors.New("installing it runs a step of its own, which can fetch anything")
	// ErrUnpinnable is a package set Anorak can't pin every file of: one from elsewhere than the registry, without a
	// checksum, or a PyPI package without a wheel, whose build would run its own code.
	ErrUnpinnable = errors.New("not every package it needs can be pinned to a checksum")
)

// The registries package agents come from; tests point them elsewhere.
var (
	NpmRegistry = "https://registry.npmjs.org/"
	PyPIIndex   = "https://pypi.org/simple"
)

// PythonVersion is the Python a PyPI agent runs on, which uv installs with its own checksums.
const PythonVersion = "3.12"

// packageTimeout bounds resolving or installing one agent's packages.
var packageTimeout = 10 * time.Minute

// Runtime is a program Anorak brings for package agents, Node.js for npm and uv for PyPI, pinned per kind of machine.
type Runtime struct {
	Name, Version string
	Files         map[string]RuntimeFile // by the ACP list's name for a kind of machine
}

// RuntimeFile is one kind of machine's download of a runtime, and the folder inside it that holds the runtime.
type RuntimeFile struct{ URL, SHA256, Dir string }

func nodeFile(arch, sum string) RuntimeFile {
	dir := "node-v26.15.0-" + arch
	return RuntimeFile{URL: "https://nodejs.org/dist/v26.15.0/" + dir + ".tar.gz", SHA256: sum, Dir: dir}
}

func uvFile(target, sum string) RuntimeFile {
	return RuntimeFile{URL: "https://github.com/astral-sh/uv/releases/download/0.13.13/uv-" + target + ".tar.gz", SHA256: sum, Dir: "uv-" + target}
}

// Node is Node.js 26.15.0 LTS, its checksums from the release's SHASUMS256.txt; there's no official musl build.
var Node = Runtime{Name: "node", Version: "26.15.0", Files: map[string]RuntimeFile{
	"linux-x86_64":   nodeFile("linux-x64", "a531f5c08156828506cb0db029ef0ed4c4411482a2961763bcb1408ff2dbc0c0"),
	"linux-aarch64":  nodeFile("linux-arm64", "7fee839b2ac4e5f1ed4cf56c2e484b317e9ca8e06b7829fa10ba465a98251e67"),
	"darwin-x86_64":  nodeFile("darwin-x64", "4cb7bb2d4757f21159359588d340a77df31c6055af4948e0891de910474f7f06"),
	"darwin-aarch64": nodeFile("darwin-arm64", "6de622de10ad1bd66a25d6d5d9cef09aafc9b9985a79e83dfa0d52f0c93be406"),
}}

// UV is uv 0.13.13, its checksums from the release's .sha256 files.
var UV = Runtime{Name: "uv", Version: "0.13.13", Files: map[string]RuntimeFile{
	"linux-x86_64":       uvFile("x86_64-unknown-linux-gnu", "f5721ccf97321af0b405ca7d615a830a332848e3dfb293bcd93e95c829ab37a9"),
	"linux-aarch64":      uvFile("aarch64-unknown-linux-gnu", "0fde2c32458c8679c6abfd391a99a3c313527d777859ac2331aa9882bff0aa9e"),
	"linux-x86_64-musl":  uvFile("x86_64-unknown-linux-musl", "926d1122d4033fc7ff0d710d65430d98fdb2fad1fd527ee7fb78ad244910a271"),
	"linux-aarch64-musl": uvFile("aarch64-unknown-linux-musl", "f6eab0649a3544e687ef5ecacac27130054fbbb53251f9bc97302bd10cd95fbe"),
	"darwin-x86_64":      uvFile("x86_64-apple-darwin", "3d03adbdd9f943190a6cc21042396d084f5389a2f2fdeea947616ed8f39d90f5"),
	"darwin-aarch64":     uvFile("aarch64-apple-darwin", "9e859ab62a9ad9a37ad8f33bb6982fd1529f1d6cd166355b77eb30fec703a5e5"),
}}

// runtimesDir holds the runtimes under an install root; no agent's id starts with a dot.
const runtimesDir = ".runtimes"

var runtimeMu sync.Mutex

type runtimeRecord struct {
	Name     string   `json:"name"`
	Version  string   `json:"version"`
	Platform string   `json:"platform"`
	Manifest Manifest `json:"manifest"`
}

func (rt Runtime) folder() string { return rt.Name + "-" + rt.Version }

// RuntimeFolder is a runtime's folder under an install root, by the name Record.Runtime gives it.
func RuntimeFolder(root, name string) (string, error) {
	if !regexp.MustCompile(`^[a-z]+-[0-9]+\.[0-9]+\.[0-9]+$`).MatchString(name) {
		return "", fmt.Errorf("%q isn't a runtime", name)
	}
	return filepath.Join(root, runtimesDir, name), nil
}

// EnsureRuntime installs the runtime for platform under root once, checked like an agent's download, and answers the
// folder its files are in, after checking they are still as installed.
func EnsureRuntime(ctx context.Context, c *http.Client, root string, rt Runtime, platform string, lim Limits) (string, error) {
	f, ok := rt.Files[platform]
	if !ok {
		return "", fmt.Errorf("%w: Anorak's %s has no build for it", ErrNoDownload, rt.Name)
	}
	runtimeMu.Lock() // one install of a runtime at a time
	defer runtimeMu.Unlock()
	dir := filepath.Join(root, runtimesDir, rt.folder())
	if b, err := os.ReadFile(filepath.Join(dir, RecordFile)); err == nil {
		var rec runtimeRecord
		if json.Unmarshal(b, &rec) == nil && rec.Platform == platform && Verify(filepath.Join(dir, FilesDir), rec.Manifest) == nil {
			return filepath.Join(dir, FilesDir, f.Dir), nil
		}
	}
	if err := mkdirShared(filepath.Join(root, runtimesDir)); err != nil {
		return "", err
	}
	if release, err := lockExclusive(filepath.Join(dir, LockFile)); err == nil { // a runtime that changed is downloaded afresh
		err = os.RemoveAll(dir)
		release()
		if err != nil {
			return "", err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("Anorak's %s changed while an agent runs on it: %w", rt.Name, err) // tried again later
	} else if err := os.RemoveAll(dir); err != nil {
		return "", err
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		return "", err
	}
	files := filepath.Join(dir, FilesDir)
	if err := os.Mkdir(files, 0o755); err != nil {
		return "", err
	}
	download := filepath.Join(dir, "download")
	if err := Download(ctx, c, f.URL, f.SHA256, download, lim.Download); err != nil {
		return "", err
	}
	defer os.Remove(download)
	if err := Extract(download, files, f.Dir, lim); err != nil {
		return "", err
	}
	m, err := Build(files, lim.Files)
	if err != nil {
		return "", err
	}
	rec, err := json.Marshal(runtimeRecord{Name: rt.Name, Version: rt.Version, Platform: platform, Manifest: m})
	if err != nil {
		return "", err
	}
	if err := writeShared(filepath.Join(dir, LockFile), nil); err != nil {
		return "", err
	}
	if err := writeShared(filepath.Join(dir, RecordFile), rec); err != nil { // last: a record says the runtime is whole
		return "", err
	}
	return filepath.Join(files, f.Dir), nil
}

// installed answers the folder this version's files are in under root, or "" when it isn't whole there.
func (rt Runtime) installed(root, platform string) string {
	f, ok := rt.Files[platform]
	dir := filepath.Join(root, runtimesDir, rt.folder())
	b, err := os.ReadFile(filepath.Join(dir, RecordFile))
	var rec runtimeRecord
	if !ok || err != nil || json.Unmarshal(b, &rec) != nil || rec.Platform != platform {
		return ""
	}
	files := filepath.Join(dir, FilesDir, f.Dir)
	if info, err := os.Stat(files); err != nil || !info.IsDir() {
		return ""
	}
	return files
}

// EnsureCurrentRuntime installs the runtime under root as EnsureRuntime does, for a program that isn't from the ACP list
// and so has a root of its own, and answers root/current, a link to the runtime's folder that stays as its version
// moves. A version that is whole there is left as it is, as its owner's npm adds to it. A version it replaced is removed
// once nothing holds it; one that can't be installed leaves current as it was.
func EnsureCurrentRuntime(ctx context.Context, c *http.Client, root string, rt Runtime, platform string, lim Limits) (string, error) {
	dir := rt.installed(root, platform)
	if dir == "" {
		var err error
		if dir, err = EnsureRuntime(ctx, c, root, rt, platform, lim); err != nil {
			return "", err
		}
	}
	target, err := filepath.Rel(root, dir)
	if err != nil {
		return "", err
	}
	link := filepath.Join(root, current)
	if have, _ := os.Readlink(link); have != target {
		if err := makeCurrent(root, target); err != nil {
			return "", err
		}
	}
	entries, err := os.ReadDir(filepath.Join(root, runtimesDir))
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		old, err := RuntimeFolder(root, e.Name())
		if err != nil || !e.IsDir() || e.Name() == rt.folder() || !strings.HasPrefix(e.Name(), rt.Name+"-") {
			continue
		}
		release, err := lockExclusive(filepath.Join(old, LockFile))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			continue // held: the next run removes it
		}
		_ = os.RemoveAll(old)
		if release != nil {
			release()
		}
	}
	return link, nil
}

// OpenRuntime checks a runtime an agent runs on, as Open checks the agent, holds it until the function it answers
// runs, and answers its bin folder.
func OpenRuntime(root, name string, check func(path string, info fs.FileInfo) error) (string, func(), error) {
	dir, err := RuntimeFolder(root, name)
	if err != nil {
		return "", nil, err
	}
	b, err := os.ReadFile(filepath.Join(dir, RecordFile))
	if err != nil {
		return "", nil, err
	}
	var rec runtimeRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		return "", nil, err
	}
	rt := map[string]Runtime{Node.folder(): Node, UV.folder(): UV}[name]
	f, ok := rt.Files[rec.Platform]
	if !ok {
		return "", nil, fmt.Errorf("%w: %s isn't one Anorak brings", ErrChanged, name)
	}
	for _, p := range []string{dir, filepath.Join(dir, RecordFile)} {
		info, err := os.Lstat(p)
		if err != nil {
			return "", nil, err
		}
		if err := check(p, info); err != nil {
			return "", nil, err
		}
	}
	release, err := lockShared(filepath.Join(dir, LockFile))
	if err != nil {
		return "", nil, err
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
	if err != nil {
		release()
		return "", nil, err
	}
	return filepath.Join(files, f.Dir, "bin"), release, nil
}

func mkdirShared(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.Chmod(dir, 0o755)
}

func writeShared(p string, b []byte) error {
	if err := os.WriteFile(p, b, 0o644); err != nil {
		return err
	}
	return os.Chmod(p, 0o644)
}

// packageTool runs a runtime's program in dir with an environment of its own, nothing of the host's: a fresh home and
// cache in scratch, and no config files, so nothing on the host can point it elsewhere.
func packageTool(ctx context.Context, scratch, dir, extraPath string, env []string, program string, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, packageTimeout)
	defer cancel()
	userrc, globalrc := filepath.Join(scratch, "npmrc-user"), filepath.Join(scratch, "npmrc-global") // npm refuses one file as both
	for _, rc := range []string{userrc, globalrc} {
		if err := os.WriteFile(rc, nil, 0o600); err != nil {
			return err
		}
	}
	cmd := process.CommandContext(ctx, program, args...)
	cmd.Dir = dir
	cmd.Env = append([]string{
		"HOME=" + scratch, "PATH=" + extraPath + ":/usr/bin:/bin", "TMPDIR=" + scratch, "LANG=C.UTF-8",
		"NPM_CONFIG_USERCONFIG=" + userrc, "NPM_CONFIG_GLOBALCONFIG=" + globalrc, "NPM_CONFIG_CACHE=" + filepath.Join(scratch, "npm-cache"),
		"NPM_CONFIG_UPDATE_NOTIFIER=false", "UV_NO_CONFIG=1", "UV_CACHE_DIR=" + filepath.Join(scratch, "uv-cache"),
	}, env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %w: %s", path.Base(program), args[0], err, strings.TrimSpace(tail(string(out), 2000)))
	}
	return nil
}

func tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

func newScratch(dir string) (string, func(), error) {
	suffix := make([]byte, 8)
	if _, err := rand.Read(suffix); err != nil {
		return "", nil, err
	}
	scratch := filepath.Join(dir, ".tmp-"+hex.EncodeToString(suffix))
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		return "", nil, err
	}
	return scratch, func() { _ = os.RemoveAll(scratch) }, nil
}

func npmManifest(pkg *agent.ACPPackage) ([]byte, error) {
	return json.Marshal(map[string]any{"name": "anorak-acp-agent", "private": true, "dependencies": map[string]string{pkg.Name: pkg.Version}})
}

// Resolve works out the whole set of packages a package agent needs, each with its checksum, with Anorak's runtime for
// it: npm's lock file, or uv's hashed requirements. It answers that set, the program the agent's package installs and
// how many other packages it pulls in; a set Anorak can't pin, or npm packages with an install step, fail it.
func Resolve(ctx context.Context, c *http.Client, root string, pin agent.ACPAgent, platform string, lim Limits) (lock, bin string, others int, err error) {
	if pin.Package == nil {
		return "", "", 0, errors.New("only a package agent has packages to resolve")
	}
	rt := map[string]Runtime{agent.ACPNpm: Node, agent.ACPPyPI: UV}[pin.Kind]
	rtDir, err := EnsureRuntime(ctx, c, root, rt, platform, lim)
	if err != nil {
		return "", "", 0, err
	}
	scratch, done, err := newScratch(filepath.Join(root, pin.ID))
	if err != nil {
		return "", "", 0, err
	}
	defer done()
	if pin.Kind == agent.ACPNpm {
		manifest, err := npmManifest(pin.Package)
		if err != nil {
			return "", "", 0, err
		}
		if err := os.WriteFile(filepath.Join(scratch, "package.json"), manifest, 0o600); err != nil {
			return "", "", 0, err
		}
		if err := packageTool(ctx, scratch, scratch, filepath.Join(rtDir, "bin"), nil, filepath.Join(rtDir, "bin", "npm"),
			"install", "--package-lock-only", "--ignore-scripts", "--omit=dev", "--no-audit", "--no-fund", "--registry="+NpmRegistry); err != nil {
			return "", "", 0, err
		}
		b, err := os.ReadFile(filepath.Join(scratch, "package-lock.json"))
		if err != nil {
			return "", "", 0, err
		}
		bin, others, err := CheckNpmLock(b, pin.Package.Name)
		return string(b), bin, others, err
	}
	in := filepath.Join(scratch, "in.txt")
	if err := os.WriteFile(in, []byte(pin.Package.Name+"=="+pin.Package.Version+"\n"), 0o600); err != nil {
		return "", "", 0, err
	}
	out := filepath.Join(scratch, "requirements.txt")
	if err := packageTool(ctx, scratch, scratch, rtDir, nil, filepath.Join(rtDir, "uv"), "pip", "compile", in, "-o", out,
		"--generate-hashes", "--only-binary", ":all:", "--universal", "--python-version", PythonVersion, "--index-url", PyPIIndex, "--no-header", "--quiet"); err != nil {
		return "", "", 0, fmt.Errorf("%w: %w", ErrUnpinnable, err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		return "", "", 0, err
	}
	others, err = CheckRequirements(string(b), pin.Package.Name)
	return string(b), pyPIName(pin.Package.Name), others, err
}

// CheckNpmLock checks an npm lock file pins every package to the registry with its sha512 and none the agent needs runs
// an install step (Anorak never runs one, and an optional package does without it), and answers the root package's program and how many other packages it pulls in.
func CheckNpmLock(b []byte, name string) (string, int, error) {
	var lock struct {
		LockfileVersion int `json:"lockfileVersion"`
		Packages        map[string]struct {
			Resolved         string     `json:"resolved"`
			Integrity        string     `json:"integrity"`
			HasInstallScript bool       `json:"hasInstallScript"`
			Optional         bool       `json:"optional"`
			Link             bool       `json:"link"`
			Bin              json.Value `json:"bin"`
			Dev              bool       `json:"dev"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(b, &lock); err != nil || lock.LockfileVersion < 2 {
		return "", 0, fmt.Errorf("%w: the lock file isn't one Anorak reads", ErrUnpinnable)
	}
	others := 0
	for key, p := range lock.Packages {
		if key == "" || p.Dev {
			continue
		}
		if p.Link || !strings.HasPrefix(p.Resolved, NpmRegistry) || !strings.HasPrefix(p.Integrity, "sha512-") {
			return "", 0, fmt.Errorf("%w: %s", ErrUnpinnable, strings.TrimPrefix(key, "node_modules/"))
		}
		if p.HasInstallScript && !p.Optional { // an optional one installs without its step, which Anorak never runs
			return "", 0, fmt.Errorf("%w: %s", ErrInstallScript, strings.TrimPrefix(key, "node_modules/"))
		}
		if key != "node_modules/"+name {
			others++
		}
	}
	root, ok := lock.Packages["node_modules/"+name]
	if !ok {
		return "", 0, fmt.Errorf("%w: the lock file doesn't hold %s", ErrUnpinnable, name)
	}
	var bins map[string]string
	var one string
	if json.Unmarshal(root.Bin, &one) == nil && one != "" {
		bins = map[string]string{path.Base(name): one}
	} else if err := json.Unmarshal(root.Bin, &bins); err != nil || len(bins) == 0 {
		return "", 0, fmt.Errorf("%s installs no program", name)
	}
	keys := slices.Sorted(maps.Keys(bins))
	bin := keys[0]
	if _, ok := bins[path.Base(name)]; ok || len(keys) > 1 {
		bin = path.Base(name) // npx runs the program named like the package when there are several
	}
	if _, ok := bins[bin]; !ok || !regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`).MatchString(bin) {
		return "", 0, fmt.Errorf("%s installs several programs and none named like it", name)
	}
	return bin, others, nil
}

var requirementRe = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]*)(\[[^\]]*\])?==([^\s;\\]+)`)

// CheckRequirements checks uv's requirements pin every package to a version with at least one sha256, and answers how
// many other packages the root pulls in.
func CheckRequirements(text, name string) (int, error) {
	var pkgs []string
	hashed := map[string]bool{}
	current := ""
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case line == "" || strings.HasPrefix(line, "#"):
		case strings.HasPrefix(line, "--hash=sha256:"):
			if current == "" {
				return 0, fmt.Errorf("%w: a hash before any package", ErrUnpinnable)
			}
			hashed[current] = true
		case strings.HasPrefix(line, "-"):
			return 0, fmt.Errorf("%w: %s", ErrUnpinnable, line)
		default:
			m := requirementRe.FindStringSubmatch(line)
			if m == nil {
				return 0, fmt.Errorf("%w: %s", ErrUnpinnable, line)
			}
			current = pyPIName(m[1])
			pkgs = append(pkgs, current)
			if strings.Contains(line, "--hash=sha256:") {
				hashed[current] = true
			}
		}
	}
	if err := sc.Err(); err != nil {
		return 0, err
	}
	if !slices.Contains(pkgs, pyPIName(name)) {
		return 0, fmt.Errorf("%w: the requirements don't hold %s", ErrUnpinnable, name)
	}
	for _, p := range pkgs {
		if !hashed[p] {
			return 0, fmt.Errorf("%w: %s has no checksum", ErrUnpinnable, p)
		}
	}
	return len(pkgs) - 1, nil
}

// pyPIName is a PyPI name in its normal form, which is also the program uvx runs.
func pyPIName(name string) string {
	return strings.ToLower(regexp.MustCompile(`[-_.]+`).ReplaceAllString(name, "-"))
}

// installPackage installs a package agent's pinned set with Anorak's runtime, in its revision folder itself, as the
// programs it installs name their own paths; it's in use only once current points at it.
func installPackage(ctx context.Context, c *http.Client, root string, pin agent.ACPAgent, platform string, lim Limits) (dir, program, runtime string, release func(), err error) {
	rt := map[string]Runtime{agent.ACPNpm: Node, agent.ACPPyPI: UV}[pin.Kind]
	rtDir, err := EnsureRuntime(ctx, c, root, rt, platform, lim)
	if err != nil {
		return "", "", "", nil, err
	}
	parent := filepath.Join(root, pin.ID)
	if err := mkdirShared(parent); err != nil {
		return "", "", "", nil, err
	}
	build := make([]byte, 4)
	if _, err := rand.Read(build); err != nil {
		return "", "", "", nil, err
	}
	// a folder of its own for each build, so one a launcher holds is never touched; current moves once it's whole
	dir = filepath.Join(parent, pin.Version+"-b"+hex.EncodeToString(build)+"-r"+strconv.FormatInt(pin.Revision, 10))
	files := filepath.Join(dir, FilesDir)
	if err := os.MkdirAll(files, 0o755); err != nil {
		return "", "", "", nil, err
	}
	if err := writeShared(filepath.Join(dir, LockFile), nil); err != nil { // held while it builds, so no sweep takes it
		return dir, "", "", nil, err
	}
	if release, err = lockShared(filepath.Join(dir, LockFile)); err != nil {
		return dir, "", "", nil, err
	}
	defer func() {
		if err != nil {
			release()
			release = nil
		}
	}()
	scratch, done, err := newScratch(parent)
	if err != nil {
		return dir, "", "", nil, err
	}
	defer done()
	if pin.Kind == agent.ACPNpm {
		manifest, err := npmManifest(pin.Package)
		if err != nil {
			return dir, "", "", nil, err
		}
		for name, b := range map[string][]byte{"package.json": manifest, "package-lock.json": []byte(pin.Package.Lock)} {
			if err := os.WriteFile(filepath.Join(files, name), b, 0o644); err != nil {
				return dir, "", "", nil, err
			}
		}
		if err := packageTool(ctx, scratch, files, filepath.Join(rtDir, "bin"), nil, filepath.Join(rtDir, "bin", "npm"),
			"ci", "--ignore-scripts", "--omit=dev", "--no-audit", "--no-fund", "--registry="+NpmRegistry); err != nil {
			return dir, "", "", nil, err
		}
		return dir, path.Join(FilesDir, "node_modules", ".bin", pin.Package.Bin), rt.folder(), release, nil
	}
	reqs := filepath.Join(scratch, "requirements.txt")
	if err := os.WriteFile(reqs, []byte(pin.Package.Lock), 0o600); err != nil {
		return dir, "", "", nil, err
	}
	env := []string{"UV_PYTHON_INSTALL_DIR=" + filepath.Join(files, "python"), "UV_PYTHON_PREFERENCE=only-managed"}
	if err := packageTool(ctx, scratch, files, rtDir, env, filepath.Join(rtDir, "uv"), "venv", "--python", PythonVersion, filepath.Join(files, "venv")); err != nil {
		return dir, "", "", nil, err
	}
	if err := packageTool(ctx, scratch, files, rtDir, env, filepath.Join(rtDir, "uv"), "pip", "install", "--python", filepath.Join(files, "venv"),
		"--require-hashes", "--only-binary", ":all:", "--no-deps", "--index-url", PyPIIndex, "-r", reqs); err != nil {
		return dir, "", "", nil, err
	}
	return dir, path.Join(FilesDir, "venv", "bin", pin.Package.Bin), "", release, nil
}
