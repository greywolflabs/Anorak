// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	secret_model "gitea.dev/models/secret"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/services/anorak/builtin"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
)

var (
	jsonNumber = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)
	outputName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)
)

// nodeInputs are the tool node's own inputs, which an MCP tool's fields can't take.
var nodeInputs = []string{"tool", "runs-as", "when-no-starter"}

// rawJSON is an argument object as Anorak wrote it, so numbers reach the server as written.
type rawJSON []byte

func (r rawJSON) MarshalJSON() ([]byte, error) { return r, nil }

// runMCP runs a tool node whose tool is an MCP server's, server.tool: one call over the server file's URL at the run's
// CI commit, or of the program it names on the code repo's agent host, as the person the node runs as. A write is
// reserved first and never repeated: the server can't say what an earlier attempt did.
func (e toolExecutor) runMCP(stop context.Context, job *builtin.Job, name string) (builtin.Result, error) {
	ctx := context.WithoutCancel(stop)
	if msg := pipeline.CheckMCPToolName(name); msg != "" {
		return nodeFailed(job, "tool: %s", msg)
	}
	res, err := anorak_model.GetNodeToolCall(ctx, job.Task.ID)
	switch {
	case err != nil:
		return builtin.Result{}, err
	case res != nil && res.Done:
		return storedToolResult(job, res)
	case res != nil:
		return finishMCPWrite(ctx, job, res, toolCallResult{Refused: name + " may already have run before Anorak stopped, so it isn't repeated"}, name)
	}
	run := job.Run
	file, err := nodeFile(ctx, job.Task.Job)
	if err != nil {
		return builtin.Result{}, err
	}
	actor, err := NodeActor(ctx, run, file, job.Task.Job.JobID)
	if err != nil {
		return runAsFailure(job, err)
	}
	if err := CheckToolActor(actor); err != nil {
		return runAsFailure(job, err)
	}

	serverName, toolName, _ := pipeline.SplitMCPToolName(name)
	server, failure := readMCPServer(ctx, e.readCIFile, run, serverName)
	if failure != "" {
		job.Log("Runs as %s", actor.Name)
		return nodeFailed(job, "%s", failure)
	}
	person := server.SignIn == pipeline.SignInPerson
	if !person {
		job.Log("Runs as %s", actor.Name)
	}
	if server.IsProgram() {
		return e.runMCPProgram(stop, job, name, actor, server)
	}
	listCtx, cancel := context.WithTimeout(ctx, mcpListTimeout)
	defer cancel()
	conn, dialed, err := dialServer(listCtx, run, job.Task, server, actor)
	if err != nil {
		return builtin.Result{}, err
	}
	if dialed.failed() {
		if person {
			job.Log("Runs as %s", actor.Name)
		}
		return nodeFailed(job, "%s", dialed.Text)
	}
	defer conn.cs.Close()
	if person {
		job.Log("%s", mcpUsesLine(actor, server))
	}
	cs, mask := conn.cs, conn.mask
	failed := func(format string, args ...any) (builtin.Result, error) {
		return nodeFailed(job, "%s", mask(fmt.Sprintf(format, args...)))
	}
	target := fmt.Sprintf("%s on %s", name, conn.server.URL)
	tool, err := findMCPTool(listCtx, cs, toolName)
	switch {
	case errors.Is(err, errNoMCPTool):
		return failed("%s has no tool %s", serverName, toolName)
	case err != nil:
		return failed("%s: Anorak couldn't list the server's tools: %s", target, mcpErrorText(err))
	}
	args, err := mcpArguments(name, tool.InputSchema, job.Inputs)
	if err != nil {
		return failed("%v", err)
	}

	if isMCPWrite(tool) {
		runID, err := anorakRunOf(ctx, run.ID)
		if err != nil {
			return builtin.Result{}, err
		}
		if res, err = anorak_model.ReserveNodeToolCall(ctx, &anorak_model.NodeToolCall{ActionsTaskID: job.Task.ID, RepoID: run.RepoID, ActorID: actor.ID, Tool: name, RunID: runID}); err != nil {
			return builtin.Result{}, err
		}
		return finishMCPWrite(ctx, job, res, callMCP(ctx, job, cs, name, toolName, args, mask), target)
	}
	stored := callMCP(ctx, job, cs, name, toolName, args, mask)
	if stored.Refused != "" {
		return nodeFailed(job, "%s", stored.Refused)
	}
	job.Log("%s: done", target)
	return builtin.Result{Status: actions_model.StatusSuccess, Outputs: stored.Outputs}, nil
}

// finishMCPWrite stores a write's outcome on its reservation, so a retry answers it instead of calling again.
func finishMCPWrite(ctx context.Context, job *builtin.Job, res *anorak_model.NodeToolCall, stored toolCallResult, target string) (builtin.Result, error) {
	b, err := json.Marshal(stored)
	if err != nil {
		return builtin.Result{}, err
	}
	if err := anorak_model.FinishNodeToolCall(ctx, res.ID, string(b), stored.Refused != ""); err != nil {
		return builtin.Result{}, err
	}
	if stored.Refused != "" {
		return nodeFailed(job, "%s", stored.Refused)
	}
	job.Log("%s: done", target)
	return builtin.Result{Status: actions_model.StatusSuccess, Outputs: stored.Outputs}, nil
}

// ciFileReader reads a file of the run's CI repo at its CI commit.
type ciFileReader func(ctx context.Context, run *actions_model.ActionRun, p string) ([]byte, error)

// mcpConn is a session with one of the run's MCP servers, and what hides the secrets its headers carry.
type mcpConn struct {
	server *pipeline.MCPServer
	cs     *mcp.ClientSession
	mask   func(string) string
}

// dialMCP opens a session with a server of the run's CI repo, as its file reads at the run's CI commit, as actor. The
// caller closes the session.
func dialMCP(ctx context.Context, read ciFileReader, run *actions_model.ActionRun, task *actions_model.ActionTask, serverName string, actor *user_model.User) (*mcpConn, mcpFailure, error) {
	server, failure := readMCPServer(ctx, read, run, serverName)
	if failure != "" {
		return nil, failureOf(failure), nil
	}
	if server.IsProgram() { // its agent host calls it, starting the program
		return nil, failureOf(pipeline.MCPServerPath(serverName) + " starts a program, which only the agent host calls"), nil
	}
	return dialServer(ctx, run, task, server, actor)
}

// readMCPServer reads a server of the run's CI repo, as its file reads at the run's CI commit. failure is why the node
// can't use it.
func readMCPServer(ctx context.Context, read ciFileReader, run *actions_model.ActionRun, serverName string) (*pipeline.MCPServer, string) {
	if read == nil {
		read = readRunCIFile
	}
	p := pipeline.MCPServerPath(serverName)
	content, err := read(ctx, run, p)
	if err != nil {
		return nil, fmt.Sprintf("Anorak couldn't read %s at the pipeline repo's commit %.10s: %v", p, run.WorkflowCommitSHA, err)
	}
	server, err := pipeline.ParseMCPServer(p, content)
	if err != nil {
		return nil, err.Error()
	}
	return server, ""
}

// dialServer opens a session with a server at its URL as actor: the headers filled with the node job's secrets and, for
// a sign-in: person server, actor's own connection (dialPersonal). A connection that can't serve the node puts it on
// actor's Home.
func dialServer(ctx context.Context, run *actions_model.ActionRun, task *actions_model.ActionTask, server *pipeline.MCPServer, actor *user_model.User) (*mcpConn, mcpFailure, error) {
	p, serverName := pipeline.MCPServerPath(server.Name), server.Name
	headers, values, missing, err := mcpHeaders(ctx, task, server)
	if err != nil {
		return nil, mcpFailure{}, err
	}
	if missing != "" {
		return nil, failureOf(fmt.Sprintf("%s uses secrets.%s, which this run doesn't have: add it to the code repo's or org's Actions secrets", p, missing)), nil
	}
	unreachable := func(mask func(string) string, err error) mcpFailure {
		return failureOf(mask(fmt.Sprintf("%s on %s: Anorak couldn't reach the server: %s", serverName, server.URL, mcpErrorText(err))))
	}
	if server.SignIn != pipeline.SignInPerson {
		mask := builtin.Mask(values...)
		cs, err := openMCP(ctx, server, headers)
		if err != nil {
			return nil, unreachable(mask, err), nil
		}
		return &mcpConn{server: server, cs: cs, mask: mask}, mcpFailure{}, nil
	}
	if actor == nil {
		return nil, failureOf(p + " signs in with each person's own connection, and this call runs as nobody"), nil
	}
	if run.Repo == nil {
		if err := run.LoadRepo(ctx); err != nil {
			return nil, mcpFailure{}, err
		}
	}
	conn, failure, err := dialPersonal(ctx, actor, server, run.Repo, headers, values, personalFailure)
	if err == nil && failure.Connection {
		addMCPConnectNeed(ctx, actor, server, task, failure.Text)
	}
	return conn, failure, err
}

// dialPersonal opens a session with a sign-in: person server as actor, with their own connection, whose token one 401
// renews once; headers hold the file's, and values their secrets. words says why the connection can't serve the call.
func dialPersonal(ctx context.Context, actor *user_model.User, server *pipeline.MCPServer, codeRepo *repo_model.Repository, headers http.Header, values []string, words personalWords) (*mcpConn, mcpFailure, error) {
	cred, failure, err := personalMCPCred(ctx, actor, server, codeRepo, words)
	if err != nil || failure.failed() {
		return nil, failure, err
	}
	tokens := slices.Clone(values)
	for renewed := false; ; renewed = true {
		tokens = append(tokens, cred.Token)
		mask := builtin.Mask(tokens...)
		headers.Set("Authorization", "Bearer "+cred.Token)
		cs, refused, err := openMCPSession(ctx, server, headers)
		switch {
		case err == nil:
			return &mcpConn{server: server, cs: cs, mask: mask}, mcpFailure{}, nil
		case !refused:
			return nil, failureOf(mask(fmt.Sprintf("%s on %s: Anorak couldn't reach the server: %s", server.Name, server.URL, mcpErrorText(err)))), nil
		case renewed:
			reason := "the server refused the sign-in"
			if err := globallock.LockAndDo(ctx, anorak_model.MCPConnectionLockKey(actor.ID, cred.Conn.URL), func(ctx context.Context) error {
				return markMCPBroken(ctx, cred.Conn, reason)
			}); err != nil {
				return nil, mcpFailure{}, err
			}
			return nil, words(actor, server, cred.Conn.URL, reason, ""), nil
		}
		next, err := mcpPersonalTokenRefused(ctx, actor, cred)
		if nc, ok := errors.AsType[*MCPNotConnectedError](err); ok {
			return nil, words(actor, server, nc.URL, nc.Reason, ""), nil
		} else if err != nil {
			return nil, mcpFailure{}, err
		}
		cred = next
	}
}

// mcpHeaders fills the server file's headers with the node job's own secrets, the values ${{ secrets.X }} gives its
// with:. values are the secrets it used; missing names one the job doesn't have.
func mcpHeaders(ctx context.Context, task *actions_model.ActionTask, server *pipeline.MCPServer) (headers http.Header, values []string, missing string, err error) {
	return fillMCPHeaders(server, func() (map[string]string, error) { return secret_model.GetSecretsOfTask(ctx, task, nil) })
}

// fillMCPHeaders fills the server file's headers with the secrets load gives, loaded only when a header uses one.
func fillMCPHeaders(server *pipeline.MCPServer, load func() (map[string]string, error)) (headers http.Header, values []string, missing string, err error) {
	filled, values, missing, err := fillMCPValues(server.Headers, load)
	if err != nil || missing != "" {
		return nil, nil, missing, err
	}
	headers = http.Header{}
	for _, h := range filled {
		headers.Set(h.Name, h.Value)
	}
	return headers, values, "", nil
}

// fillMCPValues fills headers' or environment variables' values with the secrets load gives, loaded only when one
// uses a secret. values are the secrets used; missing names one load doesn't give.
func fillMCPValues(entries []pipeline.MCPHeader, load func() (map[string]string, error)) (filled []pipeline.MCPHeader, values []string, missing string, err error) {
	var secrets map[string]string
	for _, h := range entries {
		names := pipeline.MCPSecrets(h.Value)
		if len(names) > 0 && secrets == nil {
			if secrets, err = load(); err != nil {
				return nil, nil, "", err
			}
		}
		for _, n := range names {
			v, ok := secrets[n]
			if !ok {
				v, ok = secrets[strings.ToUpper(n)] // Gitea stores secret names in upper case
			}
			if !ok || pipeline.IsCallToken(n) {
				return nil, nil, n, nil
			}
			values = append(values, v)
		}
		filled = append(filled, pipeline.MCPHeader{Name: h.Name, Value: pipeline.FillMCPHeader(h.Value, func(n string) string {
			if v, ok := secrets[n]; ok {
				return v
			}
			return secrets[strings.ToUpper(n)]
		})})
	}
	return filled, values, "", nil
}

// callMCP calls the tool once; anything it answers, or why it failed, comes back masked.
func callMCP(ctx context.Context, job *builtin.Job, cs *mcp.ClientSession, name, tool string, args []byte, mask func(string) string) toolCallResult {
	callCtx, cancel := context.WithTimeout(ctx, mcpCallTimeout)
	defer cancel()
	result, err := cs.CallTool(callCtx, &mcp.CallToolParams{Name: tool, Arguments: rawJSON(args)})
	if err != nil {
		return toolCallResult{Refused: mask(fmt.Sprintf("%s: the call failed: %s", name, mcpErrorText(err)))}
	}
	return mcpCallOutputs(job.Log, name, result, mask)
}

// mcpCallOutputs is a call's answer as the node's outputs, masked: its structured fields, and its text as text.
func mcpCallOutputs(logf func(format string, args ...any), name string, result *mcp.CallToolResult, mask func(string) string) toolCallResult {
	var texts []string
	skipped := 0
	for _, c := range result.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			texts = append(texts, t.Text)
		} else {
			skipped++
		}
	}
	text := strings.Join(texts, "\n\n")
	if result.IsError {
		if text == "" {
			text = "it gave no reason"
		}
		return toolCallResult{Refused: mask(name + " failed: " + text)}
	}
	if skipped > 0 {
		logf("Parts of the answer that aren't text skipped: %d", skipped)
	}
	outputs := map[string]string{}
	if fields, ok := result.StructuredContent.(map[string]any); ok {
		for _, k := range slices.Sorted(maps.Keys(fields)) {
			v := fields[k]
			switch {
			case v == nil:
			case mask(k) != k:
				logf("A result field skipped: its name holds a secret")
			case !outputName.MatchString(k):
				logf("%s", mask(fmt.Sprintf("result field %.40q skipped: an output name has letters, digits, - and _", k)))
			default:
				s, isText := v.(string)
				if !isText {
					b, err := json.Marshal(v)
					if err != nil {
						continue
					}
					s = string(b)
				}
				outputs[k] = mask(s)
			}
		}
	}
	if _, ok := outputs["text"]; !ok && len(texts) > 0 {
		outputs["text"] = mask(text)
	}
	return toolCallResult{Outputs: outputs}
}

// mcpArguments maps a tool node's with: onto the tool's arguments as the types its inputSchema gives each field, and
// checks them against that schema. A field left empty isn't given.
func mcpArguments(name string, inputSchema any, with map[string]string) ([]byte, error) {
	raw, err := json.Marshal(inputSchema)
	if err != nil {
		return nil, fmt.Errorf("%s: its input schema can't be read: %w", name, err)
	}
	var schema struct {
		Properties map[string]any `json:"properties"`
		Required   []string       `json:"required"`
	}
	var root any
	if err := json.Unmarshal(raw, &schema); err != nil {
		return nil, fmt.Errorf("%s: its input schema can't be read: %w", name, err)
	}
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("%s: its input schema can't be read: %w", name, err)
	}
	for _, k := range nodeInputs {
		if slices.Contains(schema.Required, k) {
			return nil, fmt.Errorf("%s needs a field named %s, which a tool node keeps for itself", name, k)
		}
	}
	args := map[string]rawJSON{}
	for k, v := range with {
		if slices.Contains(nodeInputs, k) || v == "" {
			continue
		}
		typ := "string" // a field the schema doesn't list: its additionalProperties decide
		if prop, ok := schema.Properties[k]; ok {
			typ = schemaType(root, prop)
		}
		if typ != "string" && strings.TrimSpace(v) == "" {
			continue
		}
		b, err := mcpArgument(typ, v)
		if err != nil {
			return nil, fmt.Errorf("%s: %s %w", name, k, err)
		}
		args[k] = b
	}
	b, err := json.MarshalDeterministic(args)
	if err != nil {
		return nil, err
	}
	if err := checkMCPSchema(raw, b); err != nil {
		if clash, ok := errors.AsType[*reservedFieldError](err); ok {
			return nil, fmt.Errorf("%s needs a field named %s, which a tool node keeps for itself", name, clash.field)
		}
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return b, nil
}

// mcpArgument reads one with: value as JSON of the field's type: strings as written, numbers and booleans as such, a
// list comma-separated unless it starts with [, and anything else as JSON text.
func mcpArgument(typ, s string) (rawJSON, error) {
	t := strings.TrimSpace(s)
	switch typ {
	case "string":
		return marshalRaw(s)
	case "integer", "number":
		if !jsonNumber.MatchString(t) {
			return nil, errors.New("must be a number")
		}
		return rawJSON(t), nil
	case "boolean":
		if t != "true" && t != "false" {
			return nil, errors.New("must be true or false")
		}
		return rawJSON(t), nil
	case "array":
		if !strings.HasPrefix(t, "[") {
			return marshalRaw(pipeline.ListItems(t))
		}
	}
	if !json.Valid([]byte(t)) {
		if typ == "array" {
			return nil, errors.New("must be a JSON list, or texts separated by commas")
		}
		return nil, errors.New(`must be JSON here, like {"key": "value"} or "text"`)
	}
	return rawJSON(t), nil
}

func marshalRaw(v any) (rawJSON, error) {
	b, err := json.Marshal(v)
	return rawJSON(b), err
}

// schemaType is a property's JSON type: its type, or the one type its anyOf or oneOf allow besides null; "" when it
// has none or several.
func schemaType(root, prop any) string {
	types := slices.DeleteFunc(schemaTypes(root, prop, 0), func(t string) bool { return t == "null" })
	slices.Sort(types)
	if types = slices.Compact(types); len(types) == 1 && types[0] != "" {
		return types[0]
	}
	return ""
}

// schemaTypes lists the types a schema allows, "" for a branch whose type it can't tell. It follows the schema's own
// $refs, as generated schemas give a field's type in $defs.
func schemaTypes(root, prop any, depth int) []string {
	m, _ := prop.(map[string]any)
	if ref, ok := m["$ref"].(string); ok && depth < 8 {
		if target, found := schemaPointer(root, ref); found {
			return schemaTypes(root, target, depth+1)
		}
		return []string{""}
	}
	switch t := m["type"].(type) {
	case string:
		return []string{t}
	case []any:
		var types []string
		for _, x := range t {
			s, _ := x.(string)
			types = append(types, s)
		}
		return types
	}
	var types []string
	for _, k := range []string{"anyOf", "oneOf"} {
		branches, _ := m[k].([]any)
		for _, b := range branches {
			types = append(types, schemaTypes(root, b, depth+1)...)
		}
	}
	all, _ := m["allOf"].([]any)
	for _, b := range all { // a branch without a type narrows nothing
		types = append(types, slices.DeleteFunc(schemaTypes(root, b, depth+1), func(t string) bool { return t == "" })...)
	}
	if len(types) == 0 {
		return []string{""}
	}
	return types
}

// schemaPointer finds a "#/..." reference inside the schema.
func schemaPointer(root any, ref string) (any, bool) {
	if ref == "#" {
		return root, true
	}
	rest, ok := strings.CutPrefix(ref, "#/")
	if !ok {
		return nil, false
	}
	node := root
	for part := range strings.SplitSeq(rest, "/") {
		m, isObject := node.(map[string]any)
		if !isObject {
			return nil, false
		}
		if node, ok = m[strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")]; !ok {
			return nil, false
		}
	}
	return node, true
}

// noSchemaLoader refuses every $ref outside the schema itself: a server's schema reads no file and no URL.
type noSchemaLoader struct{}

func (noSchemaLoader) Load(url string) (any, error) {
	return nil, fmt.Errorf("its input schema refers to %s, which Anorak doesn't load", url)
}

func checkMCPSchema(schema, args []byte) error {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schema))
	if err != nil {
		return err
	}
	c := jsonschema.NewCompiler()
	c.UseLoader(noSchemaLoader{})
	c.DefaultDraft(jsonschema.Draft2020)
	if err := c.AddResource("mem:///input-schema.json", doc); err != nil {
		return fmt.Errorf("its input schema can't be read: %w", err)
	}
	sch, err := c.Compile("mem:///input-schema.json")
	if err != nil {
		return fmt.Errorf("its input schema can't be read: %w", err)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(args))
	if err != nil {
		return err
	}
	var ve *jsonschema.ValidationError
	if err := sch.Validate(inst); errors.As(err, &ve) {
		if field := missingNodeInput(ve); field != "" {
			return &reservedFieldError{field: field}
		}
		return errors.New(schemaErrorText(ve))
	} else if err != nil {
		return err
	}
	return nil
}

type reservedFieldError struct{ field string }

func (e *reservedFieldError) Error() string { return "needs the field " + e.field }

// missingNodeInput is a tool node input the schema requires anywhere, such as through allOf or a $ref.
func missingNodeInput(ve *jsonschema.ValidationError) string {
	if r, ok := ve.ErrorKind.(*kind.Required); ok && len(ve.InstanceLocation) == 0 { // the arguments' own fields
		for _, m := range r.Missing {
			if slices.Contains(nodeInputs, m) {
				return m
			}
		}
	}
	for _, c := range ve.Causes {
		if m := missingNodeInput(c); m != "" {
			return m
		}
	}
	return ""
}

// schemaErrorText is a validation error's reasons on one line, without the schema's address.
func schemaErrorText(ve *jsonschema.ValidationError) string {
	var reasons []string
	for line := range strings.SplitSeq(ve.Error(), "\n") {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "-"))
		if line == "" || strings.HasPrefix(line, "jsonschema validation failed") {
			continue
		}
		reasons = append(reasons, strings.TrimPrefix(line, "at '': "))
	}
	if len(reasons) == 0 {
		return "the fields don't fit the tool's input schema"
	}
	return strings.Join(reasons, "; ")
}
