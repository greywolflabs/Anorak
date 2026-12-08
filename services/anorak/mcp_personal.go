// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
)

// Nodes calling a sign-in: person server use the person they run as's own connection
//.

// mcpFailure is why a node can't use a server; Connection marks the person's connection as the reason, which fails
// the node and asks them to connect.
type mcpFailure struct {
	Text       string
	Connection bool
}

func (f mcpFailure) failed() bool { return f.Text != "" }

func failureOf(text string) mcpFailure { return mcpFailure{Text: text} }

// MCPConnectLink is where a person connects their MCP servers.
func MCPConnectLink() string { return setting.AppURL + "user/settings/agents#mcp" }

// mcpScopesMissing are the scopes a server file asks for that the connection wasn't granted.
func mcpScopesMissing(server *pipeline.MCPServer, granted string) []string {
	if server.OAuth == nil {
		return nil
	}
	have := strings.Fields(granted)
	var missing []string
	for _, s := range server.OAuth.Scopes {
		if !slices.Contains(have, s) {
			missing = append(missing, s)
		}
	}
	return missing
}

// personalWords words why actor's connection to server at url can't serve a call: none (reason ""), one that needs
// reconnecting, or one to make again (fix).
type personalWords func(actor *user_model.User, server *pipeline.MCPServer, url, reason, fix string) mcpFailure

// personalMCPCred is actor's token for a sign-in: person server, checked against what the file needs: a connection
// that holds, the file's scopes granted and, when the file names an app, made through it. codeRepo is the run's, whose
// app the person reconnects through. failure is worded by words.
func personalMCPCred(ctx context.Context, actor *user_model.User, server *pipeline.MCPServer, codeRepo *repo_model.Repository, words personalWords) (*mcpPersonalCred, mcpFailure, error) {
	cred, err := mcpPersonalToken(ctx, actor, server.URL)
	if nc, ok := errors.AsType[*MCPNotConnectedError](err); ok {
		return nil, words(actor, server, nc.URL, nc.Reason, ""), nil
	} else if err != nil {
		return nil, mcpFailure{}, err
	}
	if missing := mcpScopesMissing(server, cred.Conn.Scopes); len(missing) > 0 {
		list := strings.Join(missing, ", ")
		return nil, words(actor, server, cred.Conn.URL, "it doesn't allow "+list, "reconnect "+server.Name+" to allow "+list), nil
	}
	if server.OAuth != nil && server.OAuth.ClientID != "" {
		client, err := anorak_model.GetMCPClient(ctx, cred.Conn.ClientRef)
		if err != nil {
			return nil, mcpFailure{}, err
		}
		if client == nil || client.ClientID != server.OAuth.ClientID {
			through := "the app " + server.OAuth.ClientID
			if codeRepo != nil {
				through = codeRepo.FullName() + "'s app"
			}
			return nil, words(actor, server, cred.Conn.URL, "it signed in through another app", "reconnect "+server.Name+" through "+through), nil
		}
	}
	return cred, mcpFailure{}, nil
}

// personalFailure words a person's connection that can't serve a node: none (reason ""), or one that needs
// reconnecting, or one to make again (fix).
func personalFailure(actor *user_model.User, server *pipeline.MCPServer, url, reason, fix string) mcpFailure {
	var first string
	switch {
	case reason == "":
		first = fmt.Sprintf("%s hasn't connected %s (%s), which this node uses with each person's own account.", actor.Name, server.Name, url)
	case fix == "":
		first = fmt.Sprintf("%s's %s connection (%s) needs reconnecting: %s.", actor.Name, server.Name, url, strings.TrimSuffix(reason, "."))
	default:
		first = fmt.Sprintf("%s's %s connection (%s) can't serve this node: %s, so %s.", actor.Name, server.Name, url, reason, fix)
	}
	return mcpFailure{Text: first + "\nConnect it in Settings → Agents: " + MCPConnectLink() + ", then re-run this job.", Connection: true}
}

// mcpUsesLine is the log line of a node using its person's connection.
func mcpUsesLine(actor *user_model.User, server *pipeline.MCPServer) string {
	return fmt.Sprintf("Runs as %s · uses %s's %s connection", actor.Name, actor.Name, server.Name)
}

// addMCPConnectNeed puts the node on the person's Home under "Needs your connection". A failure to record it is only
// logged: the node fails either way.
func addMCPConnectNeed(ctx context.Context, actor *user_model.User, server *pipeline.MCPServer, task *actions_model.ActionTask, reason string) {
	if err := recordMCPConnectNeed(ctx, actor, server, task, reason); err != nil {
		log.Error("Unable to record that user %d needs an MCP connection for Actions task %d: %v", actor.ID, task.ID, err)
	}
}

func recordMCPConnectNeed(ctx context.Context, actor *user_model.User, server *pipeline.MCPServer, task *actions_model.ActionTask, reason string) error {
	canon, err := CanonicalMCPURL(server.URL)
	if err != nil {
		return err
	}
	if task.Job == nil {
		if err := task.LoadJob(ctx); err != nil {
			return err
		}
	}
	job := task.Job
	if err := job.LoadRun(ctx); err != nil {
		return err
	}
	file, err := nodeFile(ctx, job)
	if err != nil {
		return err
	}
	n := &anorak_model.MCPConnectNeed{
		UserID: actor.ID, URL: canon, Server: server.Name, CIRepoID: job.Run.WorkflowRepoID, File: file, Node: job.JobID,
		CodeRepoID: job.Run.RepoID, RunID: job.RunID, JobID: job.ID, Reason: util.EllipsisDisplayString(reason, 500),
	}
	if server.OAuth != nil {
		n.ClientID, n.Scopes = server.OAuth.ClientID, strings.Join(server.OAuth.Scopes, " ")
	}
	return anorak_model.AddMCPConnectNeed(ctx, n)
}

// mcpNeedServed reports whether the connection serves the need: it holds, grants the scopes the need named and was
// made through the app it named.
func mcpNeedServed(ctx context.Context, conn *anorak_model.MCPConnection, n *anorak_model.MCPConnectNeed) (bool, error) {
	if conn == nil || conn.Status != anorak_model.MCPConnectionConnected || conn.URL != n.URL {
		return false, nil
	}
	have := strings.Fields(conn.Scopes)
	for s := range strings.FieldsSeq(n.Scopes) {
		if !slices.Contains(have, s) {
			return false, nil
		}
	}
	if n.ClientID == "" {
		return true, nil
	}
	client, err := anorak_model.GetMCPClient(ctx, conn.ClientRef)
	return err == nil && client != nil && client.ClientID == n.ClientID, err
}

// clearServedMCPNeeds removes the person's needs a new connection serves; the others stay.
func clearServedMCPNeeds(ctx context.Context, conn *anorak_model.MCPConnection) error {
	needs, err := anorak_model.ListMCPConnectNeedsFor(ctx, conn.OwnerID, conn.URL)
	if err != nil {
		return err
	}
	for _, n := range needs {
		if ok, err := mcpNeedServed(ctx, conn, n); err != nil {
			return err
		} else if ok {
			if _, err := anorak_model.DeleteMCPConnectNeed(ctx, conn.OwnerID, n.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// HomeMCPNeed is one server the doer's runs need a connection to, with the nodes that failed for it, newest first.
type HomeMCPNeed struct {
	Server  string
	URL     string
	Connect map[string]string // Connect's form: the newest node's server file and code repo when the file names an app
	Nodes   []*HomeMCPNeedNode
}

// HomeMCPNeedNode is a node that failed for want of the connection.
type HomeMCPNeedNode struct {
	ID       int64
	Where    string // ci repo › file › node
	RunIndex int64
	RunLink  string // "" when the doer can't read the run
	Updated  timeutil.TimeStamp
}

// homeMCPNeedList is Home's "Needs your connection": the doer's needs grouped by server, without those a connection now
// serves or whose pipeline repo the doer can't read any more, which are removed.
func homeMCPNeedList(ctx context.Context, doer *user_model.User) ([]*HomeMCPNeed, error) {
	needs, err := anorak_model.ListMCPConnectNeeds(ctx, doer.ID)
	if err != nil || len(needs) == 0 {
		return nil, err
	}
	repos := map[int64]*repo_model.Repository{}
	repoOf := func(id int64) (*repo_model.Repository, error) {
		if r, ok := repos[id]; ok {
			return r, nil
		}
		r, err := repo_model.GetRepositoryByID(ctx, id)
		if repo_model.IsErrRepoNotExist(err) {
			r, err = nil, nil
		}
		repos[id] = r
		return r, err
	}
	conns := map[string]*anorak_model.MCPConnection{}
	var out []*HomeMCPNeed
	for _, n := range needs {
		drop := func() error {
			_, err := anorak_model.DeleteMCPConnectNeed(ctx, doer.ID, n.ID)
			return err
		}
		ci, err := repoOf(n.CIRepoID)
		if err != nil {
			return nil, err
		}
		reads := false
		if ci != nil {
			if reads, err = readsCode(ctx, doer, ci); err != nil {
				return nil, err
			}
		}
		if !reads {
			if err := drop(); err != nil {
				return nil, err
			}
			continue
		}
		conn, seen := conns[n.URL]
		if !seen {
			if conn, err = anorak_model.GetMCPConnection(ctx, doer.ID, n.URL); err != nil {
				return nil, err
			}
			conns[n.URL] = conn
		}
		if served, err := mcpNeedServed(ctx, conn, n); err != nil {
			return nil, err
		} else if served {
			if err := drop(); err != nil {
				return nil, err
			}
			continue
		}
		i := slices.IndexFunc(out, func(h *HomeMCPNeed) bool { return h.URL == n.URL })
		if i < 0 {
			h := &HomeMCPNeed{Server: n.Server, URL: n.URL, Connect: map[string]string{"url": n.URL, "name": n.Server}}
			if n.ClientID != "" {
				h.Connect["ci_repo_id"], h.Connect["server"], h.Connect["code_repo_id"] = strconv.FormatInt(n.CIRepoID, 10), n.Server, strconv.FormatInt(n.CodeRepoID, 10)
			}
			out = append(out, h)
			i = len(out) - 1
		}
		node := &HomeMCPNeedNode{ID: n.ID, Where: fmt.Sprintf("%s › %s › %s", ci.FullName(), fileStem(n.File), n.Node), Updated: n.UpdatedUnix}
		if code, err := repoOf(n.CodeRepoID); err != nil {
			return nil, err
		} else if code != nil {
			if run, err := actions_model.GetRunByRepoAndID(ctx, code.ID, n.RunID); err == nil {
				node.RunIndex = run.Index
				if perm, err := access_model.GetIndividualUserRepoPermission(ctx, code, doer); err != nil {
					return nil, err
				} else if perm.CanRead(unit_model.TypeActions) {
					node.RunLink = fmt.Sprintf("%s/actions/runs/%d/jobs/%d", code.Link(), n.RunID, n.JobID)
				}
			}
		}
		out[i].Nodes = append(out[i].Nodes, node)
	}
	return out, nil
}

// DismissMCPConnectNeed removes one of the doer's needs from Home; false when they have none of that id.
func DismissMCPConnectNeed(ctx context.Context, doer *user_model.User, id int64) (bool, error) {
	return anorak_model.DeleteMCPConnectNeed(ctx, doer.ID, id)
}

// NodePersonalMCP is a sign-in: person server a node uses, as the node page's Runs as card shows it to the viewer.
type NodePersonalMCP struct {
	Server  string
	URL     string
	State   string // connected, broken, or "" for none
	FileApp bool   // the file names the app to sign in through, which a code repo's secret completes
}

// NodePersonalMCPServers lists the sign-in: person servers the node of the pipeline file uses at the commit, its custom
// node's file included, with the viewer's connection to each; nil when the files can't be read whole.
func NodePersonalMCPServers(ctx context.Context, viewer *user_model.User, ciRepo *repo_model.Repository, commitSHA, file, nodeID string) ([]NodePersonalMCP, error) {
	files, tooLarge, err := effectiveFiles(ctx, ciRepo, commitSHA, nil)
	if _, ok := errors.AsType[*ChangesetError](err); ok {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	uses := ""
	if g, _ := pipeline.ParseGraph(file, files[file]); g != nil {
		if i := slices.IndexFunc(g.Nodes, func(n pipeline.Node) bool { return n.ID == nodeID }); i >= 0 {
			uses = g.Nodes[i].Uses
		}
	}
	var names []string
	for _, r := range scanMCPRefs(files, tooLarge, func(string) bool { return false }).refs {
		if r.File == file && r.Node == nodeID || uses != "" && r.File == uses && r.Node == "" {
			for _, s := range pipeline.MCPServersIn(r.Value) {
				if !slices.Contains(names, s) {
					names = append(names, s)
				}
			}
		}
	}
	if len(names) == 0 {
		return nil, nil
	}
	slices.Sort(names)
	read, done, err := CICommitReader(ctx, ciRepo, commitSHA)
	if err != nil {
		return nil, err
	}
	defer done()
	var out []NodePersonalMCP
	for _, name := range names {
		p := pipeline.MCPServerPath(name)
		content, err := read(p)
		if err != nil {
			continue
		}
		s, err := pipeline.ParseMCPServer(p, content)
		if err != nil || s.SignIn != pipeline.SignInPerson {
			continue
		}
		canon, err := CanonicalMCPURL(s.URL)
		if err != nil {
			continue
		}
		line := NodePersonalMCP{Server: name, URL: canon, FileApp: s.OAuth != nil}
		if viewer != nil {
			conn, err := anorak_model.GetMCPConnection(ctx, viewer.ID, canon)
			if err != nil {
				return nil, err
			}
			if conn != nil && conn.Shown() {
				line.State = conn.Status
			}
		}
		out = append(out, line)
	}
	return out, nil
}
