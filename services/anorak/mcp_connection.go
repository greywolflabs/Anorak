// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"maps"
	"net/url"
	"slices"

	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	secret_model "gitea.dev/models/secret"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/services/anorak/builtin"
)

// A server page's "Signs in with" and Test connection work with the code repo's Actions secrets
//.
const (
	mcpCheckShown     = 5
	maxMCPSecretNames = 500
)

// MCPSecretName is the name, never the value, of an Actions secret a code repo's runs get; Owner marks its owner's.
type MCPSecretName struct {
	Name  string
	Owner bool
}

// MCPSecretNames lists the names of a code repo's and its owner's Actions secrets, sorted, without decrypting any; a
// name both have is the repo's, as a run gets it.
func MCPSecretNames(ctx context.Context, repo *repo_model.Repository) ([]MCPSecretName, error) {
	owner, err := db.Find[secret_model.Secret](ctx, secret_model.FindSecretsOptions{OwnerID: repo.OwnerID})
	if err != nil {
		return nil, err
	}
	own, err := db.Find[secret_model.Secret](ctx, secret_model.FindSecretsOptions{RepoID: repo.ID})
	if err != nil {
		return nil, err
	}
	ofOwner := map[string]bool{}
	for _, s := range owner {
		ofOwner[s.Name] = true
	}
	for _, s := range own {
		ofOwner[s.Name] = false
	}
	names := []MCPSecretName{}
	for _, n := range slices.Sorted(maps.Keys(ofOwner)) {
		if len(names) == maxMCPSecretNames {
			break
		}
		if !pipeline.IsCallToken(n) {
			names = append(names, MCPSecretName{Name: n, Owner: ofOwner[n]})
		}
	}
	return names, nil
}

// MCPCheckTool is a tool Test connection names.
type MCPCheckTool = agent.MCPCheckTool

// MCPCheck is what Test connection found: the server's first tools and how many it lists, or why Anorak couldn't list
// them.
type MCPCheck = agent.MCPCheck

// CheckMCPConnection lists the tools of a server file's draft with its headers filled from the code repo's Actions
// secrets, as ListMCPTools does, but never through the tool cache: a draft isn't what nodes run with. A program
// server starts on the code repo's agent host as doer, only as they allowed the draft's program.
func CheckMCPConnection(ctx context.Context, doer *user_model.User, codeRepo, ciRepo *repo_model.Repository, file string, content []byte) (*MCPCheck, error) {
	check := &MCPCheck{Tools: []MCPCheckTool{}}
	server, err := pipeline.ParseMCPServer(file, content)
	if err != nil {
		check.Error = err.Error()
		return check, nil
	}
	var tools []MCPToolView
	if server.IsProgram() {
		var hostName, failed string
		if tools, hostName, failed, err = listMCPProgramOn(ctx, doer, codeRepo, ciRepo, server, false); err != nil || failed != "" {
			check.Error = failed
			return check, err
		}
		check.Host = server.Command + " on agent host " + hostName
	} else {
		if u, err := url.Parse(server.URL); err == nil {
			check.Host = u.Host
		}
		headers, values, missing, err := fillMCPHeaders(server, func() (map[string]string, error) { return codeRepoSecrets(ctx, codeRepo) })
		if err != nil {
			return nil, err
		}
		if missing != "" {
			check.Error = missingMCPSecret(file, missing, codeRepo)
			return check, nil
		}
		var failed string
		if server.SignIn == pipeline.SignInPerson {
			check.AsYou = true
			if tools, failed, check.Connect, err = listPersonalMCPTools(ctx, doer, codeRepo, ciRepo, server, headers, values, false); err != nil || failed != "" {
				check.Error = failed
				return check, err
			}
		} else if tools, failed, _ = listMCPToolViews(ctx, server, headers, builtin.Mask(values...)); failed != "" {
			check.Error = failed
			return check, nil
		}
	}
	check.Total = len(tools)
	for _, t := range withServer(server.Name, tools[:min(len(tools), mcpCheckShown)]) {
		check.Tools = append(check.Tools, MCPCheckTool{Name: t.Name, Write: t.Write})
	}
	return check, nil
}
