// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runnerfleet

import (
	"slices"
	"strings"
	"testing"

	"gitea.dev/modules/anorak/pipeline"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const goTemplate = `labels: [go]
image:
  from: golang:1.27
  packages: [make, git]
  run: [go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.6.0]
resources: { cpu: 2, memory: 3G }
lifetime: per-job
`

const deployTemplate = `labels: [deploy]
image: { from: alpine:3.22, packages: [openssh-client, rsync] }
lifetime: long-lived
repos: [tj/homelab]                       # only these repos' jobs
takes-jobs-from:
  refs: [refs/heads/main]
  events: [push, workflow_dispatch]
secrets: [DEPLOY_SSH_KEY]
`

func TestParseTemplate(t *testing.T) {
	tpl, errs := ParseTemplate("go", []byte(goTemplate))
	require.Nil(t, errs)
	assert.Equal(t, &Template{
		Name:   "go",
		Labels: []string{"go"},
		Image: Image{
			From:     "golang:1.27",
			Packages: []string{"make", "git"},
			Run:      []string{"go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.6.0"},
		},
		CPU: 2, Memory: 3 * 1024 * 1024 * 1024, Lifetime: PerJob,
	}, tpl)
	assert.False(t, tpl.Restricted())

	tpl, errs = ParseTemplate("deploy", []byte(deployTemplate))
	require.Nil(t, errs)
	assert.Equal(t, &Template{
		Name:     "deploy",
		Labels:   []string{"deploy"},
		Image:    Image{From: "alpine:3.22", Packages: []string{"openssh-client", "rsync"}},
		CPU:      DefaultCPU,
		Memory:   DefaultMemory,
		Lifetime: LongLived,
		Repos:    []string{"tj/homelab"},
		JobsFrom: &JobsFrom{Refs: []string{"refs/heads/main"}, Events: []string{"push", "workflow_dispatch"}},
		Secrets:  []string{"DEPLOY_SSH_KEY"},
	}, tpl)
	assert.True(t, tpl.Restricted())

	tpl, errs = ParseTemplate("min", []byte("labels: [Linux-Go]\nimage: {from: alpine:3.22}\nresources: {cpu: 0.5, memory: 512M}\nrepos: [Tj/HomeLab]\nsecrets: []\n"))
	require.Nil(t, errs)
	assert.Equal(t, []string{"linux-go"}, tpl.Labels, "labels are lowercased")
	assert.InDelta(t, 0.5, tpl.CPU, 0)
	assert.EqualValues(t, 512*1024*1024, tpl.Memory)
	assert.Equal(t, []string{"tj/homelab"}, tpl.Repos)
	assert.NotNil(t, tpl.Secrets, "an empty list is no secrets, said explicitly")
	assert.Nil(t, tpl.JobsFrom)

	tpl, errs = ParseTemplate("cached", []byte("labels: [x]\nimage: {from: alpine}\nrepos: [a/b]\ncache: [/root/.cache/go-build, /root/go/pkg/mod, /opt/hostedtoolcache2]\n"))
	require.Nil(t, errs)
	assert.Equal(t, []string{"/root/.cache/go-build", "/root/go/pkg/mod", "/opt/hostedtoolcache2"}, tpl.Cache, "a path beside one act_runner mounts is fine")

	tpl, errs = ParseTemplate("custom", []byte("labels: [custom]\nimage: {containerfile: Containerfile}\n"))
	require.Nil(t, errs)
	assert.Equal(t, Image{Containerfile: "Containerfile"}, tpl.Image)

	const base = "labels: [x]\nimage: {from: alpine}\n"
	const restricted = base + "repos: [a/b]\n"
	for _, c := range []struct {
		name, yaml, field string
		line              int // -1 when YAML's own error decides it
		msg               string
	}{
		{"unknown key", base + "imagee: 1\n", "", 3, `unknown key "imagee"`},
		{"unknown nested key", "labels: [x]\nimage:\n  from: alpine\n  form: x\n", "image", 4, `unknown key "form"`},
		{"anchor", "labels: &l [x]\nimage: {from: alpine}\n", "", 1, "anchors and aliases aren't supported here"},
		{"alias", "labels: &l [x]\nimage: {from: alpine}\nrepos: *l\n", "", 1, "anchors and aliases"},
		{"duplicate key", "labels: [x]\nlabels: [y]\nimage: {from: alpine}\n", "", 2, `duplicate key "labels"`},
		{"nested duplicate key", "labels: [x]\nimage:\n  from: alpine\n  from: debian\n", "", 4, `duplicate key "from"`},
		{"two documents", base + "---\nlabels: [y]\n", "", -1, "holds more than one YAML document"},
		{"not YAML", "labels: [x\n", "", 1, "did not find expected ',' or ']'"},
		{"not a mapping", "[x]\n", "", 1, "must be a mapping of keys"},
		{"no labels", "image: {from: alpine}\n", "labels", 1, "required"},
		{"labels not a list", "labels: go\nimage: {from: alpine}\n", "labels", 1, "must be a list"},
		{"nine labels", "labels: [a, b, c, d, e, f, g, h, i]\nimage: {from: alpine}\n", "labels", 1, "must list 1 to 8"},
		{"label syntax", "labels: [go_lang]\nimage: {from: alpine}\n", "labels", 1, "go_lang isn't a label"},
		{"label dots are fine, a leading one isn't", "labels: [ubuntu-24.04, .x]\nimage: {from: alpine}\n", "labels", 1, ".x isn't a label"},
		{"label as a number", "labels: [7]\nimage: {from: alpine}\n", "labels", 1, "must be text"},
		{"label twice in two cases", "labels: [Go, go]\nimage: {from: alpine}\n", "labels", 1, "go is listed twice"},
		{"anorak", "labels:\n  - x\n  - Anorak\nimage: {from: alpine}\n", "labels", 3, "anorak is the label of the jobs Anorak runs itself"},
		{"no image", "labels: [x]\n", "image", 1, "required"},
		{"neither from nor containerfile", "labels: [x]\nimage: {packages: [git]}\n", "image", 2, "needs from, or containerfile"},
		{"containerfile with from", "labels: [x]\nimage:\n  from: alpine\n  containerfile: Containerfile\n", "image.containerfile", 4, "containerfile replaces from, packages and run"},
		{"containerfile leaving its folder", "labels: [x]\nimage: {containerfile: ../Containerfile}\n", "image.containerfile", 2, "must be the name of a file in the template's folder runners/templates/t/"},
		{"bad image", "labels: [x]\nimage: {from: Golang:1.27}\n", "image.from", 2, "must be an image reference"},
		{"bad package", "labels: [x]\nimage: {from: alpine, packages: ['git; rm -rf /']}\n", "image.packages", 2, "isn't a package"},
		{"package twice", "labels: [x]\nimage: {from: alpine, packages: [git, git]}\n", "image.packages", 2, "git is listed twice"},
		{"newline in run", "labels: [x]\nimage:\n  from: alpine\n  run: [\"true\\nFROM evil\"]\n", "image.run", 4, "can't hold a line break"},
		{"cpu too small", base + "resources: {cpu: 0.05}\n", "resources.cpu", 3, "from 0.1 to 256"},
		{"cpu as text", base + "resources: {cpu: two}\n", "resources.cpu", 3, "from 0.1 to 256"},
		{"memory too small", base + "resources: {memory: 63M}\n", "resources.memory", 3, "from 64M to 1024G"},
		{"memory too big", base + "resources: {memory: 1025G}\n", "resources.memory", 3, "from 64M to 1024G"},
		{"memory unit", base + "resources: {memory: 3T}\n", "resources.memory", 3, "a size like 512M or 3G"},
		{"lifetime", base + "lifetime: forever\n", "lifetime", 3, "must be per-job or long-lived"},
		{"takes-jobs-from without repos", base + "takes-jobs-from: {events: [push]}\n", "takes-jobs-from", 3, "takes-jobs-from needs repos: list the repos whose jobs this template takes"},
		{"secrets without repos", base + "secrets: [A]\n", "secrets", 3, "secrets needs repos"},
		{"cache without repos", base + "cache: [/root/.cache]\n", "cache", 3, "cache needs repos"},
		{"empty repos", base + "repos: []\n", "repos", 3, "must list 1 to 64"},
		{"bad repo", base + "repos: [homelab]\n", "repos", 3, "homelab isn't a repository like owner/name"},
		{"dot repo", base + "repos: [tj/..]\n", "repos", 3, "isn't a repository"},
		{"repo twice in two cases", base + "repos: [tj/homelab, TJ/HomeLab]\n", "repos", 3, "tj/homelab is listed twice"},
		{"takes-jobs-from empty", restricted + "takes-jobs-from: {}\n", "takes-jobs-from", 4, "needs refs, events or both"},
		{"pull_request", restricted + "takes-jobs-from: {events: [push, pull_request_target]}\n", "takes-jobs-from.events", 4, "pull request events never run on a restricted template"},
		{"comment event", restricted + "takes-jobs-from: {events: [issue_comment]}\n", "takes-jobs-from.events", 4, "isn't an event a restricted template takes"},
		{"short ref", restricted + "takes-jobs-from: {refs: [main]}\n", "takes-jobs-from.refs", 4, "isn't a full branch or tag ref"},
		{"wildcard ref", restricted + "takes-jobs-from: {refs: ['refs/heads/release-*']}\n", "takes-jobs-from.refs", 4, "without wildcards"},
		{"ref with ..", restricted + "takes-jobs-from: {refs: [refs/heads/a..b]}\n", "takes-jobs-from.refs", 4, "isn't a valid git ref"},
		{"reserved secret", restricted + "secrets: [github_token]\n", "secrets", 4, "github_token is a name Actions keeps for itself"},
		{"secret syntax", restricted + "secrets: [1KEY]\n", "secrets", 4, "isn't a secret name"},
		{"secret twice in two cases", restricted + "secrets: [KEY, key]\n", "secrets", 4, "key is listed twice"},
		{"relative cache", restricted + "cache: [root/.cache]\n", "cache", 4, "isn't an absolute path"},
		{"root cache", restricted + "cache: [/]\n", "cache", 4, "isn't an absolute path"},
		{"unclean cache", restricted + "cache: [/root/../etc]\n", "cache", 4, "isn't an absolute path"},
		{"cache in act's workspace", restricted + "cache: [/workspace/x]\n", "cache", 4, "/workspace/x overlaps /workspace, which act_runner mounts itself"},
		{"cache around act's tool cache", restricted + "cache: [/opt]\n", "cache", 4, "/opt overlaps /opt/hostedtoolcache"},
		{"cache around the docker socket", restricted + "cache: [/var/run]\n", "cache", 4, "overlaps /var/run/docker.sock"},
		{"cache on the docker socket through /run", restricted + "cache: [/run/docker.sock]\n", "cache", 4, "overlaps /run/docker.sock"},
		{"nested caches", restricted + "cache: [/root/.cache/go-build, /root/.cache]\n", "cache", 4, "/root/.cache/go-build and /root/.cache overlap"},
		{"too large", base + "#" + strings.Repeat("x", MaxFileSize) + "\n", "", 0, "is over 64 KiB"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tpl, errs := ParseTemplate("t", []byte(c.yaml))
			assert.Nil(t, tpl)
			require.NotEmpty(t, errs)
			e := errs[0]
			assert.Equal(t, "runners/templates/t.yaml", e.File)
			assert.Equal(t, c.field, e.Field, errs.Error())
			if c.line >= 0 {
				assert.Equal(t, c.line, e.Line, errs.Error())
			} else {
				assert.Positive(t, e.Line, errs.Error())
			}
			assert.Contains(t, e.Message, c.msg)
		})
	}

	_, errs = ParseTemplate("Go", []byte(base))
	require.Len(t, errs, 1)
	assert.Equal(t, "runners/templates/Go.yaml: template names are a lowercase letter, then lowercase letters, digits or dashes, up to 31 characters", errs.Error())
	_, errs = ParseTemplate("t", []byte("labels: [x]\nimage: {from: Bad}\nlifetime: forever\n"))
	assert.Equal(t, "runners/templates/t.yaml:2: image.from: must be an image reference like golang:1.27\n"+
		"runners/templates/t.yaml:3: lifetime: must be per-job or long-lived", errs.Error(), "every problem, by line")
}

func TestLoad(t *testing.T) {
	file := func(p, data string) Entry {
		return Entry{Path: p, Kind: EntryFile, Size: int64(len(data)), Data: []byte(data)}
	}
	dir := func(p string) Entry { return Entry{Path: p, Kind: EntryDir} }
	valid := func() []Entry {
		return []Entry{
			dir("runners"), dir("runners/templates"), file("runners/README.md", ""),
			file("runners/fleet.yaml", "go: 5\ndeploy: 1\n"),
			file("runners/templates/go.yaml", goTemplate),
			file("runners/templates/deploy.yaml", deployTemplate),
			file("runners/templates/custom.yaml", "labels: [custom]\nimage:\n  containerfile: Containerfile\n"),
			dir("runners/templates/custom"), file("runners/templates/custom/Containerfile", "FROM alpine\n"),
		}
	}
	fleet, errs := Load(valid())
	require.Nil(t, errs)
	require.Len(t, fleet.Templates, 3)
	assert.Equal(t, []string{"custom", "deploy", "go"}, []string{fleet.Templates[0].Name, fleet.Templates[1].Name, fleet.Templates[2].Name})
	assert.Equal(t, map[string]int{"go": 5, "deploy": 1, "custom": 0}, fleet.Counts)
	assert.Equal(t, 6, fleet.Total())
	assert.Equal(t, map[string]string{"go": "go", "deploy": "deploy", "custom": "custom"}, fleet.Labels())

	fleet, errs = Load(nil)
	require.Nil(t, errs)
	assert.Empty(t, fleet.Templates)
	assert.Zero(t, fleet.Total())

	fleet, errs = Load(slices.Delete(valid(), 3, 4))
	require.Nil(t, errs, "no fleet.yaml runs none")
	assert.Zero(t, fleet.Total())
	assert.Len(t, fleet.Templates, 3)

	for _, c := range []struct {
		name string
		edit func([]Entry) []Entry
		want []string
	}{
		{"yml typo", func(e []Entry) []Entry { return append(e, file("runners/templates/rust.yml", "labels: [rust]\n")) }, []string{"runners/templates/rust.yml: the fleet's files end in .yaml"}},
		{"orphan context folder", func(e []Entry) []Entry { return append(e, dir("runners/templates/rust")) }, []string{"runners/templates/rust: build context folder rust/ has no template rust.yaml"}},
		{"symlink", func(e []Entry) []Entry {
			return append(e, Entry{Path: "runners/templates/rust.yaml", Kind: EntryOther})
		}, []string{"runners/templates/rust.yaml: isn't a regular file"}},
		{"runners is a file", func([]Entry) []Entry { return []Entry{file("runners", "")} }, []string{"runners: must be a folder"}},
		{"fleet names no template", func(e []Entry) []Entry {
			e[3] = file("runners/fleet.yaml", "go: 5\nrust: 1\n")
			return e
		}, []string{"runners/fleet.yaml:2: rust: no template runners/templates/rust.yaml"}},
		{"quoted count", func(e []Entry) []Entry { e[3] = file("runners/fleet.yaml", "go: \"5\"\n"); return e }, []string{"runners/fleet.yaml:1: go: must be a whole number of runners from 0 to 32"}},
		{"float count", func(e []Entry) []Entry { e[3] = file("runners/fleet.yaml", "go: 5.0\n"); return e }, []string{"runners/fleet.yaml:1: go: must be a whole number"}},
		{"33 runners", func(e []Entry) []Entry { e[3] = file("runners/fleet.yaml", "go: 33\n"); return e }, []string{"runners/fleet.yaml:1: go: must be a whole number"}},
		{"65 in all", func(e []Entry) []Entry {
			e[3] = file("runners/fleet.yaml", "go: 32\ndeploy: 32\ncustom: 1\n")
			return e
		}, []string{"runners/fleet.yaml:1: asks for 65 runners, at most 64 in all"}},
		{"fleet duplicate key", func(e []Entry) []Entry { e[3] = file("runners/fleet.yaml", "go: 1\ngo: 2\n"); return e }, []string{`runners/fleet.yaml:2: duplicate key "go"`}},
		{"label in two templates", func(e []Entry) []Entry {
			return append(e, file("runners/templates/golang.yaml", "image: {from: golang}\nlabels: [linux, go]\n"))
		}, []string{
			"runners/templates/go.yaml:1: labels: label go is also in runners/templates/golang.yaml",
			"runners/templates/golang.yaml:2: labels: label go is also in runners/templates/go.yaml",
		}},
		{"no containerfile", func(e []Entry) []Entry { return e[:len(e)-1] }, []string{"runners/templates/custom.yaml:3: image.containerfile: no file runners/templates/custom/Containerfile"}},
		{"containerfile a link", func(e []Entry) []Entry {
			e[len(e)-1].Kind = EntryOther
			return e
		}, []string{"runners/templates/custom.yaml:3: image.containerfile: runners/templates/custom/Containerfile isn't a regular file", "runners/templates/custom/Containerfile: isn't a regular file"}},
		{"containerfile too large", func(e []Entry) []Entry {
			e[len(e)-1].Size = MaxFileSize + 1
			return e
		}, []string{"runners/templates/custom/Containerfile is over 64 KiB"}},
		{"bad template", func(e []Entry) []Entry {
			return append(e, file("runners/templates/rust.yaml", "labels: [rust]\nimage: {from: rust}\nrepos: [x]\n"))
		}, []string{"runners/templates/rust.yaml:3: repos: x isn't a repository like owner/name"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			fleet, errs := Load(c.edit(valid()))
			assert.Nil(t, fleet)
			for _, w := range c.want {
				assert.Contains(t, errs.Error(), w)
			}
		})
	}
}

func TestRunnersAreNoPipelineFiles(t *testing.T) {
	assert.False(t, pipeline.IsPipelinePath(FleetFile))
	assert.False(t, pipeline.IsPipelinePath(TemplatesDir+"/go.yaml"))
	assert.True(t, pipeline.IsPipelinePath("runners.yaml"))
	assert.True(t, pipeline.IsPipelinePath("ci/runners/go.yaml"))
}
