// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNoGiteaImports(t *testing.T) {
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	require.NotEmpty(t, files)
	for _, file := range files {
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ImportsOnly)
		require.NoError(t, err)
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			require.NoError(t, err)
			assert.False(t, strings.HasPrefix(path, "gitea.dev/"), "%s imports %s", file, path)
		}
	}
}

func TestParse(t *testing.T) {
	t.Run("workflow_dispatch in any form", func(t *testing.T) {
		for on, want := range map[string]bool{
			"push": false, "workflow_dispatch": true, "[push, workflow_dispatch]": true, "[push]": false,
			"\n  push:\n  workflow_dispatch:": true, "\n  push:\n    branches: [main]": false,
		} {
			p, err := Parse([]byte("on: " + on + "\njobs: {}\n"))
			require.NoError(t, err, on)
			assert.Equal(t, want, p.Dispatch, on)
		}
	})
	t.Run("a pipeline file with workflow_call is called", func(t *testing.T) {
		call := "  workflow_call:\n    inputs:\n      env:\n        default: dev\n"
		for on, called := range map[string]bool{
			call: true, call + "  workflow_dispatch:\n": true, call + "  push:\n": true,
			call + "  workflow_dispatch:\n    inputs:\n      x:\n": false, "  workflow_dispatch:\n": false,
		} {
			p, err := ParseFile("build.yaml", []byte("on:\n"+on+"jobs: {}\n"))
			require.NoError(t, err, on)
			assert.Equal(t, called, p.Called, on)
		}
	})
	t.Run("every param type", func(t *testing.T) {
		p, err := Parse([]byte(`
name: build-go
description: Build a Go module
on:
  workflow_dispatch:
    inputs:
      target:
        description: Build target
        required: true
      version:
        type: number
        default: 1.5
      race:
        type: boolean
        default: false
      env:
        type: choice
        options: [dev, prod]
        default: dev
      bare:
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - run: echo hi
`))
		require.NoError(t, err)
		assert.Equal(t, "build-go", p.Name)
		assert.Equal(t, "Build a Go module", p.Description)
		assert.Equal(t, []Param{
			{Name: "target", Type: ParamString, Description: "Build target", Required: true},
			{Name: "version", Type: ParamNumber, HasDefault: true, Default: "1.5"},
			{Name: "race", Type: ParamBoolean, HasDefault: true, Default: "false"},
			{Name: "env", Type: ParamChoice, HasDefault: true, Default: "dev", Choices: []string{"dev", "prod"}},
			{Name: "bare", Type: ParamString},
		}, p.Params)
	})

	t.Run("no params", func(t *testing.T) {
		for _, on := range []string{"on: push", "on: [push, workflow_dispatch]", "on:\n  workflow_dispatch:", "on:\n  workflow_dispatch:\n    inputs:", ""} {
			p, err := Parse([]byte(on + "\n"))
			require.NoError(t, err, on)
			assert.Empty(t, p.Params, on)
		}
	})

	invalid := []struct {
		name, file, want string
	}{
		{"not yaml", "name: [", "invalid yaml"},
		{"inputs not a mapping", "name: p\non:\n  workflow_dispatch:\n    inputs: [a]", "on.workflow_dispatch.inputs: must be a mapping"},
		{"unsupported type", "name: p\non:\n  workflow_dispatch:\n    inputs:\n      e:\n        type: environment", `inputs.e.type: unsupported type "environment"`},
		{"choice without options", "name: p\non:\n  workflow_dispatch:\n    inputs:\n      e:\n        type: choice", "inputs.e.options: is required for type choice"},
		{"duplicate option", "name: p\non:\n  workflow_dispatch:\n    inputs:\n      e:\n        type: choice\n        options: [a, a]", `duplicate option "a"`},
		{"options on string", "name: p\non:\n  workflow_dispatch:\n    inputs:\n      e:\n        options: [a]", "inputs.e.options: is only allowed for type choice"},
		{"default not in options", "name: p\non:\n  workflow_dispatch:\n    inputs:\n      e:\n        type: choice\n        options: [a]\n        default: b", "inputs.e.default"},
		{"bad number default", "name: p\non:\n  workflow_dispatch:\n    inputs:\n      n:\n        type: number\n        default: abc", "inputs.n.default: must be a number"},
		{"bad boolean default", "name: p\non:\n  workflow_dispatch:\n    inputs:\n      b:\n        type: boolean\n        default: maybe", "inputs.b.default: must be true or false"},
		{"non-scalar default", "name: p\non:\n  workflow_dispatch:\n    inputs:\n      s:\n        default: [a]", "inputs.s.default: must be a scalar"},
		{"non-mapping input", "name: p\non:\n  workflow_dispatch:\n    inputs:\n      s: text", "inputs.s: invalid definition"},
	}
	for _, c := range invalid {
		t.Run(c.name, func(t *testing.T) {
			p, err := Parse([]byte(c.file))
			assert.Nil(t, p)
			require.Error(t, err)
			assert.Contains(t, err.Error(), c.want)
		})
	}

	t.Run("reports every error", func(t *testing.T) {
		_, err := Parse([]byte("on:\n  workflow_dispatch:\n    inputs:\n      a:\n        type: nope\n      b:\n        type: choice"))
		var fe FieldErrors
		require.ErrorAs(t, err, &fe)
		assert.Len(t, fe, 2)
	})
}

func TestValidate(t *testing.T) {
	p, err := Parse([]byte(`
name: p
on:
  workflow_dispatch:
    inputs:
      target: {required: true}
      note: {}
      count: {type: number, required: true, default: 3}
      race: {type: boolean}
      env: {type: choice, options: [dev, prod]}
`))
	require.NoError(t, err)

	tests := []struct {
		name   string
		params map[string]any
		want   map[string]string // field -> message substring; nil means valid
	}{
		{"required only", map[string]any{"target": "x"}, nil},
		{"all typed", map[string]any{"target": "x", "note": "", "count": 2, "race": true, "env": "prod"}, nil},
		{"all strings, as posted by a form", map[string]any{"target": "x", "count": "2.5", "race": "false", "env": "dev"}, nil},
		{"float64 from JSON", map[string]any{"target": "x", "count": 1.5}, nil},
		{"empty non-string field is not provided", map[string]any{"target": "x", "count": "", "race": "", "env": ""}, nil},
		{"nil is not provided", map[string]any{"target": nil}, map[string]string{"target": "is required"}},
		{"missing required", map[string]any{}, map[string]string{"target": "is required"}},
		{"empty required string is still provided", map[string]any{"target": ""}, nil},
		{"string wrong type", map[string]any{"target": 5}, map[string]string{"target": "must be a string"}},
		{"bad number", map[string]any{"target": "x", "count": "many"}, map[string]string{"count": "must be a number"}},
		{"nan is not a number", map[string]any{"target": "x", "count": "NaN"}, map[string]string{"count": "must be a number"}},
		{"bad boolean", map[string]any{"target": "x", "race": "yes"}, map[string]string{"race": "must be true or false"}},
		{"boolean wrong type", map[string]any{"target": "x", "race": 1}, map[string]string{"race": "must be true or false"}},
		{"bad choice", map[string]any{"target": "x", "env": "stage"}, map[string]string{"env": `"stage" is not one of dev, prod`}},
		{"unknown param", map[string]any{"target": "x", "zzz": 1}, map[string]string{"zzz": "not a param"}},
		{"nil map", nil, map[string]string{"target": "is required"}},
		{"several errors", map[string]any{"count": "x", "env": "z", "q": 1}, map[string]string{"target": "is required", "count": "number", "env": "not one of", "q": "not a param"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := p.Validate(tt.params)
			if tt.want == nil {
				require.NoError(t, err)
				return
			}
			var fe FieldErrors
			require.ErrorAs(t, err, &fe)
			got := map[string]string{}
			for _, e := range fe {
				got[e.Field] = e.Message
			}
			require.Len(t, got, len(tt.want), "%v", fe)
			for field, msg := range tt.want {
				assert.Contains(t, got[field], msg, field)
			}
		})
	}
}

func TestParseFixture(t *testing.T) {
	content, err := os.ReadFile("testdata/test-python/pipeline.yml")
	require.NoError(t, err)
	p, err := Parse(content)
	require.NoError(t, err)
	assert.Equal(t, "test-python", p.Name)
	require.Len(t, p.Params, 4)
	assert.Equal(t, []string{"python_version", "coverage_threshold", "lint", "requirements_file"}, []string{p.Params[0].Name, p.Params[1].Name, p.Params[2].Name, p.Params[3].Name})
	assert.Equal(t, []string{"3.11", "3.12"}, p.Params[0].Choices)
	assert.NoError(t, p.Validate(nil))
	assert.NoError(t, p.Validate(map[string]any{"python_version": "3.11", "coverage_threshold": 80, "lint": false}))
	assert.Error(t, p.Validate(map[string]any{"python_version": "3.10"}))
}
