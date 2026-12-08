// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runnerfleet

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDraftTemplate(t *testing.T) {
	pom := func(props string) []byte {
		return []byte(`<project><properties>` + props + `</properties></project>`)
	}
	for _, c := range []struct {
		name        string
		files       map[string]string
		langs       []LangShare
		stack, as   string
		from        string
		alternative string // its stack:from
		note        bool   // a default it took
		err         string
	}{
		{name: "go toolchain", files: map[string]string{"go.mod": "module x\n\ngo 1.24\n\ntoolchain go1.25.3\n"}, from: "golang:1.25"},
		{name: "go line", files: map[string]string{"go.mod": "module x\n\ngo 1.23.0\n"}, from: "golang:1.23"},
		{name: "maven release", files: map[string]string{"pom.xml": string(pom(`<maven.compiler.release>21</maven.compiler.release>`))}, from: "maven:3-eclipse-temurin-21"},
		{name: "maven 1.8", files: map[string]string{"pom.xml": string(pom(`<java.version>1.8</java.version>`))}, from: "maven:3-eclipse-temurin-8"},
		{name: "maven property", files: map[string]string{"pom.xml": string(pom(`<jdk>17</jdk><maven.compiler.source>${jdk}</maven.compiler.source>`))}, from: "maven:3-eclipse-temurin-17"},
		{name: "maven unresolved", files: map[string]string{"pom.xml": string(pom(`<maven.compiler.source>${parent.jdk}</maven.compiler.source>`))}, from: "maven:3-eclipse-temurin-21", note: true},
		{name: "gradle kts", files: map[string]string{"build.gradle.kts": "java {\n  toolchain {\n    languageVersion = JavaLanguageVersion.of(17)\n  }\n}\n"}, from: "gradle:jdk17"},
		{name: "python range", files: map[string]string{"pyproject.toml": "[project]\nrequires-python = \">=3.11,<3.14\"\n"}, from: "python:3.11"},
		{name: "python upper bound", files: map[string]string{"pyproject.toml": "[project]\nrequires-python = \"<3.14\"\n"}, from: "python:3", note: true},
		{name: "python strict lower", files: map[string]string{"pyproject.toml": "[project]\nrequires-python = \">3.11\"\n"}, from: "python:3", note: true},
		{name: "python empty range", files: map[string]string{"pyproject.toml": "[project]\nrequires-python = \">=3.11,<3.11\"\n"}, from: "python:3", note: true},
		{name: "engines range", files: map[string]string{"package.json": `{"engines":{"node":">=18 <21"}}`}, from: "node:18"},
		{name: "python compatible release", files: map[string]string{"pyproject.toml": "[project]\nrequires-python = \"~=3.10, >=4.0\"\n"}, from: "python:3", note: true},
		{name: "nvmrc pin", files: map[string]string{".nvmrc": "v20.11.0\n"}, from: "node:20"},
		{name: "python pin", files: map[string]string{"pyproject.toml": "[project]\nrequires-python = \"==3.11.*\"\n"}, from: "python:3.11"},
		{name: "engines minor range", files: map[string]string{"package.json": `{"engines":{"node":">=20.5 <20.8"}}`}, from: "node:lts", note: true},
		{name: "engines caret clash", files: map[string]string{"package.json": `{"engines":{"node":"^20 >=22"}}`}, from: "node:lts", note: true},
		{name: "python-version first", files: map[string]string{".python-version": "3.12.4\n", "pyproject.toml": "[project]\nrequires-python = \">=3.9\"\n"}, from: "python:3.12"},
		{name: "poetry", files: map[string]string{"pyproject.toml": "[tool.poetry]\nname = \"x\"\n\n[tool.poetry.dependencies]\npython = \"^3.10\"\n"}, from: "python:3.10"},
		{name: "engines", files: map[string]string{"package.json": `{"engines":{"node":"^20 || ^22"}}`}, from: "node:20"},
		{name: "engines unparseable", files: map[string]string{"package.json": `{"engines":{"node":"latest"}}`}, from: "node:lts", note: true},
		{name: "nvmrc lts", files: map[string]string{".nvmrc": "lts/*\n", "package.json": `{"engines":{"node":">=18"}}`}, from: "node:lts"},
		{name: "rust", langs: []LangShare{{"Rust", 97}}, from: "rust:1"},
		{name: "unknown language", langs: []LangShare{{"Elixir", 90}}, err: "no image for Elixir"},
		{name: "nothing", err: "give stack"},
		{
			name: "largest share wins", files: map[string]string{"go.mod": "module x\n\ngo 1.25\n", "package.json": `{}`},
			langs: []LangShare{{"Go", 70}, {"TypeScript", 25}}, from: "golang:1.25", alternative: "node:node:lts",
		},
		{
			name: "stack picks", files: map[string]string{"go.mod": "module x\n\ngo 1.25\n", "package.json": `{"engines":{"node":">= 22.1"}}`},
			langs: []LangShare{{"Go", 70}, {"TypeScript", 25}}, stack: "node", as: "web", from: "node:22", alternative: "go:golang:1.25",
		},
		{name: "bad name", files: map[string]string{"go.mod": "module x\n"}, as: "Go!", err: "name is"},
	} {
		t.Run(c.name, func(t *testing.T) {
			files := map[string][]byte{}
			for k, v := range c.files {
				files[k] = []byte(v)
			}
			d, err := DraftTemplate(files, c.langs, c.stack, c.as)
			if c.err != "" {
				assert.ErrorContains(t, err, c.err)
				return
			}
			require.NoError(t, err)
			tpl, problems := ParseTemplate(d.Name, []byte(d.Content))
			require.Nil(t, problems)
			assert.Equal(t, c.from, tpl.Image.From)
			assert.Equal(t, []string{d.Name}, tpl.Labels)
			assert.Equal(t, TemplatesDir+"/"+d.Name+".yaml", d.File)
			if c.alternative != "" {
				require.Len(t, d.Alternatives, 1)
				assert.Equal(t, c.alternative, d.Alternatives[0].Stack+":"+d.Alternatives[0].From)
			}
			assert.Equal(t, c.note, len(d.Notes) > 1, d.Notes)
		})
	}
}
