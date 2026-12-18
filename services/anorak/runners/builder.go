// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runners

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gitea.dev/modules/process"
)

// BuilderImage builds the fleet's images: buildah, which runs in a rootless container with /dev/fuse and no privileges
// (the spike on issue 533)
const BuilderImage = "quay.io/buildah/stable:v1.46.1@sha256:c3d8e60abb6f380a8b15ef533f6a90a379458502c17b84c385ac12c551da32ad"

const builderPrefix = "anorak-builder-"

// BuildTimeout bounds one image build, its base and package downloads included
var BuildTimeout = time.Hour

// maxLog is how much of a builder's output is kept: its end, where a failure is
const maxLog = 64 * 1024

// Stream runs a long command of the account's, with input; builds and image loads use it. Tests swap it.
var Stream Streamer = execStream{}

type Streamer interface {
	Run(ctx context.Context, env []string, stdin io.Reader, timeout time.Duration, name string, args ...string) (string, error)
}

type execStream struct{}

func (execStream) Run(ctx context.Context, env []string, stdin io.Reader, timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, waitFor(ctx, timeout))
	defer cancel()
	cmd := process.CommandContext(ctx, name, args...)
	cmd.Env, cmd.Dir, cmd.Stdin = env, "/", stdin
	out := &tail{}
	cmd.Stdout, cmd.Stderr = out, out
	err := cmd.Run()
	return strings.TrimSpace(out.String()), err
}

// tail keeps the last maxLog bytes written to it
type tail struct{ b []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > 2*maxLog {
		t.b = append(t.b[:0], t.b[len(t.b)-maxLog:]...)
	}
	return len(p), nil
}

func (t *tail) String() string {
	if len(t.b) > maxLog {
		return string(t.b[len(t.b)-maxLog:])
	}
	return string(t.b)
}

// builderScript gives buildah an empty auth file of its own, so nothing in the builder image logs it in either
const builderScript = `set -e; printf '{}' > /tmp/auth.json; export REGISTRY_AUTH_FILE=/tmp/auth.json; ` +
	`buildah build --isolation chroot --layers=false --pull=always -f /recipe/Containerfile -t localhost/anorak-fleet /ctx; ` +
	`buildah push --quiet localhost/anorak-fleet oci-archive:/out/image.tar`

// Build builds one image in a fresh builder container under the account, which is removed after: the template's
// context folder read-only, the rendered Containerfile read-only, and out, where the image lands as out/image.tar, an
// OCI archive. The container has network for packages, but no environment, secrets or other mounts, and Podman itself
// runs with an empty auth file, so no registry login of the account's is used either. The log is the builder's output.
func Build(ctx context.Context, contextDir, containerfile, out string) (string, error) {
	acc, err := CurrentAccount()
	if err != nil {
		return "", err
	}
	auth := filepath.Join(filepath.Dir(out), "auth.json") // beside out, which the builder sees, not in it
	if err := os.WriteFile(auth, []byte("{}"), 0o600); err != nil {
		return "", err
	}
	defer os.Remove(auth)
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	name := builderPrefix + hex.EncodeToString(b)
	env := append(acc.env(), "REGISTRY_AUTH_FILE="+auth)
	log, err := Stream.Run(ctx, env, nil, BuildTimeout, "podman", "run", "--rm", "--name", name, "--pull", "missing",
		"--env-host=false", "--http-proxy=false", "--security-opt", "label=disable", "--device", "/dev/fuse", "--pids-limit", "4096",
		"-v", contextDir+":/ctx:ro", "-v", containerfile+":/recipe/Containerfile:ro", "-v", out+":/out",
		BuilderImage, "sh", "-c", builderScript)
	if err != nil {
		// a timeout or a stopped server leaves the container behind; RemoveBuilders at the next start catches the rest
		if _, rerr := acc.run(context.WithoutCancel(ctx), "podman", "rm", "--force", "--ignore", name); rerr != nil {
			log += "\n" + rerr.Error()
		}
		return log, fmt.Errorf("the build failed: %w", err)
	}
	return log, nil
}

// RemoveBuilders removes builder containers a stop or crash left, at start before any build
func RemoveBuilders(ctx context.Context) error {
	acc, err := CurrentAccount()
	if err != nil {
		return err
	}
	out, err := acc.run(ctx, "podman", "ps", "--all", "--filter", "name=^"+builderPrefix, "--format", "{{.Names}}")
	if err != nil {
		return err
	}
	for name := range strings.FieldsSeq(out) {
		if !strings.HasPrefix(name, builderPrefix) {
			continue
		}
		if _, err := acc.run(ctx, "podman", "rm", "--force", "--ignore", name); err != nil {
			return err
		}
	}
	return nil
}

// LoadImage loads an image into a fleet runner's own Docker from archive, an OCI archive, unless it's there already
// by ref. The runner's Docker keeps images by digest (its containerd store), so ref is name@sha256:….
func LoadImage(ctx context.Context, key, ref string, archive func(w io.Writer) error) error {
	acc, err := CurrentAccount()
	if err != nil {
		return err
	}
	inspect := func() error {
		_, err := Stream.Run(ctx, acc.env(), nil, time.Minute, "podman", "exec", key, "docker", "image", "inspect", "--format", "{{.Id}}", ref)
		return err
	}
	if inspect() == nil {
		return nil
	}
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(archive(pw)) }()
	out, err := Stream.Run(ctx, acc.env(), pr, BuildTimeout, "podman", "exec", "-i", key, "docker", "load")
	pr.CloseWithError(io.ErrClosedPipe) // a load that ended early mustn't leave the writer blocked
	if err != nil {
		return fmt.Errorf("docker load: %w: %s", err, lastLine(out))
	}
	if err := inspect(); err != nil {
		return fmt.Errorf("%s isn't in the runner after the load: %s", ref, lastLine(out))
	}
	return nil
}

// DockerUp reports whether a fleet runner's own Docker answers
func DockerUp(ctx context.Context, key string) bool {
	acc, err := CurrentAccount()
	if err != nil {
		return false
	}
	_, err = Stream.Run(ctx, acc.env(), nil, 30*time.Second, "podman", "exec", key, "docker", "info", "--format", "{{.ID}}")
	return err == nil
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return s[i+1:]
	}
	return s
}
