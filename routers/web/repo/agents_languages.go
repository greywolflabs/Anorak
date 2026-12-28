// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/fileicon"
	"gitea.dev/modules/git"
	"gitea.dev/services/context"
)

const (
	agentLanguagesMax     = 100      // language rows of a repository; real ones have a few dozen at most
	agentLanguageFilesMax = 300      // file names asked for, one per language the menu offers
	agentLanguageFileMax  = 100      // bytes of one
	agentLanguageQueryMax = 8 * 1024 // bytes of the whole files= list
)

// agentLanguagesAnswer is the code box language menu's: the repository's languages, biggest first, and the file
// icon of each file asked for as an index into svgs, which holds each different icon once.
type agentLanguagesAnswer struct {
	Name      string         `json:"name"`
	Languages []string       `json:"languages"`
	Icons     map[string]int `json:"icons"`
	SVGs      []string       `json:"svgs"`
}

// AgentLanguages answers the prompt box's language menu for the repository (rule 11 of the code boxes epic): only a
// doer who may read its code gets here (AgentsJSONReadable), and a project, having no code, lists no languages.
func AgentLanguages(ctx *context.Context) {
	repo := ctx.Repo.Repository
	answer := agentLanguagesAnswer{Name: repo.Name, Languages: []string{}, Icons: map[string]int{}, SVGs: []string{}}
	project, err := anorak_model.IsProject(ctx, repo.ID)
	if err != nil {
		agentInternalError(ctx, err)
		return
	}
	if !project {
		stats, err := repo_model.GetLanguageStats(ctx, repo)
		if err != nil {
			agentInternalError(ctx, err)
			return
		}
		for _, stat := range stats {
			if stat.Language != "other" && len(answer.Languages) < agentLanguagesMax {
				answer.Languages = append(answer.Languages, stat.Language)
			}
		}
	}
	for _, file := range agentLanguageFiles(ctx.FormString("files")) {
		icon := string(fileicon.RenderEntryIconHTML(nil, &fileicon.EntryInfo{BaseName: file, EntryMode: git.EntryModeBlob}))
		n := slices.Index(answer.SVGs, icon)
		if n < 0 {
			n = len(answer.SVGs)
			answer.SVGs = append(answer.SVGs, icon)
		}
		answer.Icons[file] = n
	}
	ctx.Resp.Header().Set("Cache-Control", "no-store")
	ctx.JSON(http.StatusOK, answer)
}

// agentLanguageFiles are the plain file names in a comma-separated list, each once, within the limits; a list over
// its size is cut, and a name with a path or a control character is left out.
func agentLanguageFiles(list string) []string {
	if len(list) > agentLanguageQueryMax {
		list = list[:agentLanguageQueryMax]
	}
	var files []string
	for name := range strings.SplitSeq(list, ",") {
		if name == "" || len(name) > agentLanguageFileMax || strings.ContainsAny(name, `/\`) || slices.Contains(files, name) ||
			strings.ContainsFunc(name, func(r rune) bool { return r < ' ' || r == 0x7f }) {
			continue
		}
		files = append(files, name)
		if len(files) == agentLanguageFilesMax {
			break
		}
	}
	return files
}
