// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	actions_model "gitea.dev/models/actions"

	"github.com/stretchr/testify/assert"
)

func TestJobOptionsRefusal(t *testing.T) {
	refusal := func(job string) string {
		return JobOptionsRefusal(&actions_model.ActionRunJob{WorkflowPayload: []byte("on: push\njobs:\n  j:\n    runs-on: x\n" + job + "    steps:\n      - run: echo hi\n")})
	}
	options := func(o string) string {
		return refusal("    container:\n      image: alpine\n      options: " + o + "\n")
	}
	for o, want := range map[string]string{
		"--init":                              "",
		"-it -uroot -e A=b --cpus=2":          "",
		"-u=1000 --hostname --cap-add=ALL":    "", // the next argument is --hostname's value, as pflag reads it
		"-t=true --cap-add=SYS_PTRACE":        "--cap-add",
		"--pid=host":                          "--pid",
		"--init --pid host":                   "--pid",
		"--privileged":                        "--privileged",
		"--security-opt seccomp=unconfined":   "--security-opt",
		"-v /data:/x":                         "-v",
		"-itv /:/x":                           "-v",
		"--env-file /data/.runner":            "--env-file",
		"--volumes-from runner":               "--volumes-from",
		"--e A":                               "--e",
		"-- sh":                               `"--"`,
		"alpine":                              `"alpine"`,
		"'--health-cmd \"redis-cli ping\"'":   "",
		`"--cpus ${{ matrix.cpus }}"`:         "an expression",
		`"--health-cmd 'unbalanced"`:          unreadable,
		"[--init]":                            unreadable,
		"--health-start-interval 1s --init":   "--health-start-interval",
		"--tmpfs /tmp:size=64m --shm-size 1g": "",
	} {
		assert.Equal(t, want, options(o), o)
	}

	assert.Empty(t, refusal(""), "no container")
	assert.Empty(t, refusal("    container: node:${{ matrix.node }}\n"), "a string is only the image")
	assert.Empty(t, refusal("    services:\n      db:\n        image: postgres\n        options: --health-cmd pg_isready --health-interval 10s --health-retries 5\n"))
	assert.Equal(t, "--cap-add", refusal("    services:\n      db:\n        image: postgres\n      redis:\n        image: redis\n        options: --cap-add=ALL\n"))
	assert.Equal(t, "--pid", refusal("    env:\n      O: &o --pid=host\n    container:\n      image: alpine\n      options: *o\n"), "an alias is read as act_runner reads it")
	assert.NotEmpty(t, refusal("    container:\n      <<: {image: alpine, options: --cap-add=ALL}\n"), "a merge key")
	assert.NotEmpty(t, refusal("    container:\n      image: alpine\n      options: --init\n      options: --cap-add=ALL\n"), "a key twice")
	assert.Equal(t, unreadable, refusal("    services: ${{ fromJSON(vars.S) }}\n"))
	assert.Equal(t, unreadable, JobOptionsRefusal(&actions_model.ActionRunJob{WorkflowPayload: []byte("jobs: [")}))
}

func TestIsRunnerContainer(t *testing.T) {
	assert.True(t, IsRunnerContainer(&actions_model.ActionRunner{Name: "anorak-container-0123456789ab"}))
	assert.False(t, IsRunnerContainer(&actions_model.ActionRunner{Name: "anorak-container-0123456789ab", RepoID: 1}), "a repo's runner isn't one")
	assert.False(t, IsRunnerContainer(&actions_model.ActionRunner{Name: "anorak-container-laptop"}))
}
