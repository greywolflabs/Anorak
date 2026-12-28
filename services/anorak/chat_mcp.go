// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"

	anorak_model "gitea.dev/models/anorak"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A person's chat tasks call the MCP servers they connected: the
// server lists and calls them as the task's driver, with the driver's own token, which never reaches the agent host. A
// write runs only as the driver's answer for their connected services allows, and once at most.

const maxEngineToolName = 64 // Claude's limit, with the engines' prefix, which Codex keeps to as well

var (
	errChatMCPTurn      = agentErr(http.StatusForbidden, "refused", "only a person's own planning or build turn uses their connected services")
	errChatMCPKeyReused = agentErr(http.StatusUnprocessableEntity, "invalid", "this call's key was given for another call")
	chatMCPSlugJunk     = regexp.MustCompile(`[^a-z0-9]+`)
)

// chatMCPTurn reports whether the turn may use its driver's connections: a planning or build turn of a person's task,
// which runs as its driver, with the driver's own account.
func chatMCPTurn(task *anorak_model.AgentTask, turn *anorak_model.AgentTurn, driverID int64) bool {
	return (turn.Mode == agent.PhasePlan || turn.Mode == agent.PhaseBuild) && task.NodeRunID == 0 && task.DriverID == driverID &&
		turn.Identity.DriverID == driverID && turn.Identity.CredentialOwnerID == driverID
}

// chatMCPConnections are the person's connections their chat tasks use, oldest first, so their tools keep their names.
func chatMCPConnections(ctx context.Context, ownerID int64) ([]*anorak_model.MCPConnection, error) {
	conns, err := anorak_model.ListMCPConnections(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	conns = slices.DeleteFunc(conns, func(c *anorak_model.MCPConnection) bool { return c.ChatOff })
	slices.SortFunc(conns, func(a, b *anorak_model.MCPConnection) int { return cmp.Compare(a.ID, b.ID) })
	return conns, nil
}

// leasePersonalMCP is the lease's PersonalMCP.
func leasePersonalMCP(ctx context.Context, task *anorak_model.AgentTask, turn *anorak_model.AgentTurn) (bool, error) {
	if !chatMCPTurn(task, turn, turn.Identity.DriverID) {
		return false, nil
	}
	conns, err := chatMCPConnections(ctx, turn.Identity.DriverID)
	return len(conns) > 0, err
}

// chatMCPSlugs name each connection in its tools' names: its name in lowercase letters, digits and -, the older one
// keeping it on a clash and the newer taking -2, -3 and so on.
func chatMCPSlugs(conns []*anorak_model.MCPConnection) map[int64]string {
	slugs, used := make(map[int64]string, len(conns)), map[string]bool{}
	for _, c := range conns {
		base := strings.Trim(chatMCPSlugJunk.ReplaceAllString(strings.ToLower(c.Name), "-"), "-")
		if len(base) > 20 {
			base = strings.TrimRight(base[:20], "-")
		}
		base = cmp.Or(base, "mcp")
		slug := base
		for n := 2; used[slug]; n++ {
			slug = fmt.Sprintf("%s-%d", base, n)
		}
		used[slug], slugs[c.ID] = true, slug
	}
	return slugs
}

func chatMCPServer(conn *anorak_model.MCPConnection, slug string) *pipeline.MCPServer {
	return &pipeline.MCPServer{Name: slug, URL: conn.URL, SignIn: pipeline.SignInPerson}
}

// chatPersonalFailure words a person's connection that can't serve their chat task, for them.
func chatPersonalFailure(_ *user_model.User, server *pipeline.MCPServer, url, reason, fix string) mcpFailure {
	var first string
	switch {
	case reason == "":
		first = fmt.Sprintf("You haven't connected %s (%s).", server.Name, url)
	case fix == "":
		first = fmt.Sprintf("Your %s connection (%s) needs reconnecting: %s.", server.Name, url, strings.TrimSuffix(reason, "."))
	default:
		first = fmt.Sprintf("Your %s connection (%s) can't be used: %s, so %s.", server.Name, url, reason, fix)
	}
	return mcpFailure{Text: first + "\nConnect it in Settings → AI → Agents: " + MCPConnectLink() + ", then ask again.", Connection: true}
}

// AgentLeasePersonalMCP lists the tools of the attempt's driver's connections as their servers describe them now,
// masked, and why any can't be used; a planning turn gets the read-only ones.
func AgentLeasePersonalMCP(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64) (*agent.PersonalMCPListing, error) {
	d, err := leaseTurnDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	if !chatMCPTurn(d.task, d.turn, d.driver.ID) {
		return nil, errChatMCPTurn
	}
	conns, err := chatMCPConnections(ctx, d.driver.ID)
	if err != nil {
		return nil, err
	}
	slugs := chatMCPSlugs(conns)
	type listed struct {
		tools []agent.PersonalMCPTool
		note  string
		err   error
	}
	results := make([]listed, len(conns))
	var wg sync.WaitGroup
	for i, c := range conns {
		wg.Go(func() {
			r := &results[i]
			r.tools, r.note, r.err = listChatMCP(ctx, d.driver, c, slugs[c.ID], d.turn.Mode == agent.PhasePlan)
		})
	}
	wg.Wait()
	listing := &agent.PersonalMCPListing{Tools: []agent.PersonalMCPTool{}, ConnectURL: MCPConnectLink()}
	for i, r := range results {
		if r.err != nil {
			return nil, r.err
		}
		if len(listing.Tools)+len(r.tools) > agent.MaxPersonalMCPTools {
			listing.Unavailable = append(listing.Unavailable, fmt.Sprintf("%s (%s) is left out: with its %d tools, this task would offer over %d tools of connected services. Switch off \"Use in chat tasks\" for a service you don't need here, in Settings → AI → Agents: %s",
				slugs[conns[i].ID], conns[i].URL, len(r.tools), agent.MaxPersonalMCPTools, MCPConnectLink()))
			continue
		}
		listing.Tools = append(listing.Tools, r.tools...)
		if r.note != "" {
			listing.Unavailable = append(listing.Unavailable, r.note)
		}
	}
	return listing, nil
}

// listChatMCP lists a connection's tools, as actor, or says why it can't; note also names tools left out.
func listChatMCP(ctx context.Context, actor *user_model.User, conn *anorak_model.MCPConnection, slug string, readsOnly bool) ([]agent.PersonalMCPTool, string, error) {
	server := chatMCPServer(conn, slug)
	if conn.Status == anorak_model.MCPConnectionBroken {
		return nil, chatPersonalFailure(actor, server, conn.URL, cmp.Or(conn.BrokenReason, "the service stopped accepting the sign-in"), "").Text, nil
	}
	ctx, cancel := context.WithTimeout(ctx, mcpListTimeout)
	defer cancel()
	mc, failure, err := dialPersonal(ctx, actor, server, nil, http.Header{}, nil, chatPersonalFailure)
	if err != nil || failure.failed() {
		return nil, failure.Text, err
	}
	defer mc.cs.Close()
	var tools []agent.PersonalMCPTool
	skipped, seen := 0, 0
	for t, err := range mc.cs.Tools(ctx, nil) {
		if err != nil {
			return nil, mc.mask(fmt.Sprintf("%s (%s): Anorak couldn't list its tools: %s", slug, conn.URL, mcpErrorText(err))), nil
		}
		if seen++; seen > mcpMaxTools {
			return nil, fmt.Sprintf("%s (%s) lists over %d tools, which Anorak doesn't offer", slug, conn.URL, mcpMaxTools), nil
		}
		write := isMCPWrite(t)
		if write && readsOnly {
			continue
		}
		name := agent.PersonalMCPName(slug, t.Name)
		_, isObject := t.InputSchema.(map[string]any)
		schema, schemaErr := maskedJSON(t.InputSchema, mc.mask)
		if pipeline.CheckMCPToolName(slug+"."+t.Name) != "" || len(pipeline.MCPEnginePrefix+name) > maxEngineToolName || !isObject || schemaErr != nil {
			skipped++
			continue
		}
		tools = append(tools, agent.PersonalMCPTool{
			NodeToolSpec: agent.NodeToolSpec{Name: name, Description: chatMCPDescription(slug, t, write, mc.mask), InputSchema: schema, Write: write},
			Connection:   conn.ID, Tool: t.Name,
		})
	}
	note := ""
	if skipped > 0 {
		note = fmt.Sprintf("%s (%s): %d of its tools are left out, as their names are too long or use characters a tool name can't, or they have no input schema", slug, conn.URL, skipped)
	}
	return tools, note, nil
}

func chatMCPDescription(slug string, t *mcp.Tool, write bool, mask func(string) string) string {
	desc := strings.TrimSpace(cmp.Or(mask(t.Description), "The tool "+t.Name+".")) + "\n\nA tool of " + slug +
		", a service the person whose turn this is connected with their own account: Anorak calls it as them, and what it refuses comes back as this tool's error."
	if write {
		desc += " Each call writes once: call it again only to write again."
	}
	return desc
}

// chatMCPConnection is the driver's connection a call names, as long as it's still theirs, shown and used in chat
// tasks; refused says why it isn't, for the agent to tell them.
func chatMCPConnection(ctx context.Context, driver *user_model.User, id int64, slug string) (*anorak_model.MCPConnection, string, error) {
	conn, err := anorak_model.GetMCPConnectionByID(ctx, id)
	if err != nil {
		return nil, "", err
	}
	switch {
	case conn == nil || conn.OwnerID != driver.ID || !conn.Shown():
		return nil, fmt.Sprintf("This tool belongs to a %s connection you don't have (any more): it may have been disconnected, or the task was taken over. Connect it in Settings → AI → Agents: %s, then ask again.", slug, MCPConnectLink()), nil
	case conn.ChatOff:
		return nil, fmt.Sprintf("You switched off \"Use in chat tasks\" for %s (%s). Switch it on in Settings → AI → Agents: %s, then ask again.", slug, conn.URL, MCPConnectLink()), nil
	case conn.Status == anorak_model.MCPConnectionBroken:
		return nil, chatPersonalFailure(driver, chatMCPServer(conn, slug), conn.URL, cmp.Or(conn.BrokenReason, "the service stopped accepting the sign-in"), "").Text, nil
	}
	return conn, "", nil
}

// AgentLeasePersonalMCPCall answers a call of a personal MCP tool, name, as the attempt's driver, with the connection the
// call names, and the tool as its server describes it now: a write runs only as the driver's answer for their
// connected services allows, reserved under the call's key first. A retry of the key, or the same call again from a
// later attempt of the turn, answers what the write did instead of writing twice.
func AgentLeasePersonalMCPCall(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, name string, call *agent.PersonalMCPCall) (*agent.NodeToolAnswer, error) {
	d, err := leaseTurnDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	if !chatMCPTurn(d.task, d.turn, d.driver.ID) {
		return nil, errChatMCPTurn
	}
	slug, tool, ok := agent.SplitPersonalMCPName(name)
	if !ok || tool != call.Tool {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%s isn't a tool of a connected service", name)
	}
	hash, err := mcpArgumentsHash(call.Input)
	if err != nil {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "give the fields as a JSON object")
	}
	if len(call.Key) > agent.MaxNodeToolKey {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "a call's key has at most %d characters", agent.MaxNodeToolKey)
	}
	row := &anorak_model.ChatMCPCall{TaskID: d.task.ID, CallKey: call.Key, TurnID: d.turn.TurnID, Attempt: attemptID, ActorID: d.driver.ID, ConnectionID: call.Connection, Tool: tool, InputHash: hash}
	if call.Key != "" {
		release, err := globallock.Lock(ctx, fmt.Sprintf("anorak_chat_mcp_%d", d.task.ID))
		if err != nil {
			return nil, err
		}
		defer release()
		if d, err = leaseTurnDriver(ctx, runner, attemptID, gen); err != nil { // its lease may have moved while it waited
			return nil, err
		}
		if res, err := earlierChatMCPCall(ctx, row); err != nil || res != nil {
			return storedChatMCPAnswer(res), err
		}
	}
	conn, refused, err := chatMCPConnection(ctx, d.driver, call.Connection, slug)
	if err != nil || refused != "" {
		return &agent.NodeToolAnswer{Refused: refused}, err
	}
	ctx = context.WithoutCancel(ctx) // a host that gives up mid-call gets the stored answer when it asks again
	callCtx, cancel := context.WithTimeout(ctx, mcpLeaseTimeout)
	defer cancel()
	mc, failure, err := dialPersonal(callCtx, d.driver, chatMCPServer(conn, slug), nil, http.Header{}, nil, chatPersonalFailure)
	if err != nil || failure.failed() {
		return &agent.NodeToolAnswer{Refused: failure.Text}, err
	}
	defer mc.cs.Close()
	live, err := findMCPTool(callCtx, mc.cs, tool)
	if err != nil {
		return &agent.NodeToolAnswer{Refused: mc.mask(fmt.Sprintf("%s: Anorak couldn't find the tool %s: %s", slug, tool, mcpErrorText(err)))}, nil
	}
	write := isMCPWrite(live) // the server's word now, whatever the listing said
	switch {
	case write && d.turn.Mode != agent.PhaseBuild:
		return &agent.NodeToolAnswer{Refused: name + " changes things, and a planning turn changes nothing: propose it in your plan instead."}, nil
	case write && call.Key == "":
		return &agent.NodeToolAnswer{Refused: name + " changes things now, though the task listed it as a lookup: it's offered again as a write from the next turn."}, nil
	}
	schema, err := json.Marshal(live.InputSchema)
	if err != nil {
		return nil, err
	}
	if err := checkMCPSchema(schema, call.Input); err != nil {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%s: %v", name, err)
	}
	if !write {
		return chatMCPAnswer(callChatMCP(callCtx, mc, name, tool, call.Input)), nil
	}
	if err := checkLeaseToolIn(ctx, d, attemptID, name, agent.GroupConnections); err != nil {
		return nil, err
	}
	res, fresh, err := anorak_model.ReserveChatMCPCall(ctx, row)
	if err != nil || !fresh {
		return storedChatMCPAnswer(res), err
	}
	stored := callChatMCP(callCtx, mc, name, tool, call.Input)
	b, err := json.Marshal(stored)
	if err != nil {
		return nil, err
	}
	if err := anorak_model.FinishChatMCPCall(ctx, res.ID, string(b)); err != nil {
		return nil, err
	}
	return chatMCPAnswer(stored), nil
}

// earlierChatMCPCall is the reservation the call's key already has, or the same call an earlier attempt of the turn
// made, adopted; nil when it's a new call.
func earlierChatMCPCall(ctx context.Context, row *anorak_model.ChatMCPCall) (*anorak_model.ChatMCPCall, error) {
	res, err := anorak_model.GetChatMCPCallByKey(ctx, row.TaskID, row.CallKey)
	if err != nil {
		return nil, err
	}
	if res != nil {
		if res.TurnID != row.TurnID || res.Tool != row.Tool || res.ConnectionID != row.ConnectionID || res.InputHash != row.InputHash || res.ActorID != row.ActorID {
			return nil, errChatMCPKeyReused
		}
		return res, nil
	}
	if res, err = anorak_model.FindChatMCPCallOfEarlierAttempt(ctx, row); err != nil || res == nil {
		return nil, err
	}
	return res, anorak_model.AdoptChatMCPCall(ctx, res, row.CallKey, row.Attempt)
}

// callChatMCP calls the tool once in the open session; its answer, or why it failed, comes back masked.
func callChatMCP(ctx context.Context, mc *mcpConn, name, tool string, args json.Value) toolCallResult {
	result, err := mc.cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: rawJSON(args)})
	if err != nil {
		return toolCallResult{Refused: mc.mask(fmt.Sprintf("%s: the call failed: %s", name, mcpErrorText(err)))}
	}
	return mcpAnswer(name, result, mc.mask)
}

func chatMCPAnswer(r toolCallResult) *agent.NodeToolAnswer {
	return &agent.NodeToolAnswer{Outputs: r.Outputs, Refused: r.Refused}
}

// storedChatMCPAnswer is what a reserved write answered; one still open may have run before Anorak stopped, so it isn't
// called again.
func storedChatMCPAnswer(res *anorak_model.ChatMCPCall) *agent.NodeToolAnswer {
	if res == nil {
		return nil
	}
	var stored toolCallResult
	if !res.Done || json.Unmarshal([]byte(res.Result), &stored) != nil {
		return &agent.NodeToolAnswer{Refused: res.Tool + " may already have run before Anorak stopped, so it isn't repeated: check in the service before asking for it again."}
	}
	return chatMCPAnswer(stored)
}
