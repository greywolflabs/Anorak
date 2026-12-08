// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"

	"github.com/urfave/cli/v3"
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
	out, err := json.Marshal(map[string]int64{"host_id": host.ID, "owner_id": instance.OwnerUserID})
	if err != nil {
		return err
	}
	cprintf(c, "%s\n", out)
	return nil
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
