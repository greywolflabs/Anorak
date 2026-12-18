// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package cmd

import (
	"context"
	"fmt"
	"strings"

	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/cache"
	"gitea.dev/modules/git"
	"gitea.dev/modules/setting"
	anorak_service "gitea.dev/services/anorak"

	"github.com/urfave/cli/v3"
)

func newAdminPipelinesCommand() *cli.Command {
	return &cli.Command{
		Name:  "pipelines",
		Usage: "Work with repositories' pipelines",
		Commands: []*cli.Command{
			{
				Name:  "convert-triggers",
				Usage: "Write each trigger of a former pipeline store, now a pipeline repository, into its pipeline file, once; a dry run unless --write",
				Description: "Each trigger following the pipeline repository's production branch, with the file's default settings and the first on its " +
					"file, goes into that file's on: and anorak: block, one commit per pipeline repository, and is then owned by the file. The others " +
					"keep running as they are and are listed with why, as are files that start running once synced. Run it with the " +
					"server running: the commits go through its hooks.",
				Action: runConvertTriggers,
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "write", Usage: "Commit the files and mark the triggers owned by them"},
					&cli.StringSliceFlag{Name: "repo", Usage: "Only this code repository, as owner/name; repeat for more (default: every one whose store was converted)"},
					&cli.StringFlag{Name: "as", Usage: "The account the commits are made as (default: the agents instance's owner)"},
				},
			},
		},
	}
}

func runConvertTriggers(ctx context.Context, c *cli.Command) error {
	if !setting.IsInTesting {
		if err := initDB(ctx); err != nil {
			return err
		}
		if err := git.InitFull(); err != nil {
			return err
		}
		if err := cache.Init(); err != nil { // writing a file reads its last commit through the cache
			return err
		}
	}
	opts := anorak_service.ConvertTriggersOptions{Write: c.Bool("write")}
	for _, name := range c.StringSlice("repo") {
		owner, repoName, _ := strings.Cut(name, "/")
		repo, err := repo_model.GetRepositoryByOwnerAndName(ctx, owner, repoName)
		if err != nil {
			return fmt.Errorf("--repo %s: %w", name, err)
		}
		opts.Repos = append(opts.Repos, repo)
	}
	if opts.Write {
		doer, err := wikiDoer(ctx, c.String("as"))
		if err != nil {
			return err
		}
		opts.Doer = doer
	}
	_, err := anorak_service.ConvertTriggers(ctx, opts, c.Root().Writer)
	return err
}
