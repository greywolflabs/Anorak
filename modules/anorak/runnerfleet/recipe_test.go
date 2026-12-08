// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runnerfleet

import (
	"testing"

	"gitea.dev/modules/anorak/imageref"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testDigest = "sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f"

func TestGenerated(t *testing.T) {
	from, err := imageref.Parse("alpine:3.22")
	require.NoError(t, err)
	got := Generated(&Image{Packages: []string{"git", "make=4.4-r1"}, Run: []string{"echo hi > /x"}}, from, testDigest)
	assert.Contains(t, got, "FROM docker.io/library/alpine:3.22@"+testDigest+"\n")
	assert.Contains(t, got, "apk add --no-cache git make=4.4-r1 ;;")
	assert.Contains(t, got, "--no-install-recommends git make=4.4-r1 &&")
	assert.Contains(t, got, "dnf install -y git make-4.4-r1 &&")
	assert.Contains(t, got, "use containerfile: instead")
	assert.True(t, len(got) > 0 && got[len(got)-len("RUN echo hi > /x\n"):] == "RUN echo hi > /x\n")
	assert.NotContains(t, got, "ADD")

	got = Generated(&Image{Run: []string{"true"}}, from, testDigest)
	assert.Equal(t, "FROM docker.io/library/alpine:3.22@"+testDigest+"\nRUN true\n", got)
}

func TestCheckContainerfile(t *testing.T) {
	const ok = "# syntax=docker/dockerfile:1\n" +
		"ARG V=1\n" +
		"FROM --platform=$BUILDPLATFORM golang:1.27 AS build\n" +
		"COPY . /src\n" +
		"RUN --mount=type=cache,target=/root/.cache \\\n" +
		"    # a comment inside\n" +
		"    go build ./...\n" +
		"FROM alpine@" + testDigest + "\n" +
		"COPY --from=build /src/app /app\n" +
		"COPY --from=0 /src/b /b\n" +
		"ADD [\"local.tar\", \"/opt/\"]\n" +
		"FROM scratch\n" +
		"onbuild run true\n"
	c, errs := CheckContainerfile("f", []byte(ok))
	require.Nil(t, errs)
	require.Len(t, c.Bases(), 2)
	assert.Equal(t, "docker.io/library/golang:1.27", c.Bases()[0].String())
	got := c.Render(map[string]string{"docker.io/library/golang:1.27": testDigest, c.Bases()[1].String(): testDigest})
	assert.Contains(t, got, "FROM --platform=$BUILDPLATFORM docker.io/library/golang:1.27@"+testDigest+" AS build\n")
	assert.Contains(t, got, "FROM docker.io/library/alpine@"+testDigest+"\n")
	assert.Contains(t, got, "RUN --mount=type=cache,target=/root/.cache \\\n    # a comment inside\n    go build ./...\n")
	assert.Contains(t, got, "FROM scratch\n")
	assert.NotContains(t, got, "syntax")

	for name, bad := range map[string]string{
		"add url":          "FROM alpine\nADD https://example.com/x.tgz /x\n",
		"add url flags":    "FROM alpine\nADD --chmod=644 http://example.com/x /x\n",
		"add url json":     "FROM alpine\nADD [\"ftp://example.com/x\", \"/x\"]\n",
		"add git":          "FROM alpine\nADD git@github.com:o/r.git /r\n",
		"add var":          "FROM alpine\nARG U=https://x\nADD $U /x\n",
		"add lowercase":    "FROM alpine\nadd https://example.com/x /x\n",
		"add continued":    "FROM alpine\nADD \\\n  https://example.com/x /x\n",
		"onbuild add":      "FROM alpine\nONBUILD ADD https://example.com/x /x\n",
		"from var":         "ARG B=alpine\nFROM ${B}\n",
		"copy from image":  "FROM alpine\nCOPY --from=busybox:1 /bin/sh /sh\n",
		"copy from later":  "FROM alpine AS a\nCOPY --from=a /x /y\n",
		"copy from number": "FROM alpine\nCOPY --from=0 /x /y\n",
		"mount from image": "FROM alpine\nRUN --mount=type=bind,from=busybox,target=/b true\n",
		"secret mount":     "FROM alpine\nRUN --mount=type=secret,id=npm cat /run/secrets/npm\n",
		"ssh mount":        "FROM alpine\nRUN --mount=type=SSH git clone git@x:y\n",
		"heredoc":          "FROM alpine\nRUN <<EOF\necho\nEOF\n",
		"escape":           "# escape=`\nFROM alpine\n",
		"no from":          "RUN true\n",
		"empty":            "# just a comment\n",
		"unknown":          "FROM alpine\nFETCH x\n",
		"from flag":        "FROM --network=host alpine\n",
		"stage twice":      "FROM alpine AS a\nFROM alpine AS a\n",
		"onbuild from":     "FROM alpine\nONBUILD FROM alpine\n",
		"bad image":        "FROM Alpine:latest\n",
	} {
		_, errs := CheckContainerfile("f", []byte(bad))
		assert.NotEmpty(t, errs, name)
	}
	_, errs = CheckContainerfile("runners/templates/go/Containerfile", []byte("FROM alpine\nRUN true\nADD https://x/y /y\n"))
	require.Len(t, errs, 1)
	assert.Equal(t, "runners/templates/go/Containerfile:3: ADD https://x/y: downloads aren't in the recipe hash: put the file in the template's folder, or fetch it in a RUN line", errs.Error())
}

func TestRunLineRules(t *testing.T) {
	for _, bad := range []string{"--mount=type=bind,from=alpine true", "echo a \\", "cat <<EOF"} {
		_, errs := ParseTemplate("go", []byte("labels: [go]\nimage:\n  from: alpine\n  run: ['"+bad+"']\n"))
		assert.NotEmpty(t, errs, bad)
	}
}
