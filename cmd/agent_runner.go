// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"syscall"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/acp"
	"gitea.dev/modules/anorak/runner/acpinstall"
	"gitea.dev/modules/anorak/runner/claude"
	"gitea.dev/modules/anorak/runner/codex"
	"gitea.dev/modules/anorak/runner/conversation"
	"gitea.dev/modules/anorak/runner/previewbrowser"
	"gitea.dev/modules/anorak/runner/sandbox"
	"gitea.dev/modules/setting"

	"github.com/urfave/cli/v3"
)

// newAgentRunnerCommand is `anorak agent-runner`, which runs agents on this machine. It needs no app.ini: it talks to
// an Anorak server over HTTPS with its own credentials.
func newAgentRunnerCommand() *cli.Command {
	configFlag := &cli.StringFlag{Name: "runner-config", Value: ".anorak-runner.json", TakesFile: true, Usage: "The runner's credentials file", Sources: cli.EnvVars("ANORAK_RUNNER_CONFIG")}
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
				Name:   "blockers",
				Usage:  "List what the running runner left for its admin, with each one's step",
				Flags:  []cli.Flag{configFlag, &cli.BoolFlag{Name: "json", Usage: "Print JSON"}},
				Action: runAgentRunnerBlockers,
			},
			{
				Name:      "clear",
				Usage:     "Have the running runner save a blocked folder to the server as Saved work, then remove it",
				ArgsUsage: "<entry-id>",
				Flags: []cli.Flag{
					configFlag,
					&cli.BoolFlag{Name: "wait", Usage: "Follow the clear until it ends"},
					&cli.BoolFlag{Name: "cancel", Usage: "Withdraw the entry's clear, while the runner hasn't taken it"},
				},
				Action: runAgentRunnerClear,
			},
			{
				Name:            "sandbox",
				Usage:           "The sandbox launcher, which the runner starts through sudo as a person's OS user",
				Hidden:          true,
				SkipFlagParsing: true,
				Action:          runAgentRunnerSandbox,
			},
			{
				Name:   "gemini-setup",
				Usage:  "Write the system settings Anorak runs Gemini CLI with, for every Gemini CLI on this machine (run as root)",
				Action: runAgentRunnerGeminiSetup,
			},
			{
				Name:   "node-setup",
				Usage:  "Download the Node.js Anorak pins into a folder, checked against its checksum, for a program that needs one on a machine without: it is then in <dir>/current/bin",
				Flags:  []cli.Flag{&cli.StringFlag{Name: "dir", Required: true, Usage: "The folder to keep it in, like ~/.local/share/anorak-node"}},
				Action: runAgentRunnerNodeSetup,
			},
			{
				Name:            "preview-gate",
				Usage:           "Inside the preview browser's box: hand its way out to the launcher, then start the browser",
				Hidden:          true,
				SkipFlagParsing: true,
				Action:          runAgentRunnerPreviewGate,
			},
			{
				Name:  "preview-browser-setup",
				Usage: "Download the headless Chrome Anorak pins for Preview's picture into a folder, checked against its checksum (run as root for the default folder)",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "dir", Value: acpinstall.DefaultPreviewBrowserDir, Usage: "The folder to keep it in; a folder other than the default also goes in the host's preview_browser"},
					&cli.StringSliceFlag{Name: "member", Usage: "An account that may run the preview browser's box, besides those the sandbox config maps (as root)"},
					sandboxConfigFlag,
				},
				Action: runAgentRunnerPreviewBrowserSetup,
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
		sb.TakeClearsFrom(filepath.Join(cfg.SpoolDir, sandbox.ClearDirName))
		reserve := int64(sandbox.DefaultSpoolReserve)
		if cfg.SaveSpoolReserve != nil {
			reserve = *cfg.SaveSpoolReserve
		}
		sb.KeepSavesIn(filepath.Join(cfg.SpoolDir, "saved-work"), reserve, cfg.SaveSpoolMax)
		r.WithSandbox(sb).WithACPAgents(func(e agent.Engine) runner.Engine {
			return &acp.Engine{Spec: e, Logins: []agent.Login{agent.LoginSubscription, agent.LoginAPIKey}, ClientVersion: setting.AppVer}
		})
	}
	return r.Run(ctx)
}

// agentEngines are the adapters of the engines the sandbox's config names a program for, and of those the runner installs
// when someone connects them; a host without a sandbox runs none.
func agentEngines(sb *sandbox.UnixUser) []runner.Engine {
	adapters := map[string]func() runner.Engine{
		claude.Name: func() runner.Engine {
			return &claude.Engine{Logins: []agent.Login{agent.LoginSubscription, agent.LoginAPIKey}}
		},
		codex.Name: func() runner.Engine {
			return &codex.Engine{Logins: []agent.Login{agent.LoginSubscription, agent.LoginAPIKey}, ClientVersion: setting.AppVer}
		},
	}
	var engines []runner.Engine
	for _, e := range agent.Engines() {
		if e.ACP != nil {
			adapters[e.Name] = func() runner.Engine {
				return &acp.Engine{Spec: e, Logins: []agent.Login{agent.LoginSubscription, agent.LoginAPIKey}, ClientVersion: setting.AppVer}
			}
		}
		if sb != nil && adapters[e.Name] != nil && (slices.Contains(sb.Engines(), e.Name) || slices.Contains(sb.PinnedEngines(), e.Name)) {
			engines = append(engines, adapters[e.Name]())
		}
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

func runAgentRunnerGeminiSetup(_ context.Context, c *cli.Command) error {
	changed, err := sandbox.GeminiSetup()
	if err != nil {
		return err
	}
	if changed {
		_, _ = fmt.Fprintf(c.Root().Writer, "Wrote Anorak's settings into %s/settings.json. They apply to every Gemini CLI on this machine.\n", agent.GeminiSystemDir)
	} else {
		_, _ = fmt.Fprintf(c.Root().Writer, "%s/settings.json already holds Anorak's settings.\n", agent.GeminiSystemDir)
	}
	return nil
}

func runAgentRunnerNodeSetup(ctx context.Context, c *cli.Command) error {
	dir, err := filepath.Abs(c.String("dir"))
	if err != nil {
		return err
	}
	platform := acpinstall.Platform()
	if _, ok := acpinstall.Node.Files[platform]; !ok {
		return fmt.Errorf("Node.js %s has no build for this kind of machine (%s)", acpinstall.Node.Version, cmp.Or(platform, runtime.GOOS+"-"+runtime.GOARCH))
	}
	node, err := acpinstall.EnsureCurrentRuntime(ctx, acpinstall.Client(), dir, acpinstall.Node, platform, acpinstall.DefaultLimits)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintln(c.Root().Writer, filepath.Join(node, "bin"))
	return nil
}

// runAgentRunnerPreviewGate takes `--slots N -- PROGRAM ARGS...`, as the launcher starts it inside the box.
func runAgentRunnerPreviewGate(_ context.Context, c *cli.Command) error {
	args := c.Args().Slice()
	if len(args) < 4 || args[0] != "--slots" || args[2] != "--" {
		return errors.New("usage: preview-gate --slots N -- PROGRAM ARGS")
	}
	slots, err := strconv.Atoi(args[1])
	if err != nil || slots < 1 || slots > agent.MaxPicturesOnHost+1 {
		return errors.New("--slots takes 1 to 65")
	}
	return previewbrowser.RunGate(slots, args[3], args[4:])
}

func runAgentRunnerPreviewBrowserSetup(ctx context.Context, c *cli.Command) error {
	dir, err := filepath.Abs(c.String("dir"))
	if err != nil {
		return err
	}
	rt, platform := acpinstall.PreviewBrowser, acpinstall.Platform()
	if _, ok := rt.Files[platform]; !ok {
		return fmt.Errorf("the preview browser has no build for this kind of machine (%s)", cmp.Or(platform, runtime.GOOS+"-"+runtime.GOARCH))
	}
	if _, err := acpinstall.EnsureCurrentRuntime(ctx, acpinstall.Client(), dir, rt, platform, acpinstall.DefaultLimits); err != nil {
		return err
	}
	if os.Geteuid() == 0 { // the box's own bubblewrap, which only root sets up
		members := c.StringSlice("member")
		if cfg, err := sandbox.LoadAdminConfig(c.String("sandbox-config")); err == nil {
			members = append(members, slices.Collect(maps.Values(cfg.Users))...)
		}
		slices.Sort(members)
		if err := previewbrowser.SetupBox(ctx, dir, slices.Compact(members)); err != nil {
			return fmt.Errorf("the preview browser's box: %w", err)
		}
	}
	_, _ = fmt.Fprintln(c.Root().Writer, acpinstall.PreviewBrowserProgram(dir))
	return nil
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
