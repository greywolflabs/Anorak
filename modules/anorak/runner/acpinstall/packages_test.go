// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package acpinstall

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func npmLock(extra string) []byte {
	return []byte(`{"name":"anorak-acp-agent","lockfileVersion":3,"packages":{
"":{"name":"anorak-acp-agent","dependencies":{"@qwen-code/qwen-code":"0.29.7"}},
"node_modules/@qwen-code/qwen-code":{"version":"0.29.7","resolved":"https://registry.npmjs.org/@qwen-code/qwen-code/-/qwen-code-0.29.7.tgz","integrity":"sha512-AAAA","bin":{"qwen":"cli.js"}},
"node_modules/undici":{"version":"7.0.0","resolved":"https://registry.npmjs.org/undici/-/undici-7.0.0.tgz","integrity":"sha512-BBBB"}` + extra + `}}`)
}

func TestCheckNpmLock(t *testing.T) {
	bin, others, err := CheckNpmLock(npmLock(""), "@qwen-code/qwen-code")
	require.NoError(t, err)
	assert.Equal(t, "qwen", bin, "the package's one program")
	assert.Equal(t, 1, others)

	for name, extra := range map[string]string{
		"install script":   `,"node_modules/x":{"resolved":"https://registry.npmjs.org/x/-/x-1.0.0.tgz","integrity":"sha512-C","hasInstallScript":true}`,
		"other registry":   `,"node_modules/x":{"resolved":"https://evil.example/x-1.0.0.tgz","integrity":"sha512-C"}`,
		"git dependency":   `,"node_modules/x":{"resolved":"git+ssh://git@github.com/x/x.git#abc","integrity":"sha512-C"}`,
		"no integrity":     `,"node_modules/x":{"resolved":"https://registry.npmjs.org/x/-/x-1.0.0.tgz"}`,
		"sha1 only":        `,"node_modules/x":{"resolved":"https://registry.npmjs.org/x/-/x-1.0.0.tgz","integrity":"sha1-C"}`,
		"a linked package": `,"node_modules/x":{"resolved":"https://registry.npmjs.org/x/-/x-1.0.0.tgz","integrity":"sha512-C","link":true}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := CheckNpmLock(npmLock(extra), "@qwen-code/qwen-code")
			require.Error(t, err)
			if name == "install script" {
				require.ErrorIs(t, err, ErrInstallScript)
			} else {
				require.ErrorIs(t, err, ErrUnpinnable)
			}
		})
	}
	_, others, err = CheckNpmLock(npmLock(`,"node_modules/x":{"resolved":"https://registry.npmjs.org/x/-/x-1.0.0.tgz","integrity":"sha512-C","hasInstallScript":true,"optional":true}`), "@qwen-code/qwen-code")
	require.NoError(t, err, "an optional package installs without its step")
	assert.Equal(t, 2, others)
	_, _, err = CheckNpmLock(npmLock(""), "goose")
	require.ErrorIs(t, err, ErrUnpinnable, "the lock must hold the agent's package")
	_, _, err = CheckNpmLock([]byte(`{"lockfileVersion":1}`), "x")
	require.Error(t, err)

	several := strings.Replace(string(npmLock("")), `{"qwen":"cli.js"}`, `{"qwen":"cli.js","qwen-code":"main.js"}`, 1)
	bin, _, err = CheckNpmLock([]byte(several), "@qwen-code/qwen-code")
	require.NoError(t, err)
	assert.Equal(t, "qwen-code", bin, "of several, the one named like the package, as npx runs")
	none := strings.Replace(string(npmLock("")), `{"qwen":"cli.js"}`, `{"a":"a.js","b":"b.js"}`, 1)
	_, _, err = CheckNpmLock([]byte(none), "@qwen-code/qwen-code")
	require.Error(t, err)
}

func TestCheckRequirements(t *testing.T) {
	reqs := `# a comment
fast-agent-acp==0.10.66 \
    --hash=sha256:aaaa \
    --hash=sha256:bbbb
anyio==4.0.0 ; python_version >= "3.9" \
    --hash=sha256:cccc
Pydantic_Core==2.20.1 --hash=sha256:dddd
`
	others, err := CheckRequirements(reqs, "fast_agent.acp")
	require.NoError(t, err)
	assert.Equal(t, 2, others)

	_, err = CheckRequirements(reqs+"httpx==0.27.0\n", "fast-agent-acp")
	require.ErrorIs(t, err, ErrUnpinnable, "a package without a checksum")
	_, err = CheckRequirements(reqs+"git+https://github.com/x/y\n", "fast-agent-acp")
	require.ErrorIs(t, err, ErrUnpinnable)
	_, err = CheckRequirements(reqs+"--index-url https://evil.example/simple\n", "fast-agent-acp")
	require.ErrorIs(t, err, ErrUnpinnable, "no option may point it elsewhere")
	_, err = CheckRequirements(reqs+"httpx>=0.27\n", "fast-agent-acp")
	require.ErrorIs(t, err, ErrUnpinnable, "every package at one version")
	_, err = CheckRequirements(reqs, "minion-code")
	require.ErrorIs(t, err, ErrUnpinnable, "the agent's own package must be there")
	assert.Equal(t, "fast-agent-acp", pyPIName("Fast_Agent.ACP"))
}

func TestRuntimesPinned(t *testing.T) {
	for _, rt := range []Runtime{Node, UV} {
		for p, f := range rt.Files {
			assert.True(t, ValidSHA256(f.SHA256), "%s %s", rt.Name, p)
			assert.True(t, strings.HasPrefix(f.URL, "https://"), "%s %s", rt.Name, p)
			assert.Contains(t, f.URL, rt.Version)
		}
	}
	assert.NotContains(t, Node.Files, "linux-x86_64-musl", "Node.js has no official musl build")
	dir, err := RuntimeFolder("/r", "node-26.15.0")
	require.NoError(t, err)
	assert.Equal(t, "/r/.runtimes/node-26.15.0", dir)
	_, err = RuntimeFolder("/r", "../x")
	require.Error(t, err)
}
