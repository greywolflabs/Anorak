// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package cmd

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/markup"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/storage"
	anorak_service "gitea.dev/services/anorak"
	markup_service "gitea.dev/services/markup"

	"github.com/urfave/cli/v3"
)

func newAdminDocsCommand() *cli.Command {
	return &cli.Command{
		Name:  "docs",
		Usage: "Work with repositories' Drives",
		Commands: []*cli.Command{
			{
				Name:  "convert-wikis",
				Usage: "Copy wikis into their repositories' Drives; a dry run that writes nothing unless --write",
				Description: "Every wiki page becomes a Markdown file named by its title, with its links pointed at the Drive, and every " +
					"other file keeps its path. The wiki is never changed, nor a Drive file a run didn't write or someone edited since. Exits 0 when everything " +
					"is in the Drive, 1 when a write failed or the check found a difference, 2 when something was skipped, is in " +
					"conflict or needs review.",
				Action: runConvertWikis,
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "write", Usage: "Write to the Drives; needs --repo or --all, and --server-stopped or a Redis [global_lock] the servers share"},
					&cli.BoolFlag{Name: "check", Usage: "Compare the Drives with their wikis, writing nothing"},
					&cli.StringSliceFlag{Name: "repo", Usage: "Only this repository, as owner/name; repeat for more"},
					&cli.BoolFlag{Name: "all", Usage: "Every repository with a wiki"},
					&cli.StringFlag{Name: "as", Usage: "The account the Drive files are written as (default: the agents instance's owner)"},
					&cli.BoolFlag{Name: "server-stopped", Usage: "Write without Redis: you stopped every server and run no other converter, as nothing else may write to these Drives meanwhile"},
				},
			},
		},
	}
}

// serverAnswers tells whether this install's server is up, which --server-stopped refuses. It can't see a server on
// another host.
var serverAnswers = func(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, setting.LocalURL+"api/healthz", nil)
	if err != nil {
		return false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return true
}

func runConvertWikis(ctx context.Context, c *cli.Command) error {
	mode := anorak_service.WikiDryRun
	switch {
	case c.Bool("write") && c.Bool("check"):
		return errors.New("--write and --check don't go together")
	case c.IsSet("repo") && c.Bool("all"):
		return errors.New("--repo and --all don't go together")
	case c.Bool("write") && !c.IsSet("repo") && !c.Bool("all"):
		return errors.New("--write needs --repo owner/name or --all")
	case c.Bool("write"):
		mode = anorak_service.WikiWrite
	case c.Bool("check"):
		mode = anorak_service.WikiCheck
	}
	if !setting.IsInTesting {
		if err := initDB(ctx); err != nil {
			return err
		}
		if err := git.InitFull(); err != nil {
			return err
		}
		if err := storage.Init(); err != nil {
			return err
		}
		markup.Init(markup_service.FormalRenderHelperFuncs())
	}
	if mode == anorak_service.WikiWrite && setting.GlobalLock.ServiceType != "redis" {
		if !c.Bool("server-stopped") {
			return errors.New("--write needs every server stopped (then pass --server-stopped), or a Redis [global_lock] that the servers and this command share")
		}
		if serverAnswers(ctx) {
			return fmt.Errorf("the server at %s is running; stop it first", setting.LocalURL)
		}
	}

	opts := anorak_service.WikiConvertOptions{Mode: mode}
	for _, name := range c.StringSlice("repo") {
		owner, repoName, _ := strings.Cut(name, "/")
		repo, err := repo_model.GetRepositoryByOwnerAndName(ctx, owner, repoName)
		if err != nil {
			return fmt.Errorf("--repo %s: %w", name, err)
		}
		opts.Repos = append(opts.Repos, repo)
	}
	if mode != anorak_service.WikiCheck {
		doer, err := wikiDoer(ctx, c.String("as"))
		if err != nil {
			return err
		}
		opts.Doer = doer
	}
	totals, err := anorak_service.ConvertWikis(ctx, opts, c.Root().Writer)
	if err != nil {
		return err
	}
	if code := totals.ExitCode(); code != 0 {
		return cli.Exit("", code)
	}
	return nil
}

func wikiDoer(ctx context.Context, name string) (*user_model.User, error) {
	if name != "" {
		u, err := user_model.GetUserByName(ctx, name)
		if err != nil {
			return nil, fmt.Errorf("--as %s: %w", name, err)
		}
		return u, nil
	}
	instance, err := anorak_model.GetAgentInstance(ctx)
	if err != nil {
		return nil, err
	}
	if instance.OwnerUserID == 0 {
		return nil, errors.New("no agents instance owner is saved: pass --as username")
	}
	return user_model.GetUserByID(ctx, instance.OwnerUserID)
}
