// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package cmd

import (
	"context"
	"os"

	"gitea.dev/modules/anorak/docs/text"

	"github.com/urfave/cli/v3"
)

// newDocsExtractCommand is the child process the server runs to read a Drive file's text
//, hidden as nobody runs it by hand.
func newDocsExtractCommand() *cli.Command {
	return &cli.Command{
		Name:   "docs-extract",
		Usage:  "Read the text of a Drive file for the server",
		Hidden: true,
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "type", Required: true},
			&cli.StringFlag{Name: "in", Required: true},
			&cli.StringFlag{Name: "out", Required: true},
			&cli.Int64Flag{Name: "max-text", Required: true},
		},
		Action: func(_ context.Context, c *cli.Command) error {
			os.Exit(text.RunChild(c.String("type"), c.String("in"), c.String("out"), c.Int64("max-text")))
			return nil
		},
	}
}
