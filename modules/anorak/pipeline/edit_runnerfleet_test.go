// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEditFleetCounts(t *testing.T) {
	src := []byte("# how many\ngo: 2 # main pool\ndeploy: 1\n")
	for _, c := range []struct {
		name string
		edit func() ([]byte, error)
		want string
	}{
		{"set keeps the comment", func() ([]byte, error) { return SetFleetCount(src, "go", 5) }, "# how many\ngo: 5 # main pool\ndeploy: 1\n"},
		{"a new one goes last", func() ([]byte, error) { return SetFleetCount(src, "maven", 2) }, "# how many\ngo: 2 # main pool\ndeploy: 1\nmaven: 2\n"},
		{"remove", func() ([]byte, error) { return RemoveFleetCount(src, "deploy") }, "# how many\ngo: 2 # main pool\n"},
		{"remove a missing one", func() ([]byte, error) { return RemoveFleetCount(src, "python") }, string(src)},
		{"remove the only one", func() ([]byte, error) { return RemoveFleetCount([]byte("go: 2\n"), "go") }, ""},
		{"into an empty file", func() ([]byte, error) { return SetFleetCount(nil, "go", 3) }, "go: 3\n"},
		{"after a file's comments", func() ([]byte, error) { return SetFleetCount([]byte("# the fleet"), "go", 3) }, "# the fleet\ngo: 3\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := c.edit()
			require.NoError(t, err)
			assert.Equal(t, c.want, string(got))
		})
	}
	_, err := SetFleetCount([]byte("go: &n 2\ndeploy: *n\n"), "go", 3)
	var editErr *EditError
	require.ErrorAs(t, err, &editErr, "an anchored count would change its alias too")
}

func TestEditRunnerTemplate(t *testing.T) {
	src := []byte("# go runners\nlabels: [go]\nimage:\n  from: golang:1.27\nresources: { cpu: 2, memory: 3G }\nlifetime: per-job\n")
	flow := []byte("labels: [deploy]\nimage: { from: alpine:3.22 }\n")
	jobs := []byte("labels: [deploy]\nimage: { from: alpine:3.22 }\nrepos: [tj/homelab]\ntakes-jobs-from:\n  events: [push]\n")
	for _, c := range []struct {
		name string
		edit func() ([]byte, error)
		want string
	}{
		{
			"a flow list", func() ([]byte, error) { return SetRunnerTemplateList(src, "labels", []string{"go", "golang", " "}) },
			"# go runners\nlabels: [go, golang]\nimage:\n  from: golang:1.27\nresources: { cpu: 2, memory: 3G }\nlifetime: per-job\n",
		},
		{
			"a list in a block mapping", func() ([]byte, error) { return SetRunnerTemplateList(src, "image.packages", []string{"git"}) },
			"# go runners\nlabels: [go]\nimage:\n  from: golang:1.27\n  packages: [git]\nresources: { cpu: 2, memory: 3G }\nlifetime: per-job\n",
		},
		{
			"a decimal cpu in a flow mapping", func() ([]byte, error) { return SetRunnerTemplateField(src, "resources.cpu", "1.5") },
			"# go runners\nlabels: [go]\nimage:\n  from: golang:1.27\nresources: { cpu: 1.5, memory: 3G }\nlifetime: per-job\n",
		},
		{
			"memory in a flow mapping", func() ([]byte, error) { return SetRunnerTemplateField(src, "resources.memory", "4G") },
			"# go runners\nlabels: [go]\nimage:\n  from: golang:1.27\nresources: { cpu: 2, memory: 4G }\nlifetime: per-job\n",
		},
		{
			"remove the first of a flow mapping", func() ([]byte, error) { return RemoveRunnerTemplateField(src, "resources.cpu") },
			"# go runners\nlabels: [go]\nimage:\n  from: golang:1.27\nresources: { memory: 3G }\nlifetime: per-job\n",
		},
		{
			"remove the last of a flow mapping", func() ([]byte, error) { return RemoveRunnerTemplateField(src, "resources.memory") },
			"# go runners\nlabels: [go]\nimage:\n  from: golang:1.27\nresources: { cpu: 2 }\nlifetime: per-job\n",
		},
		{
			"the only key takes its parent along", func() ([]byte, error) { return RemoveRunnerTemplateField(src, "image.from") },
			"# go runners\nlabels: [go]\nresources: { cpu: 2, memory: 3G }\nlifetime: per-job\n",
		},
		{
			"a scalar", func() ([]byte, error) { return SetRunnerTemplateField(src, "lifetime", "long-lived") },
			"# go runners\nlabels: [go]\nimage:\n  from: golang:1.27\nresources: { cpu: 2, memory: 3G }\nlifetime: long-lived\n",
		},
		{
			"empty removes", func() ([]byte, error) { return SetRunnerTemplateField(src, "lifetime", "") },
			"# go runners\nlabels: [go]\nimage:\n  from: golang:1.27\nresources: { cpu: 2, memory: 3G }\n",
		},
		{
			"a key added to a flow mapping", func() ([]byte, error) { return SetRunnerTemplateList(flow, "image.packages", []string{"git", "rsync"}) },
			"labels: [deploy]\nimage: { from: alpine:3.22, packages: [git, rsync] }\n",
		},
		{
			"a key added before a later one", func() ([]byte, error) {
				return SetRunnerTemplateField([]byte("image: {packages: [git]}\n"), "image.from", "alpine:3.22")
			},
			"image: {from: alpine:3.22, packages: [git]}\n",
		},
		{
			"a new top key in order", func() ([]byte, error) { return SetRunnerTemplateList(src, "repos", []string{"tj/homelab"}) },
			"# go runners\nlabels: [go]\nimage:\n  from: golang:1.27\nresources: { cpu: 2, memory: 3G }\nlifetime: per-job\nrepos: [tj/homelab]\n",
		},
		{
			"a new parent", func() ([]byte, error) {
				return SetRunnerTemplateList(flow, "takes-jobs-from.refs", []string{"refs/heads/main"})
			},
			"labels: [deploy]\nimage: { from: alpine:3.22 }\ntakes-jobs-from:\n  refs: [refs/heads/main]\n",
		},
		{
			"an emptied list takes its emptied parent along", func() ([]byte, error) { return SetRunnerTemplateList(jobs, "takes-jobs-from.events", nil) },
			"labels: [deploy]\nimage: { from: alpine:3.22 }\nrepos: [tj/homelab]\n",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := c.edit()
			require.NoError(t, err)
			assert.Equal(t, c.want, string(got))
		})
	}

	var editErr *EditError
	_, err := SetRunnerTemplateField([]byte("image: &img\n  from: golang:1.27\nlabels: [go]\n"), "image.from", "golang:1.28")
	require.ErrorAs(t, err, &editErr, "an anchor")
	_, err = SetRunnerTemplateField([]byte("labels: [go]\nresources:\n  cpu: |\n    2\n"), "resources.cpu", "1.5")
	require.ErrorAs(t, err, &editErr, "a block scalar")
	_, err = SetRunnerTemplateField(src, "resources.cpu", "two")
	require.EqualError(t, err, "two isn't a number of CPUs like 2 or 0.5")
	_, err = SetRunnerTemplateField(src, "cache", "/root")
	require.EqualError(t, err, "cache isn't a field the form sets")
}

func TestNewRunnerTemplate(t *testing.T) {
	got, err := NewRunnerTemplate(RunnerTemplateFields{
		Labels: []string{"go"}, From: "golang:1.27", Packages: []string{"git"}, CPU: "1.5", Memory: "3G", Lifetime: "per-job",
		Repos: []string{"tj/homelab"}, Events: []string{"push"}, Secrets: []string{"DEPLOY_KEY"},
	})
	require.NoError(t, err)
	assert.Equal(t, "labels: [go]\nimage:\n  from: golang:1.27\n  packages: [git]\nresources:\n  cpu: 1.5\n  memory: 3G\nlifetime: per-job\n"+
		"repos: [tj/homelab]\ntakes-jobs-from:\n  events: [push]\nsecrets: [DEPLOY_KEY]\n", string(got))
	got, err = NewRunnerTemplate(RunnerTemplateFields{Labels: []string{"custom"}, From: "ignored", Containerfile: "Containerfile"})
	require.NoError(t, err)
	assert.Equal(t, "labels: [custom]\nimage:\n  containerfile: Containerfile\n", string(got))
}
