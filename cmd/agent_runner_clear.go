// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/sandbox"
	"gitea.dev/modules/json"

	"github.com/urfave/cli/v3"
)

var entryIDRe = regexp.MustCompile(`^[0-9a-f]+$`)

// clearDir is the running runner's clear directory, which only the account it runs as may use: the one owning its
// spool.
func clearDir(c *cli.Command) (string, error) {
	cfg, err := runner.LoadConfig(c.String("runner-config"))
	if err != nil {
		return "", err
	}
	if err := sandbox.CheckClearAccount(cfg.SpoolDir); err != nil {
		return "", err
	}
	return filepath.Join(cfg.SpoolDir, sandbox.ClearDirName), nil
}

// blockerList is the runner's latest list, or an error saying the runner hasn't written one.
func blockerList(dir string) (*sandbox.Blockers, error) {
	list, err := sandbox.ReadBlockers(dir)
	if err != nil {
		return nil, err
	}
	if list == nil {
		return nil, errors.New("the runner hasn't listed anything yet: is agent-runner run running, with a sandbox?")
	}
	return list, nil
}

func describeEntry(e agent.InventoryEntry) string {
	what := string(e.Kind)
	if e.Task > 0 {
		what += fmt.Sprintf(" #%d", e.Task)
	}
	if e.Quarantine != "" {
		what += " quarantined as " + e.Quarantine
	}
	return fmt.Sprintf("person %d (%s), repository %d, %s, generation %d", e.Person, e.OSUser, e.Repo, what, e.Gen)
}

func runAgentRunnerBlockers(_ context.Context, c *cli.Command) error {
	dir, err := clearDir(c)
	if err != nil {
		return err
	}
	list, err := blockerList(dir)
	if err != nil {
		return err
	}
	reqs, statuses, err := sandbox.ListClears(dir)
	if err != nil {
		return err
	}
	if c.Bool("json") {
		type clearJSON struct {
			ID      string               `json:"id"`
			Request sandbox.ClearRequest `json:"request"`
			Status  *sandbox.ClearStatus `json:"status"`
		}
		type entryJSON struct {
			ID string `json:"id"`
			agent.InventoryEntry
			Step   string `json:"step"`
			Clears bool   `json:"clears"`
		}
		out := struct {
			Updated time.Time   `json:"updated"`
			Entries []entryJSON `json:"entries"`
			Clears  []clearJSON `json:"clears"`
		}{Updated: list.Updated, Entries: []entryJSON{}, Clears: []clearJSON{}}
		for _, e := range list.Entries {
			step, clears := sandbox.ClearStep(e)
			out.Entries = append(out.Entries, entryJSON{ID: e.Identity().EntryID(), InventoryEntry: e, Step: step, Clears: clears})
		}
		for i, r := range reqs {
			out.Clears = append(out.Clears, clearJSON{ID: r.Identity.EntryID(), Request: r, Status: statuses[i]})
		}
		b, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(c.Root().Writer, string(b))
		return err
	}
	w := c.Root().Writer
	fmt.Fprintf(w, "Left for the host's admin, as the runner listed it %s ago:\n", time.Since(list.Updated).Round(time.Second))
	if len(list.Entries) == 0 {
		fmt.Fprintln(w, "  nothing")
	}
	for _, e := range list.Entries {
		code := agent.BlockerRecoveryRequired
		if e.Blocker != nil {
			code = e.Blocker.Code
		}
		fmt.Fprintf(w, "\n%s  %s\n  %s\n", e.Identity().EntryID(), code, describeEntry(e))
		if e.Blocker != nil && e.Blocker.Detail != "" {
			fmt.Fprintf(w, "  %s\n", e.Blocker.Detail)
		}
		step, clears := sandbox.ClearStep(e)
		if clears {
			fmt.Fprintf(w, "  Step: %s.\n  Run: anorak agent-runner clear %s\n", step, e.Identity().EntryID())
		} else {
			fmt.Fprintf(w, "  Step: %s.\n", step)
		}
	}
	if len(reqs) > 0 {
		fmt.Fprintln(w, "\nClears:")
	}
	for i, r := range reqs {
		printClear(w, r, statuses[i])
	}
	return nil
}

func printClear(w io.Writer, r sandbox.ClearRequest, st *sandbox.ClearStatus) {
	phase, detail := sandbox.ClearWaiting, "the runner hasn't taken it yet: is agent-runner run running?"
	if st != nil {
		phase, detail = st.Phase, st.Detail
	}
	fmt.Fprintf(w, "%s  %s: %s (asked %s ago)\n", r.Identity.EntryID(), phase, detail, time.Since(r.Time).Round(time.Second))
}

// findEntry is the one listed entry an ID, or a unique start of one, names.
func findEntry(list *sandbox.Blockers, id string) (agent.InventoryEntry, error) {
	id = strings.ToLower(id)
	if len(id) < agent.EntryIDMin || len(id) > agent.EntryIDLength || !entryIDRe.MatchString(id) {
		return agent.InventoryEntry{}, fmt.Errorf("an entry ID is %d to %d hex digits, as agent-runner blockers lists it", agent.EntryIDMin, agent.EntryIDLength)
	}
	var found []agent.InventoryEntry
	for _, e := range list.Entries {
		if strings.HasPrefix(e.Identity().EntryID(), id) {
			found = append(found, e)
		}
	}
	switch len(found) {
	case 0:
		return agent.InventoryEntry{}, fmt.Errorf("no entry %s is left for the host's admin: see agent-runner blockers", id)
	case 1:
		return found[0], nil
	}
	return agent.InventoryEntry{}, fmt.Errorf("%d entries start with %s: give more of the ID", len(found), id)
}

func runAgentRunnerClear(ctx context.Context, c *cli.Command) error {
	if c.NArg() != 1 {
		return errors.New("usage: anorak agent-runner clear <entry-id>, as agent-runner blockers lists it")
	}
	dir, err := clearDir(c)
	if err != nil {
		return err
	}
	list, err := blockerList(dir)
	if err != nil {
		return err
	}
	e, err := findEntry(list, c.Args().First())
	if err != nil {
		return err
	}
	w := c.Root().Writer
	id := e.Identity()
	if c.Bool("cancel") {
		req, err := sandbox.ReadClear(dir, id.Key())
		if err != nil {
			return err
		}
		if req == nil {
			return errors.New("no clear of this entry was asked")
		}
		if err := sandbox.CancelClear(dir, id.Key(), req.Request); err != nil {
			return err
		}
		fmt.Fprintln(w, "Asked the runner to withdraw the clear. It does so only if it hasn't taken it yet; agent-runner blockers says which.")
		return nil
	}
	if step, ok := sandbox.ClearStep(e); !ok {
		return fmt.Errorf("a clear doesn't take this entry: %s", step)
	}
	req, err := sandbox.PublishClear(dir, id)
	switch {
	case errors.Is(err, sandbox.ErrClearPending):
		st, _ := sandbox.ReadClearStatus(dir, id.Key(), req.Request)
		fmt.Fprint(w, "A clear of this entry is already under way: ")
		printClear(w, *req, st)
	case err != nil:
		return err
	default:
		fmt.Fprintf(w, "Asked the runner to clear %s (%s).\nIt checks that nothing of the folder runs, saves it to the server as Saved work, and removes it only on the server's receipt.\n", id.EntryID(), describeEntry(e))
	}
	if !c.Bool("wait") {
		fmt.Fprintf(w, "Follow it with agent-runner blockers, or agent-runner clear --wait %s.\n", id.EntryID())
		return nil
	}
	var last *sandbox.ClearStatus
	for {
		st, err := sandbox.ReadClearStatus(dir, id.Key(), req.Request)
		if err != nil {
			return err
		}
		if st != nil && (last == nil || st.Phase != last.Phase || st.Detail != last.Detail) {
			fmt.Fprintf(w, "%s: %s\n", st.Phase, st.Detail)
			last = st
		}
		if st != nil && st.Phase.Ended() {
			if st.Phase != sandbox.ClearRemoved {
				return fmt.Errorf("the clear ended %s", st.Phase)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}
