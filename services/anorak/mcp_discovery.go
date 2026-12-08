// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	secret_model "gitea.dev/models/secret"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	secret_module "gitea.dev/modules/secret"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
	"gitea.dev/services/anorak/builtin"

	"github.com/hashicorp/golang-lru/v2/expirable"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The node editor lists a CI repo's MCP tools with tools/list only, never calling one
//.
const (
	mcpListCacheTTL   = 5 * time.Minute
	maxMCPServerFiles = 100
	maxMCPDescription = 1000
)

var mcpToolCache = expirable.NewLRU[string, []MCPToolView](64, nil, mcpListCacheTTL)

// MCPServerEntry is a server file of the CI commit as the node editor lists it; Problem says why it doesn't parse.
type MCPServerEntry struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Problem     string `json:"problem,omitempty"`
}

// MCPToolView is a server's tool as the node editor offers it: Name is server.tool, Fields come from its inputSchema by
// the rules a tool node reads with: by, Outputs are nil when the tool has no outputSchema. Problem says why a node
// can't use it.
type MCPToolView struct {
	Name        string               `json:"name"`
	Title       string               `json:"title,omitempty"`
	Description string               `json:"description,omitempty"`
	Write       bool                 `json:"write,omitempty"`
	Fields      []pipeline.ToolField `json:"fields"`
	Outputs     []string             `json:"outputs,omitempty"`
	Problem     string               `json:"problem,omitempty"`
}

// MCPToolList is one server's tools, or why Anorak couldn't list them.
type MCPToolList struct {
	Server  string          `json:"server"`
	Tools   []MCPToolView   `json:"tools"`
	Error   string          `json:"error,omitempty"`
	Connect *MCPConnectHint `json:"connect,omitempty"` // the viewer's own connection is missing or broken
}

// MCPConnectHint is a sign-in: person server the viewer hasn't connected, or whose connection needs reconnecting, and
// what Connect sends: the server file when it names the app to sign in through, which a code repo's secret completes.
type MCPConnectHint = agent.MCPConnectHint

// ListMCPServers lists the server files in the CI commit's mcp/ folder.
func ListMCPServers(ctx context.Context, ciRepo *repo_model.Repository, commitSHA string) ([]MCPServerEntry, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, ciRepo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	commit, err := gitRepo.GetCommit(ctx, commitSHA)
	if err != nil {
		return nil, err
	}
	dir, err := commit.GetTreeEntryByPath(ctx, gitRepo, pipeline.MCPDir)
	if git.IsErrNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if !dir.IsDir() {
		return nil, nil
	}
	if size, err := treeSize(gitRepo, dir.ID); err != nil {
		return nil, err
	} else if size > maxMCPServerFiles*300 {
		return []MCPServerEntry{{Name: pipeline.MCPDir, Problem: fmt.Sprintf("%s/ holds over %d files", pipeline.MCPDir, maxMCPServerFiles)}}, nil
	}
	tes, err := dir.Tree(ctx, gitRepo).ListEntries(ctx, gitRepo)
	if err != nil {
		return nil, err
	}
	read := pipelineFileReader(ctx, gitRepo, commit)
	var servers []MCPServerEntry
	for _, te := range tes {
		name, ok := strings.CutSuffix(te.Name(), ".yaml")
		if !ok || te.IsDir() || !pipeline.IsMCPServerName(name) {
			continue
		}
		if len(servers) == maxMCPServerFiles {
			break
		}
		e := MCPServerEntry{Name: name}
		p := pipeline.MCPServerPath(name)
		if content, err := read(p); err != nil {
			e.Problem = fmt.Sprintf("%s can't be read: %v", p, err)
		} else if s, err := pipeline.ParseMCPServer(p, content); err != nil {
			e.Problem = err.Error()
		} else {
			e.Description = s.Description
		}
		servers = append(servers, e)
	}
	return servers, nil
}

// CICommitReader reads a CI repo's files at a commit, as the builder does; done closes the repository.
func CICommitReader(ctx context.Context, ciRepo *repo_model.Repository, commitSHA string) (read pipeline.Reader, done func(), err error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, ciRepo)
	if err != nil {
		return nil, nil, err
	}
	commit, err := gitRepo.GetCommit(ctx, commitSHA)
	if err != nil {
		closer.Close()
		return nil, nil, err
	}
	return pipelineFileReader(ctx, gitRepo, commit), func() { closer.Close() }, nil
}

// ListMCPTools lists a server's tools for the node editor, its file read at the editor's CI commit and its headers
// filled with the code repo's Actions secrets, the ones a top-level job of a run there gets. Lists are cached by the
// code repo, the url and the filled headers; anything the server says is masked before it's cached. A program server
// is started on the code repo's agent host as doer, who must allow it as the commit has it.
func ListMCPTools(ctx context.Context, doer *user_model.User, codeRepo, ciRepo *repo_model.Repository, read pipeline.Reader, serverName string) (*MCPToolList, error) {
	list := &MCPToolList{Server: serverName, Tools: []MCPToolView{}}
	p := pipeline.MCPServerPath(serverName)
	content, err := read(p)
	if errors.Is(err, util.ErrNotExist) {
		list.Error = p + " isn't at this commit"
		return list, nil
	} else if err != nil {
		return nil, err
	}
	server, err := pipeline.ParseMCPServer(p, content)
	if err != nil {
		list.Error = err.Error()
		return list, nil
	}
	if server.IsProgram() {
		tools, failure, err := listMCPProgram(ctx, doer, codeRepo, ciRepo, server, true)
		if err != nil {
			return nil, err
		}
		list.Tools, list.Error = withServer(serverName, tools), failure
		return list, nil
	}
	headers, values, missing, err := fillMCPHeaders(server, func() (map[string]string, error) { return codeRepoSecrets(ctx, codeRepo) })
	if err != nil {
		return nil, err
	}
	if missing != "" {
		list.Error = missingMCPSecret(p, missing, codeRepo)
		return list, nil
	}
	if server.SignIn == pipeline.SignInPerson {
		tools, failed, hint, err := listPersonalMCPTools(ctx, doer, codeRepo, ciRepo, server, headers, values, true)
		if err != nil {
			return nil, err
		}
		list.Tools, list.Error, list.Connect = withServer(serverName, tools), failed, hint
		return list, nil
	}
	key := mcpCacheKey(codeRepo.ID, server.URL, headers)
	if tools, ok := mcpToolCache.Get(key); ok {
		list.Tools = withServer(serverName, tools)
		return list, nil
	}
	tools, failed, _ := listMCPToolViews(ctx, server, headers, builtin.Mask(values...))
	if failed != "" {
		list.Error = failed
		return list, nil
	}
	mcpToolCache.Add(key, tools)
	list.Tools = withServer(serverName, tools)
	return list, nil
}

// listPersonalMCPTools lists a sign-in: person server's tools with the viewer's own connection, cached for the viewer
// only when cached. hint asks the viewer to connect when they haven't, or their connection needs reconnecting.
func listPersonalMCPTools(ctx context.Context, viewer *user_model.User, codeRepo, ciRepo *repo_model.Repository, server *pipeline.MCPServer, headers http.Header, values []string, cached bool) (tools []MCPToolView, failed string, hint *MCPConnectHint, err error) {
	cred, err := mcpPersonalToken(ctx, viewer, server.URL)
	for renewed := false; ; renewed = true {
		if nc, ok := errors.AsType[*MCPNotConnectedError](err); ok {
			hint = &MCPConnectHint{Server: server.Name, URL: nc.URL, Broken: nc.Reason != ""}
			if server.OAuth != nil {
				hint.CIRepoID, hint.CodeRepoID = ciRepo.ID, codeRepo.ID
			}
			failed = server.Name + " signs in with each person's own account, and you haven't connected it. Connect to see its tools and fields."
			if nc.Reason != "" {
				failed = fmt.Sprintf("%s signs in with each person's own account, and your connection needs reconnecting: %s.", server.Name, strings.TrimSuffix(nc.Reason, "."))
			}
			return nil, failed, hint, nil
		} else if err != nil {
			return nil, "", nil, err
		}
		headers.Set("Authorization", "Bearer "+cred.Token)
		key := mcpCacheKey(codeRepo.ID, fmt.Sprintf("%s\x00viewer %d", server.URL, viewer.ID), headers)
		if tools, ok := mcpToolCache.Get(key); ok && cached {
			return tools, "", nil, nil
		}
		var refused bool
		if tools, failed, refused = listMCPToolViews(ctx, server, headers, builtin.Mask(append(slices.Clone(values), cred.Token)...)); failed == "" {
			if cached {
				mcpToolCache.Add(key, tools)
			}
			return tools, "", nil, nil
		}
		if !refused || renewed {
			return nil, failed, nil, nil
		}
		cred, err = mcpPersonalTokenRefused(ctx, viewer, cred)
	}
}

func missingMCPSecret(file, secret string, codeRepo *repo_model.Repository) string {
	return fmt.Sprintf("%s uses secrets.%s, which %s doesn't have: add it to the code repo's or org's Actions secrets", file, secret, codeRepo.FullName())
}

// listMCPToolViews lists a server's tools by their bare names, sorted and masked, or says why it couldn't, masked too.
// refused says the server answered 401 to the session's start.
func listMCPToolViews(ctx context.Context, server *pipeline.MCPServer, headers http.Header, mask func(string) string) (tools []MCPToolView, failed string, refused bool) {
	listCtx, cancel := context.WithTimeout(ctx, mcpListTimeout)
	defer cancel()
	cs, refused, err := openMCPSession(listCtx, server, headers)
	if err != nil {
		return nil, mask(fmt.Sprintf("Anorak couldn't reach %s: %s", server.URL, mcpErrorText(err))), refused
	}
	defer cs.Close()
	seen := 0
	for t, err := range cs.Tools(listCtx, nil) {
		if err != nil {
			return nil, mask(fmt.Sprintf("Anorak couldn't list the tools of %s: %s", server.URL, mcpErrorText(err))), false
		}
		if seen++; seen > mcpMaxTools {
			return nil, fmt.Sprintf("%s lists over %d tools", server.Name, mcpMaxTools), false
		}
		if v, ok := mcpToolView(t, mask); ok {
			tools = append(tools, v)
		}
	}
	slices.SortFunc(tools, func(a, b MCPToolView) int { return strings.Compare(a.Name, b.Name) })
	return tools, "", false
}

// withServer names cached tools, stored by their bare names, as server.tool for the file that lists the server.
func withServer(server string, tools []MCPToolView) []MCPToolView {
	out := make([]MCPToolView, 0, len(tools))
	for _, t := range tools {
		name := server + "." + t.Name
		if t.Problem == "" {
			t.Problem = pipeline.CheckMCPToolName(name)
		}
		t.Name = name
		out = append(out, t)
	}
	return out
}

func mcpCacheKey(codeRepoID int64, url string, headers map[string][]string) string {
	h := sha256.New()
	fmt.Fprintf(h, "%d\x00%s\x00", codeRepoID, url)
	for _, k := range slices.Sorted(maps.Keys(headers)) {
		fmt.Fprintf(h, "%s\x00%s\x00", k, strings.Join(headers[k], "\x00"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// codeRepoSecrets are the Actions secrets of a code repo and its owner, as a top-level job of a run there gets them,
// without the run's token, which only a run has.
func codeRepoSecrets(ctx context.Context, repo *repo_model.Repository) (map[string]string, error) {
	owner, err := db.Find[secret_model.Secret](ctx, secret_model.FindSecretsOptions{OwnerID: repo.OwnerID})
	if err != nil {
		return nil, err
	}
	own, err := db.Find[secret_model.Secret](ctx, secret_model.FindSecretsOptions{RepoID: repo.ID})
	if err != nil {
		return nil, err
	}
	secrets := map[string]string{}
	for _, s := range append(owner, own...) {
		if pipeline.IsCallToken(s.Name) {
			continue
		}
		v, err := secret_module.DecryptSecret(setting.SecretKey, s.Data)
		if err != nil {
			log.Error("Unable to decrypt Actions secret %v %q, maybe SECRET_KEY is wrong: %v", s.ID, s.Name, err)
			continue
		}
		secrets[s.Name] = v
	}
	return secrets, nil
}

// mcpToolView is what the editor shows of a tool, masked; false for a tool whose name holds a secret.
func mcpToolView(t *mcp.Tool, mask func(string) string) (MCPToolView, bool) {
	if mask(t.Name) != t.Name {
		return MCPToolView{}, false
	}
	title := t.Title
	if title == "" && t.Annotations != nil {
		title = t.Annotations.Title
	}
	v := MCPToolView{Name: t.Name, Title: mask(title), Description: util.EllipsisDisplayString(mask(t.Description), maxMCPDescription), Write: isMCPWrite(t)}
	if secretFieldName(t.InputSchema, mask) {
		v.Fields, v.Problem = []pipeline.ToolField{}, "a field's name holds a secret"
	} else {
		v.Fields, v.Problem = mcpToolFields(maskedSchema(t.InputSchema, mask))
	}
	if t.OutputSchema != nil {
		v.Outputs = mcpToolOutputs(maskedSchema(t.OutputSchema, mask))
	}
	return v, true
}

// secretFieldName reports whether an input schema names a field, listed or required, with a secret.
func secretFieldName(schema any, mask func(string) string) bool {
	raw := maskedSchema(schema, func(s string) string { return s })
	props, _ := raw["properties"].(map[string]any)
	names := slices.Collect(maps.Keys(props))
	reqs, _ := raw["required"].([]any)
	for _, r := range reqs {
		if s, ok := r.(string); ok {
			names = append(names, s)
		}
	}
	return slices.ContainsFunc(names, func(n string) bool { return mask(n) != n })
}

// maskedSchema is a schema as JSON-decoded values, with the secrets masked in every text, names included.
func maskedSchema(schema any, mask func(string) string) map[string]any {
	b, err := json.Marshal(schema)
	if err != nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal([]byte(mask(string(b))), &m) != nil {
		return nil
	}
	return m
}

// mcpToolFields are the editor's fields for an inputSchema's properties, required ones first, with the types a tool
// node reads their values as. problem is set when the tool needs a field a tool node keeps for itself.
func mcpToolFields(schema map[string]any) (fields []pipeline.ToolField, problem string) {
	props, _ := schema["properties"].(map[string]any)
	var required []string
	reqs, _ := schema["required"].([]any)
	for _, r := range reqs {
		if s, ok := r.(string); ok && !slices.Contains(required, s) {
			required = append(required, s)
		}
	}
	for _, k := range nodeInputs {
		if slices.Contains(required, k) {
			problem = fmt.Sprintf("it needs a field named %s, which a tool node keeps for itself", k)
		}
	}
	names := slices.DeleteFunc(slices.Clone(required), func(n string) bool { _, ok := props[n]; return !ok })
	for _, n := range slices.Sorted(maps.Keys(props)) {
		if !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	fields = []pipeline.ToolField{}
	for _, n := range names {
		if slices.Contains(nodeInputs, n) {
			continue
		}
		prop := resolveSchemaRef(schema, props[n])
		f := pipeline.ToolField{Name: n, Required: slices.Contains(required, n)}
		f.Description, _ = prop["description"].(string)
		if f.Description == "" {
			f.Description, _ = prop["title"].(string)
		}
		switch schemaType(schema, props[n]) {
		case "string":
			f.Type = pipeline.InputString
			if enum, ok := prop["enum"].([]any); ok {
				for _, e := range enum {
					if s, isText := e.(string); isText {
						f.Choices = append(f.Choices, s)
					}
				}
				if len(f.Choices) > 0 {
					f.Type = pipeline.InputChoice
				}
			}
		case "integer", "number":
			f.Type = pipeline.InputNumber
		case "boolean":
			f.Type = pipeline.InputBoolean
		case "array":
			f.Type = pipeline.InputList
			f.Description = strings.TrimSpace(f.Description + " (texts separated by commas, or a JSON list)")
		default:
			f.Type = pipeline.InputText
			f.Description = strings.TrimSpace(f.Description + " (JSON)")
		}
		fields = append(fields, f)
	}
	return fields, problem
}

// resolveSchemaRef follows a property's own $refs to the schema that describes it.
func resolveSchemaRef(root map[string]any, prop any) map[string]any {
	for range 8 {
		m, _ := prop.(map[string]any)
		ref, ok := m["$ref"].(string)
		if !ok {
			return m
		}
		if prop, ok = schemaPointer(root, ref); !ok {
			return m
		}
	}
	return nil
}

// mcpToolOutputs are the outputs a tool node gets from a tool with this outputSchema: text, then each top-level field
// whose name an output can have.
func mcpToolOutputs(schema map[string]any) []string {
	outputs := []string{"text"}
	props, _ := schema["properties"].(map[string]any)
	for _, k := range slices.Sorted(maps.Keys(props)) {
		if k != "text" && outputName.MatchString(k) {
			outputs = append(outputs, k)
		}
	}
	return outputs
}
