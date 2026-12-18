// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	anorak_runners "gitea.dev/services/anorak/runners"

	"github.com/urfave/cli/v3"
	"xorm.io/builder"
)

func newAgentsCommand() *cli.Command {
	return &cli.Command{
		Name:  "agents",
		Usage: "Set up Anorak's agents",
		Commands: []*cli.Command{
			{
				Name:   "owner",
				Usage:  "Save the instance's owner, the account whose agents the built-in host runs, and who may use agents",
				Action: runAgentsOwner,
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "username", Usage: "The owner's account", Required: true},
					&cli.StringFlag{Name: "policy", Usage: "Who uses agents: owner (only the owner) or writers (whoever can write to a repo)", Value: anorak_model.AgentPolicyOwner},
					&cli.BoolFlag{Name: "replace", Usage: "Replace another owner saved already, stopping that owner's agent work"},
				},
			},
			{
				Name:   "enable",
				Usage:  "Turn agents on, as the switch on the admin Agents page does",
				Action: func(ctx context.Context, c *cli.Command) error { return runAgentsSwitch(ctx, c, true) },
			},
			{
				Name:   "disable",
				Usage:  "Turn agents off, as the switch on the admin Agents page does",
				Action: func(ctx context.Context, c *cli.Command) error { return runAgentsSwitch(ctx, c, false) },
			},
			{
				Name:      "mode",
				Usage:     "Save whether the instance is installed for one person or several, as the install does: multi only with the install's people's containers and no built-in host serving (a switch retires it), and then runs the agents of repos that never chose a host in each person's own container",
				ArgsUsage: "single|multi",
				Action:    runAgentsMode,
			},
			{
				Name:   "drain",
				Usage:  "Hold new turns off people's own hosts, as an upgrade does before it restarts their containers, and wait for the turns they run to end; the server lets them go again when it next starts",
				Action: runAgentsDrain,
				Flags: []cli.Flag{
					&cli.DurationFlag{Name: "wait", Usage: "How long to wait for the turns to end; 0 only holds new ones", Value: 10 * time.Minute},
				},
			},
			{
				Name:   "containers",
				Usage:  "List people's own agent host containers on a multi-user server, with their disk",
				Action: runAgentsContainers,
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "running", Usage: "Only those whose unit is active"},
				},
			},
			{
				Name:   "switch-multi",
				Usage:  "Switch a single-user instance to multi-user, as install.sh --mode multi does with the server stopped: repos on the built-in host move to each person's own container and the built-in host retires; print its ID and retirement as JSON",
				Action: runAgentsSwitchMulti,
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "policy", Usage: "Who uses agents afterwards: writers (whoever can write to a repo) or keep (as saved)", Value: "writers"},
				},
			},
			{
				Name:   "builtin-status",
				Usage:  "Print whether the built-in agent host is active, retiring (and what its retirement waits for) or gone, as JSON",
				Action: runAgentsBuiltinStatus,
			},
			{
				Name:   "builtin-host",
				Usage:  "Record the instance's own agent host, with the UUID and the token (on standard input) of its config, and print its ID and the owner's as JSON",
				Action: runAgentsBuiltinHost,
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "uuid", Usage: "The host's UUID, as its config has it", Required: true},
					&cli.StringFlag{Name: "name", Usage: "The host's name", Value: "Built-in"},
				},
			},
		},
	}
}

// runAgentsMode saves the instance's mode. Multi is refused without the install's people's containers, and while the
// built-in host still serves: switching retires it (runAgentsSwitchMulti), so it never half-converts an install.
func runAgentsMode(ctx context.Context, c *cli.Command) error {
	mode := c.Args().First()
	if mode != anorak_model.AgentModeSingle && mode != anorak_model.AgentModeMulti {
		return errors.New("give single or multi")
	}
	if !setting.IsInTesting {
		if err := initDB(ctx); err != nil {
			return err
		}
	}
	if mode == anorak_model.AgentModeMulti {
		if _, err := anorak_runners.People(); err != nil {
			return fmt.Errorf("multi-user needs the install's people's containers: %w", err)
		}
		if has, err := db.Exist[anorak_model.AgentRunner](ctx, builder.Eq{"builtin": true, "state": anorak_model.HostActive}); err != nil {
			return err
		} else if has {
			return errors.New("this instance's built-in agent host serves it, so it is single-user: switch it with install.sh --mode multi")
		}
	}
	save := anorak_model.MakeAgentModeMulti
	if mode == anorak_model.AgentModeSingle {
		save = func(ctx context.Context) error { return anorak_model.SetAgentMode(ctx, mode) }
	}
	if err := save(ctx); err != nil {
		return err
	}
	cprintf(c, "the instance is %s-user\n", mode)
	return nil
}

// drainPoll is how often a drain counts the turns left
var drainPoll = 5 * time.Second

// drainSettle is how long a drain waits before it counts: a grant that read the drain as off commits within it
var drainSettle = 2 * time.Second

// drainSlack keeps a drain on a little past its wait, for the install to stop the server; a drain whose install never
// got there lets go by itself
const drainSlack = 5 * time.Minute

// runAgentsDrain holds new turns off people's own hosts and waits for theirs to end, or for the wait to be over. A query
// that fails is an error, never "no turns".
func runAgentsDrain(ctx context.Context, c *cli.Command) error {
	wait := c.Duration("wait")
	if wait < 0 {
		return errors.New("--wait can't be negative")
	}
	if !setting.IsInTesting {
		if err := initDB(ctx); err != nil {
			return err
		}
	}
	if err := anorak_model.SetPeopleDrain(ctx, time.Now().Add(wait+drainSlack).Unix()); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(drainSettle):
	}
	deadline, last := time.Now().Add(wait), ""
	for {
		turns, err := anorak_service.PersonTurnsRunning(ctx)
		if err != nil {
			return fmt.Errorf("can't tell which turns people's hosts run: %w", err)
		}
		if len(turns) == 0 {
			cprintf(c, "people's agents run no turns\n")
			return nil
		}
		n, names := 0, make([]string, 0, len(turns))
		for id, k := range turns {
			n += k
			name := "person " + strconv.FormatInt(id, 10)
			if u, err := user_model.GetUserByID(ctx, id); err == nil {
				name = u.Name
			}
			names = append(names, fmt.Sprintf("%s (%d)", name, k))
		}
		slices.Sort(names)
		line := strings.Join(names, ", ")
		left := time.Until(deadline)
		if left <= 0 {
			cprintf(c, "the wait is over: these people's turns stop for the restart and carry on after it: %s\n", line)
			return nil
		}
		if line != last {
			cprintf(c, "waiting up to %s for %d turns of people's agents to end, new ones held: %s\n", left.Round(time.Second), n, line)
			last = line
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(drainPoll, left)):
		}
	}
}

// runAgentsContainers lists people's containers as the admin API does, one a line.
func runAgentsContainers(ctx context.Context, c *cli.Command) error {
	if !setting.IsInTesting {
		if err := initDB(ctx); err != nil {
			return err
		}
	}
	list, err := anorak_service.ListPersonContainers(ctx)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(c.Writer, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "USER ID\tPERSON\tSLOT\tSTATE\tUNIT\tIMAGE\tVOLUME")
	for _, p := range list {
		if c.Bool("running") && p.Unit != "active" {
			continue
		}
		person, slot, state, image, volume := "(deleted)", "-", "orphan", "-", "-"
		if p.Person != nil {
			person = p.Person.Name
		}
		if p.Row != nil {
			slot, state, image = strconv.Itoa(p.Row.Slot), p.Row.State, util.Iif(p.ImageCurrent, "current", "old")
		}
		if p.VolumeBytes != nil {
			volume = util.FormatByteSize(*p.VolumeBytes)
		} else if p.Volume {
			volume = "?"
		}
		_, _ = fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\t%s\t%s\n", p.UserID, person, slot, state, cmp.Or(p.Unit, "-"), image, volume)
	}
	return w.Flush()
}

// runAgentsSwitchMulti switches a single-user instance to multi-user. The install runs it with the server stopped,
// whose reconcile then writes the stops of the built-in host's turns.
func runAgentsSwitchMulti(ctx context.Context, c *cli.Command) error {
	policy := c.String("policy")
	if policy != "writers" && policy != "keep" {
		return errors.New("--policy is writers or keep")
	}
	if !setting.IsInTesting {
		if err := initDB(ctx); err != nil {
			return err
		}
	}
	if _, err := anorak_runners.People(); err != nil {
		return fmt.Errorf("multi-user needs the install's people's containers: %w", err)
	}
	if instance, err := anorak_model.GetAgentInstance(ctx); err != nil {
		return err
	} else if instance.OwnerUserID == 0 {
		return errors.New("the instance has no owner: save one first with anorak admin agents owner")
	}
	hostID, retirement, err := anorak_service.SwitchToMultiUser(ctx, policy == "writers")
	if err != nil {
		return err
	}
	return printJSON(c, map[string]any{"host_id": hostID, "retirement": retirement})
}

// runAgentsBuiltinStatus prints where the built-in host stands: none (never set up, or deleted once its retirement
// finished or was forgotten), active, or retiring with what its retirement waits for.
func runAgentsBuiltinStatus(ctx context.Context, c *cli.Command) error {
	if !setting.IsInTesting {
		if err := initDB(ctx); err != nil {
			return err
		}
	}
	host, has, err := anorak_service.BuiltinHost(ctx)
	if err != nil {
		return err
	}
	out := map[string]any{"state": "none"}
	if has {
		out = map[string]any{"state": "active", "host_id": host.ID}
		if st, retiring, err := anorak_service.GetAgentHostRetirementStatus(ctx, host); err != nil {
			return err
		} else if retiring {
			out["state"], out["retirement"] = "retiring", host.RetirementID
			out["waiting_for"], out["pending_saves"], out["turns"] = st.WaitingFor, st.PendingSaves, st.Turns
		}
	}
	return printJSON(c, out)
}

func printJSON(c *cli.Command, v any) error {
	out, err := json.Marshal(v)
	if err != nil {
		return err
	}
	cprintf(c, "%s\n", out)
	return nil
}

// runAgentsBuiltinHost records the built-in host for the install, which reads the token from the host's config and
// pipes it in, so it never reaches a command line.
func runAgentsBuiltinHost(ctx context.Context, c *cli.Command) error {
	if !setting.IsInTesting {
		if err := initDB(ctx); err != nil {
			return err
		}
	}
	in := c.Reader
	if in == nil {
		in = os.Stdin
	}
	token, err := io.ReadAll(io.LimitReader(in, 1024))
	if err != nil {
		return err
	}
	instance, err := anorak_model.GetAgentInstance(ctx)
	if err != nil {
		return err
	}
	if instance.OwnerUserID == 0 {
		return errors.New("the built-in host serves the instance's owner: save one first with anorak admin agents owner")
	}
	host, err := anorak_service.ProvisionBuiltinHost(ctx, c.String("uuid"), strings.TrimSpace(string(token)), c.String("name"))
	if err != nil {
		return err
	}
	return printJSON(c, map[string]int64{"host_id": host.ID, "owner_id": instance.OwnerUserID})
}

// runAgentsSwitch saves the agents switch, which takes effect at once, also while the server runs. It refuses, saving
// nothing, when app.ini's ENABLED keeps agents the other way.
func runAgentsSwitch(ctx context.Context, c *cli.Command, on bool) error {
	if section := setting.CfgProvider.Section("anorak.agents"); section.HasKey("ENABLED") && section.Key("ENABLED").MustBool(false) != on {
		return fmt.Errorf("ENABLED in app.ini's [anorak.agents] keeps agents %s: remove it there to switch them here", util.Iif(on, "off", "on"))
	}
	if !setting.IsInTesting {
		if err := initDB(ctx); err != nil {
			return err
		}
	}
	if err := anorak_model.SetAgentsEnabled(ctx, on); err != nil {
		return err
	}
	cprintf(c, "agents are %s\n", util.Iif(on, "on", "off"))
	return nil
}

func runAgentsOwner(ctx context.Context, c *cli.Command) error {
	if !setting.IsInTesting {
		if err := initDB(ctx); err != nil {
			return err
		}
	}
	owner, err := user_model.GetUserByName(ctx, c.String("username"))
	if err != nil {
		return err
	}
	if !owner.IsIndividual() || !owner.IsActive || owner.ProhibitLogin {
		return fmt.Errorf("%s isn't an active user account", owner.Name)
	}
	saved, err := anorak_model.GetAgentInstance(ctx)
	if err != nil {
		return err
	}
	if saved.OwnerUserID != 0 && saved.OwnerUserID != owner.ID && !c.Bool("replace") {
		return errors.New("another account is the owner already: give --replace to change it")
	}
	policy := c.String("policy")
	if saved.OwnerUserID == owner.ID && saved.Policy == policy {
		cprintf(c, "%s owns the instance already, with the %s policy\n", owner.Name, policy)
		return nil
	}
	if err := anorak_model.SetAgentInstance(ctx, saved.OwnerUserID, owner.ID, policy); err != nil {
		if errors.Is(err, anorak_model.ErrAgentInstanceChanged) {
			return errors.New("the owner changed while this ran: run it again")
		}
		return err
	}
	cprintf(c, "%s owns the instance, with the %s policy\n", owner.Name, policy)
	return nil
}
