// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/claude"
	"gitea.dev/modules/anorak/runner/codex"
	"gitea.dev/modules/anorak/runner/conversation"
	"gitea.dev/modules/anorak/runner/sandbox"
	"gitea.dev/modules/setting"

	"github.com/urfave/cli/v3"
)

// newAgentRunnerCommand is `anorak agent-runner`, which runs agents on this machine. It needs no app.ini: it talks to
// an Anorak server over HTTPS with its own credentials.
func newAgentRunnerCommand() *cli.Command {
	configFlag := &cli.StringFlag{Name: "runner-config", Value: ".anorak-runner.json", TakesFile: true, Usage: "The runner's credentials file"}
	return &cli.Command{
		Name:  "agent-runner",
		Usage: "Run Anorak agents on this machine",
		Commands: []*cli.Command{
			{
				Name:  "register",
				Usage: "Register this runner with a single-use registration token",
				Flags: []cli.Flag{
					configFlag,
					&cli.StringFlag{Name: "url", Required: true, Usage: "The Anorak server, like https://anorak.example/"},
					&cli.StringFlag{Name: "token", Required: true, Usage: "A registration token from the admin settings of the instance, an organization or a repository"},
					&cli.StringFlag{Name: "name", Usage: "The runner's name (defaults to the host name)"},
					&cli.IntFlag{Name: "max-parallel", Value: 1, Usage: "How many turns it runs at once"},
					sandboxConfigFlag,
				},
				Action: runAgentRunnerRegister,
			},
			{
				Name:   "run",
				Usage:  "Take and run agent turns until stopped",
				Flags:  []cli.Flag{configFlag, sandboxConfigFlag},
				Action: runAgentRunnerRun,
			},
			{
				Name:            "sandbox",
				Usage:           "The sandbox launcher, which the runner starts through sudo as a person's OS user",
				Hidden:          true,
				SkipFlagParsing: true,
				Action:          runAgentRunnerSandbox,
			},
			{
				Name:   "unregister",
				Usage:  "Remove this runner from the server",
				Flags:  []cli.Flag{configFlag},
				Action: runAgentRunnerUnregister,
			},
		},
	}
}

var sandboxConfigFlag = &cli.StringFlag{Name: "sandbox-config", Value: sandbox.DefaultConfigPath, TakesFile: true, Usage: "The admin's sandbox config, which only root may change"}

// agentSandbox is the Unix-user sandbox, when the admin's config exists or --sandbox-config names one. A host without
// one maps nobody, so it runs nothing.
func agentSandbox(c *cli.Command) (*sandbox.UnixUser, error) {
	path := c.String("sandbox-config")
	if _, err := os.Stat(path); err != nil && !c.IsSet("sandbox-config") {
		return nil, nil //nolint:nilnil // no sandbox is no error
	}
	sb, err := sandbox.NewUnixUser(path)
	if err != nil {
		return nil, runner.SanitizeError(err)
	}
	return sb, nil
}

func runAgentRunnerRegister(ctx context.Context, c *cli.Command) error {
	path := c.String("runner-config")
	if _, err := os.Stat(path); err == nil {
		return errors.New(path + " exists already: unregister that runner, or pick another --runner-config")
	}
	name := c.String("name")
	if name == "" {
		name, _ = os.Hostname()
	}
	sb, err := agentSandbox(c)
	if err != nil {
		return err
	}
	var people []agent.HostUser
	if sb != nil {
		if people, err = sb.People(); err != nil {
			return runner.SanitizeError(err)
		}
	}
	runner.Version = setting.AppVer
	cfg, err := runner.RegisterRunner(ctx, c.String("url"), c.String("token"), name, c.Int("max-parallel"), nil, people)
	if err != nil {
		return err
	}
	return cfg.Save(path)
}

func runAgentRunnerRun(ctx context.Context, c *cli.Command) error {
	cfg, err := runner.LoadConfig(c.String("runner-config"))
	if err != nil {
		return err
	}
	runner.Version = setting.AppVer
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	sb, err := agentSandbox(c)
	if err != nil {
		return err
	}
	r := runner.New(cfg, agentEngines(sb), os.Stderr).WithHistory(conversation.Rules{})
	if sb != nil {
		sb.KeepRecordsIn(filepath.Join(cfg.SpoolDir, "workspace-records"))
		reserve := int64(sandbox.DefaultSpoolReserve)
		if cfg.SaveSpoolReserve != nil {
			reserve = *cfg.SaveSpoolReserve
		}
		sb.KeepSavesIn(filepath.Join(cfg.SpoolDir, "saved-work"), reserve, cfg.SaveSpoolMax)
		r.WithSandbox(sb)
	}
	return r.Run(ctx)
}

// agentEngines are the adapters of the engines the sandbox's config names a program for; a host without a sandbox
// runs none.
func agentEngines(sb *sandbox.UnixUser) []runner.Engine {
	var engines []runner.Engine
	if sb != nil && slices.Contains(sb.Engines(), claude.Name) {
		engines = append(engines, &claude.Engine{Logins: []agent.Login{agent.LoginSubscription, agent.LoginAPIKey}})
	}
	if sb != nil && slices.Contains(sb.Engines(), codex.Name) {
		engines = append(engines, &codex.Engine{Logins: []agent.Login{agent.LoginSubscription, agent.LoginAPIKey}, ClientVersion: setting.AppVer})
	}
	return engines
}

func runAgentRunnerSandbox(ctx context.Context, c *cli.Command) error {
	if !ownSignalsFromNow() {
		return errors.New("the launcher was told to stop before it started")
	}
	err := sandbox.Launch(ctx, c.Args().Slice(), os.Stdin, os.Stdout)
	if exit, ok := errors.AsType[*sandbox.ExitError](err); ok {
		return cli.Exit("", exit.Code)
	}
	return err
}

// runAgentRunnerUnregister asks the server to remove the host, which retires it: the host keeps its credentials, so
// `agent-runner run` can save or remove everything it holds, until the server deletes it. Only then does unregister
// delete the config. Nothing the host can't confirm, such as a failed call, deletes anything.
func runAgentRunnerUnregister(ctx context.Context, c *cli.Command) error {
	path := c.String("runner-config")
	cfg, err := runner.LoadConfig(path)
	if err != nil {
		return err
	}
	finalized, err := runner.RetirementFinalized(cfg.SpoolDir)
	if err != nil {
		return err
	}
	if !finalized {
		progress, err := runner.NewClient(cfg.URL, cfg.UUID, cfg.Token).Unregister(ctx)
		if err != nil {
			return runner.SanitizeError(err)
		}
		if progress == nil {
			_, _ = fmt.Fprintf(c.Root().Writer, "The server deleted this agent host at once, without saving the work it holds. %s is kept: delete it, and the host's workspaces, by hand.\n", path)
			return nil
		}
		if !progress.Finalized {
			if err := runner.KeepRetirement(cfg.SpoolDir, progress.Retirement); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(c.Root().Writer, "The server is retiring this agent host. Keep `anorak agent-runner run` going: it saves or removes everything the host holds, and the server then deletes the host. Run unregister again after that to delete %s.\n", path)
			return nil
		}
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(c.Root().Writer, "The server deleted this agent host: everything it held is saved or removed. Deleted %s.\n", path)
	return nil
}
