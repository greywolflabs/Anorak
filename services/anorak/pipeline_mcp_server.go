// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/pipeline"
)

// The builder's MCP servers: the files of mcp/, their form, and the nodes naming their tools
//.

// MCPServerFields is + Add server's form; an empty secret signs in with nothing.
type MCPServerFields struct {
	URL         string `json:"url"`
	Description string `json:"description"`
	Secret      string `json:"secret"`
}

// MCPServerMeta is what the file list needs of a server file in the changeset, as the server reads it.
type MCPServerMeta struct {
	Description string `json:"description,omitempty"`
	Problem     string `json:"problem,omitempty"`
}

// MCPServerMetaOf reads a server file draft's meta.
func MCPServerMetaOf(p string, content []byte) *MCPServerMeta {
	s, err := pipeline.ParseMCPServer(p, content)
	if err != nil {
		return &MCPServerMeta{Problem: err.Error()}
	}
	return &MCPServerMeta{Description: s.Description}
}

func newMCPServerDraft(p string, f MCPServerFields) (FileDraft, error) {
	content, err := pipeline.NewMCPServer(strings.TrimSpace(f.URL), strings.TrimSpace(f.Description), strings.TrimSpace(f.Secret))
	if err != nil {
		return FileDraft{}, &ChangesetError{Message: err.Error()}
	}
	if _, err := pipeline.ParseMCPServer(p, content); err != nil {
		return FileDraft{}, &ChangesetError{Message: mcpProblem(err)}
	}
	return FileDraft{Op: "create", Content: string(content), Server: MCPServerMetaOf(p, content)}, nil
}

// mcpProblem is a parse error without the file's path, for a form that already names it.
func mcpProblem(err error) string {
	if e, ok := errors.AsType[*pipeline.MCPServerError](err); ok {
		return e.Message
	}
	return err.Error()
}

// MCPHeaderRow is a header as the form's row shows it: its text, then the secret that ends it. Raw is a value the row
// can't show, which only the YAML edits.
type MCPHeaderRow struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Text   string `json:"text"`
	Secret string `json:"secret"`
	Raw    bool   `json:"raw,omitempty"`
}

// MCPServerView is a server file as its page shows it; Problem says why it doesn't parse, and then the page opens on
// its YAML.
type MCPServerView struct {
	Name        string         `json:"name"`
	URL         string         `json:"url"`
	Description string         `json:"description"`
	Headers     []MCPHeaderRow `json:"headers"`
	Command     string         `json:"command,omitempty"`
	Args        []string       `json:"args"`
	ArgsRaw     bool           `json:"args_raw,omitempty"` // an argument the form's lines can't show: empty, spaces at an end, a line break
	Env         []MCPHeaderRow `json:"env"`
	SignIn      string         `json:"sign_in,omitempty"` // person: each person's own connection
	ClientID    string         `json:"client_id,omitempty"`
	SecretFrom  string         `json:"secret_from,omitempty"` // the Actions secret holding the app's client secret
	Problem     string         `json:"problem,omitempty"`
}

func mcpRows(values []pipeline.MCPHeader) []MCPHeaderRow {
	rows := []MCPHeaderRow{}
	for _, h := range values {
		text, secret, ok := pipeline.SplitMCPHeader(h.Value)
		rows = append(rows, MCPHeaderRow{Name: h.Name, Value: h.Value, Text: text, Secret: secret, Raw: !ok})
	}
	return rows
}

// BuildMCPServerView reads a server file's content as its page shows it.
func BuildMCPServerView(p string, content []byte) *MCPServerView {
	v := &MCPServerView{Name: fileStem(p), Headers: []MCPHeaderRow{}, Args: []string{}, Env: []MCPHeaderRow{}}
	s, err := pipeline.ParseMCPServer(p, content)
	if err != nil {
		v.Problem = err.Error()
		return v
	}
	v.URL, v.Description, v.Command = s.URL, s.Description, s.Command
	v.Headers, v.Env, v.SignIn = mcpRows(s.Headers), mcpRows(s.Env), s.SignIn
	if s.OAuth != nil {
		v.ClientID, v.SecretFrom = s.OAuth.ClientID, s.OAuth.ClientSecret
	}
	if s.Args != nil {
		v.Args = s.Args
	}
	v.ArgsRaw = slices.ContainsFunc(v.Args, func(a string) bool { return a == "" || strings.TrimSpace(a) != a || strings.Contains(a, "\n") })
	return v
}

// MCPServerEditOp is one edit of the server page's form.
type MCPServerEditOp struct {
	Op     string   `json:"op"`              // set_field, remove_field, set_args, set_header/env, remove_header/env, rename_header/env, set_sign_in or set_oauth
	Field  string   `json:"field,omitempty"` // set_field: url, command or description; remove_field: any key
	Name   string   `json:"name,omitempty"`  // the header or variable
	Value  string   `json:"value,omitempty"` // set_field's value, set_header's or set_env's text
	Values []string `json:"values,omitempty"`
	Secret string   `json:"secret,omitempty"`
	To     string   `json:"to,omitempty"` // a rename's new name
}

func (op MCPServerEditOp) field() string {
	switch {
	case op.Op == "set_field" || op.Op == "remove_field":
		return op.Field
	case op.Op == "set_args":
		return "args"
	case op.Op == "set_sign_in":
		return "sign-in"
	case op.Op == "set_oauth":
		return "oauth"
	case strings.HasSuffix(op.Op, "_env"):
		return "env." + op.Name
	}
	return "headers." + op.Name
}

func checkSecretName(secret string) error {
	if secret != "" && !pipeline.IsMCPSecretName(secret) {
		return fmt.Errorf("%q isn't a secret name: letters, digits and _, not starting with a digit", secret)
	}
	return nil
}

// MCPEditError is a form edit refused, with the field the page shows it on.
type MCPEditError struct{ Field, Message string }

func (e *MCPEditError) Error() string { return e.Message }

// ApplyMCPServerEdits applies the form's edits to a server file in order, each spliced into the text so the rest stays
// as written, and reads the result once: the file in between may be invalid, as when a secret header goes before the
// url turns https.
func ApplyMCPServerEdits(p string, content []byte, ops []MCPServerEditOp) ([]byte, error) {
	if len(ops) > MaxNodeEditOps {
		return nil, fmt.Errorf("at most %d edits at once", MaxNodeEditOps)
	}
	if len(ops) == 0 {
		return content, nil
	}
	for _, op := range ops {
		var err error
		switch op.Op {
		case "set_field":
			content, err = pipeline.SetMCPServerField(content, op.Field, strings.TrimSpace(op.Value))
		case "remove_field":
			content, err = pipeline.RemoveMCPServerKey(content, op.Field)
		case "set_args":
			content, err = pipeline.SetMCPArgs(content, op.Values)
		case "set_header":
			if err = checkSecretName(op.Secret); err == nil {
				content, err = pipeline.SetMCPHeader(content, op.Name, pipeline.MCPHeaderValue(strings.TrimSpace(op.Value), op.Secret))
			}
		case "set_env":
			if err = checkSecretName(op.Secret); err == nil {
				content, err = pipeline.SetMCPEnv(content, op.Name, pipeline.MCPHeaderValue(strings.TrimSpace(op.Value), op.Secret))
			}
		case "remove_header":
			content, err = pipeline.RemoveMCPHeader(content, op.Name)
		case "remove_env":
			content, err = pipeline.RemoveMCPEnv(content, op.Name)
		case "rename_header":
			content, err = pipeline.RenameMCPHeader(content, op.Name, op.To)
		case "rename_env":
			content, err = pipeline.RenameMCPEnv(content, op.Name, op.To)
		case "set_sign_in": // value person: each person's own connection; "": the headers sign in
			content, err = pipeline.SetMCPSignIn(content, op.Value == pipeline.SignInPerson)
		case "set_oauth":
			if err = checkSecretName(op.Secret); err == nil {
				content, err = pipeline.SetMCPOAuth(content, strings.TrimSpace(op.Value), op.Secret)
			}
		default:
			err = fmt.Errorf("unknown edit %q", op.Op)
		}
		if err != nil {
			return nil, &MCPEditError{Field: op.field(), Message: err.Error()}
		}
	}
	if _, err := pipeline.ParseMCPServer(p, content); err != nil {
		field := ops[len(ops)-1].field()
		if e, ok := errors.AsType[*pipeline.MCPServerError](err); ok && e.Field != "" {
			field = e.Field
		}
		return nil, &MCPEditError{Field: field, Message: mcpProblem(err)}
	}
	return content, nil
}

// mcpRef is a field naming MCP tools: a tool node's tool, an agent node's tools, or the input of a custom agent node, or
// of its node file, that its tools read.
type mcpRef struct {
	File  string
	Node  string // the pipeline file's node, "" for a node file's own fields
	Field string // with.<key> of the node; runs.with.<key> or inputs.<id>.default of a node file
	Value string
	Kind  pipeline.Kind // what it runs as: tool or agent
	// Unknown says why a name here can't be told a use or not: a node that can't hold it, or a node file that doesn't read
	Unknown string
}

var inputRead = regexp.MustCompile(`\$\{\{\s*inputs\.([A-Za-z_][A-Za-z0-9_-]*)\s*\}\}`)

// scalarWith is key's text in es, "" when it's missing or isn't text.
func scalarWith(es []pipeline.Entry, key string) string {
	i := slices.IndexFunc(es, func(e pipeline.Entry) bool { return e.Key == key })
	if i < 0 || es[i].Value.Kind != pipeline.ValueScalar {
		return ""
	}
	return es[i].Value.Scalar
}

// withText is key's text in es; listed says it's a YAML list, whose items are joined, which Actions refuses in with:.
func withText(es []pipeline.Entry, key string) (v string, listed bool) {
	i := slices.IndexFunc(es, func(e pipeline.Entry) bool { return e.Key == key })
	if i < 0 || es[i].Value.Kind != pipeline.ValueList {
		return scalarWith(es, key), false
	}
	var items []string
	for _, it := range es[i].Value.List {
		items = append(items, it.Scalar)
	}
	return strings.Join(items, ", "), true
}

// agentToolInputs are the inputs of an agent node file that its tools read, whose values name tools too; listed says its
// tools are a YAML list, which Actions refuses, so those values can't be rewritten.
func agentToolInputs(nf *pipeline.NodeFile) (ids []string, listed bool) {
	tools, listed := withText(nf.With, "tools")
	if nf.Kind == pipeline.KindAgent {
		for _, m := range inputRead.FindAllStringSubmatch(tools, -1) {
			ids = append(ids, m[1])
		}
	}
	return ids, listed
}

// listedTools is why a value an agent node file's listed tools read can't be rewritten.
func listedTools(nodeFile string) string {
	return nodeFile + " writes runs.with.tools as a YAML list, which Actions doesn't take: write it comma-separated first"
}

// mcpScan is every MCP tool name of the pipeline and node files, and the files whose names can't be read.
type mcpScan struct {
	refs       []mcpRef
	tooLarge   []string
	unreadable map[string][]byte // files that don't parse, by path
}

// scanMCPRefs reads every field naming MCP tools in files, skipping the paths skip says.
func scanMCPRefs(files map[string][]byte, tooLarge []string, skip func(string) bool) *mcpScan {
	s := &mcpScan{tooLarge: slices.DeleteFunc(slices.Clone(tooLarge), skip), unreadable: map[string][]byte{}}
	add := func(r mcpRef) {
		if len(pipeline.MCPServersIn(r.Value)) > 0 {
			s.refs = append(s.refs, r)
		}
	}
	addWith := func(r mcpRef, es []pipeline.Entry, key string) {
		v, listed := withText(es, key)
		r.Value = v
		if listed && r.Unknown == "" {
			r.Unknown = fmt.Sprintf("%s writes %s as a YAML list, which Actions doesn't take: write it comma-separated first", r.File, r.Field)
		}
		add(r)
	}
	nodeFiles := map[string]*pipeline.NodeFile{} // every one, as a custom node in a file still scanned reads it
	for _, p := range slices.Sorted(maps.Keys(files)) {
		if !pipeline.IsNodeFilePath(p) {
			continue
		}
		nf, err := pipeline.ParseNodeFile(p, files[p])
		if err != nil {
			if !skip(p) {
				s.unreadable[p] = files[p]
			}
			continue
		}
		nodeFiles[p] = nf
		if skip(p) {
			continue
		}
		switch nf.Kind {
		case pipeline.KindTool:
			addWith(mcpRef{File: p, Field: "runs.with.tool", Kind: nf.Kind}, nf.With, "tool")
		case pipeline.KindAgent:
			addWith(mcpRef{File: p, Field: "runs.with.tools", Kind: nf.Kind}, nf.With, "tools")
			ids, listed := agentToolInputs(nf)
			for _, id := range ids {
				if in, ok := nf.Input(id); ok {
					r := mcpRef{File: p, Field: "inputs." + id + ".default", Value: in.Default, Kind: nf.Kind}
					if listed {
						r.Unknown = listedTools(p)
					}
					add(r)
				}
			}
		}
	}
	for _, p := range slices.Sorted(maps.Keys(files)) {
		if skip(p) || !pipeline.IsPipelinePath(p) {
			continue
		}
		if jobs, err := pipeline.HasJobs(files[p]); err == nil && !jobs {
			continue // a config file, no workflow
		}
		g, err := pipeline.ParseGraph(p, files[p])
		if g == nil || err != nil {
			s.unreadable[p] = files[p]
			continue
		}
		for _, n := range g.Nodes {
			switch n.Kind {
			case pipeline.KindTool:
				addWith(mcpRef{File: p, Node: n.ID, Field: "with.tool", Kind: n.Kind}, n.With, "tool")
			case pipeline.KindAgent:
				addWith(mcpRef{File: p, Node: n.ID, Field: "with.tools", Kind: n.Kind}, n.With, "tools")
			case pipeline.KindCustom:
				nf := nodeFiles[n.Uses]
				if nf == nil {
					for _, e := range n.With {
						addWith(mcpRef{File: p, Node: n.ID, Field: "with." + e.Key, Unknown: fmt.Sprintf("%s uses %s in node %s, which can't be read, so its %s may name these tools: fix it first", p, n.Uses, n.ID, e.Key)}, n.With, e.Key)
					}
					continue
				}
				ids, listed := agentToolInputs(nf)
				for _, id := range ids {
					r := mcpRef{File: p, Node: n.ID, Field: "with." + id, Kind: nf.Kind}
					if listed {
						r.Unknown = listedTools(n.Uses)
					}
					addWith(r, n.With, id)
				}
			case pipeline.KindJob:
				for _, st := range n.Steps {
					if _, ok := pipeline.BuiltinKind(st.Uses); !ok {
						continue
					}
					for _, key := range []string{"tool", "tools"} {
						addWith(mcpRef{File: p, Node: n.ID, Field: "with." + key, Unknown: fmt.Sprintf("%s names these tools in node %s, which isn't a node of its own: fix it first", p, n.ID)}, st.With, key)
					}
				}
			}
		}
	}
	return s
}

// users are the fields naming server's tools and, in unknown, each file that may name them but can't be checked.
func (s *mcpScan) users(server string) (refs []mcpRef, unknown []ProposalFinding) {
	for _, p := range s.tooLarge {
		unknown = append(unknown, ProposalFinding{File: p, Message: fmt.Sprintf("%s is too large to check whether it uses the MCP server %s: fix it first", p, server)})
	}
	mention := regexp.MustCompile(`(?:^|[^A-Za-z0-9_.-])` + regexp.QuoteMeta(server) + `\.[A-Za-z0-9_-]`)
	for _, p := range slices.Sorted(maps.Keys(s.unreadable)) {
		if mention.Match(s.unreadable[p]) {
			unknown = append(unknown, ProposalFinding{File: p, Message: fmt.Sprintf("%s can't be read whole, so it may use the MCP server %s: fix it first", p, server)})
		}
	}
	for _, r := range s.refs {
		switch {
		case !slices.Contains(pipeline.MCPServersIn(r.Value), server):
		case r.Unknown != "":
			unknown = append(unknown, ProposalFinding{File: r.File, Node: r.Node, Message: r.Unknown})
		default:
			refs = append(refs, r)
		}
	}
	return refs, unknown
}

// callers are refs as the nodes and node files they're in, one each.
func mcpCallers(refs []mcpRef) []FileCaller {
	var out []FileCaller
	for _, r := range refs {
		c := FileCaller{File: r.File, Node: r.Node}
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

// mcpServerUsers lists the nodes and node files naming the tools of the server file at target, skipping the paths skip
// says. It fails closed: a file that may name them but can't be checked refuses.
func mcpServerUsers(files map[string][]byte, tooLarge []string, target string, skip func(string) bool) ([]FileCaller, []mcpRef, error) {
	refs, unknown := scanMCPRefs(files, tooLarge, skip).users(fileStem(target))
	if len(unknown) > 0 {
		return nil, nil, &ChangesetError{Message: unknown[0].Message}
	}
	return mcpCallers(refs), refs, nil
}

// renameMCPServerRefs points refs, all in one file, from one server's tools to another's.
func renameMCPServerRefs(content []byte, refs []mcpRef, from, to string) ([]byte, error) {
	for _, r := range refs {
		v := pipeline.RenameMCPServerIn(r.Value, from, to)
		var err error
		switch id, isInput := strings.CutPrefix(r.Field, "inputs."); {
		case r.Node != "":
			content, err = pipeline.SetField(content, r.Node, r.Field, v)
		case isInput:
			content, err = pipeline.SetNodeFileInput(content, strings.TrimSuffix(id, ".default"), "default", v, nil)
		default:
			content, err = pipeline.SetNodeFileField(content, r.Field, v)
		}
		if err != nil {
			where := r.Field
			if r.Node != "" {
				where = "node " + r.Node + "'s " + r.Field
			}
			return nil, &ChangesetError{Message: fmt.Sprintf("%s names %s tools in %s, which can't be changed: %v", r.File, from, where, err)}
		}
	}
	return content, nil
}

// MCPServerUse is a node or node file naming a server's tools, as Used by lists it.
type MCPServerUse struct {
	File  string   `json:"file"`
	Node  string   `json:"node,omitempty"` // "" for a node file
	Kind  string   `json:"kind"`
	Tools []string `json:"tools"`
}

// ListMCPServerUsers lists the nodes and node files of a commit, with a changeset's other files on top, naming a server's
// tools. unknown says why the list may be short: a file that may name them but can't be checked.
func ListMCPServerUsers(ctx context.Context, ciRepo *repo_model.Repository, commitSHA, server string, overlay map[string]FileDraft) (uses []MCPServerUse, unknown string, err error) {
	uses = []MCPServerUse{}
	files, tooLarge, err := effectiveFiles(ctx, ciRepo, commitSHA, overlay)
	if refused, ok := errors.AsType[*ChangesetError](err); ok {
		return uses, refused.Message, nil
	} else if err != nil {
		return nil, "", err
	}
	refs, unknowns := scanMCPRefs(files, tooLarge, func(string) bool { return false }).users(server)
	if len(unknowns) > 0 {
		unknown = unknowns[0].Message
	}
	for _, r := range refs {
		i := slices.IndexFunc(uses, func(u MCPServerUse) bool { return u.File == r.File && u.Node == r.Node })
		if i < 0 {
			uses = append(uses, MCPServerUse{File: r.File, Node: r.Node, Kind: string(r.Kind), Tools: []string{}})
			i = len(uses) - 1
		}
		for _, item := range pipeline.ListItems(r.Value) {
			if s, _, _ := pipeline.SplitMCPToolName(item); s == server && !slices.Contains(uses[i].Tools, item) {
				uses[i].Tools = append(uses[i].Tools, item)
			}
		}
	}
	return uses, unknown, nil
}

// MCPServerSummary is a server file as the builder's list shows it: UsedBy counts the nodes and node files naming its
// tools at the commit, at least that many when UsedUnknown.
type MCPServerSummary struct {
	Name        string
	Path        string
	Description string
	Problem     string
	UsedBy      int
	UsedUnknown bool
}

// ListMCPServerSummaries lists the commit's server files with how many nodes use each.
func ListMCPServerSummaries(ctx context.Context, ciRepo *repo_model.Repository, commitSHA string) ([]MCPServerSummary, error) {
	servers, err := ListMCPServers(ctx, ciRepo, commitSHA)
	if err != nil || len(servers) == 0 {
		return nil, err
	}
	files, tooLarge, err := effectiveFiles(ctx, ciRepo, commitSHA, nil)
	capped := false
	if _, ok := errors.AsType[*ChangesetError](err); ok {
		capped = true
	} else if err != nil {
		return nil, err
	}
	scan := scanMCPRefs(files, tooLarge, func(string) bool { return false })
	out := make([]MCPServerSummary, 0, len(servers))
	for _, s := range servers {
		sum := MCPServerSummary{Name: s.Name, Path: pipeline.MCPServerPath(s.Name), Description: s.Description, Problem: s.Problem, UsedUnknown: capped}
		if !capped {
			refs, unknown := scan.users(s.Name)
			sum.UsedBy, sum.UsedUnknown = len(mcpCallers(refs)), len(unknown) > 0
		}
		out = append(out, sum)
	}
	return out, nil
}
