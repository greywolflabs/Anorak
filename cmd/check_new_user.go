// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package cmd

import (
	"context"
	"errors"
	"fmt"
	"unicode/utf8"

	"gitea.dev/models/db"
	user_model "gitea.dev/models/user"
	pwd "gitea.dev/modules/auth/password"
	"gitea.dev/modules/setting"

	"github.com/urfave/cli/v3"
)

// newCheckNewUserCommand reads no config and writes nothing, so the install can run it as root on the binary it is
// about to install, before Anorak is installed
func newCheckNewUserCommand() *cli.Command {
	return &cli.Command{
		Name:  "check-new-user",
		Usage: "Check a new account's username, email or password against Anorak's rules, or suggest a username",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "username", Usage: "Username"},
			&cli.StringFlag{Name: "email", Usage: "Email address"},
			&cli.StringFlag{
				Name:      "password-file",
				Usage:     `Read the password from this file, or from standard input for "-"`,
				TakesFile: true,
			},
			&cli.StringFlag{
				Name:  "suggest-from-email",
				Usage: "Print a username made from this email address, or nothing when none is usable",
			},
		},
		Action: runCheckNewUser,
	}
}

func runCheckNewUser(_ context.Context, c *cli.Command) error {
	checks := c.IsSet("username") || c.IsSet("email") || c.IsSet("password-file")
	if c.IsSet("suggest-from-email") {
		if checks {
			return errors.New("--suggest-from-email goes alone")
		}
		if name := user_model.SuggestUsername(c.String("suggest-from-email")); name != "" {
			cprintln(c, name)
		}
		return nil
	}
	if !checks {
		return errors.New("give --username, --email or --password-file to check")
	}
	if c.IsSet("username") {
		if err := checkNewUsername(c.String("username")); err != nil {
			return err
		}
	}
	if c.IsSet("email") {
		if email := c.String("email"); email == "" {
			return errors.New("an email address is needed")
		} else if utf8.RuneCountInString(email) > 254 || user_model.ValidateEmail(email) != nil { // 254: the forms' limit
			return fmt.Errorf("%s isn't a valid email address", email)
		}
	}
	if c.IsSet("password-file") {
		password, err := readPasswordFile(c)
		if err != nil {
			return err
		}
		return checkNewPassword(password)
	}
	return nil
}

func checkNewUsername(name string) error {
	err := user_model.CheckNewUsername(name)
	switch {
	case err == nil:
		return nil
	case name == "":
		return errors.New("a username is needed")
	case utf8.RuneCountInString(name) > user_model.MaxUsernameLength:
		return fmt.Errorf("a username has at most %d characters", user_model.MaxUsernameLength)
	case db.IsErrNameReserved(err) || db.IsErrNamePatternNotAllowed(err):
		return fmt.Errorf("%s is reserved", name)
	case db.IsErrNameCharsNotAllowed(err):
		return fmt.Errorf("%s can't be a username: letters, digits, '-', '_' and '.', starting and ending with a letter or digit, never two of '-_.' in a row", name)
	}
	return err
}

func checkNewPassword(password string) error {
	cfg, err := setting.NewConfigProviderFromData("") // the install writes no password rules, so the defaults are its rules
	if err != nil {
		return err
	}
	setting.LoadPasswordRules(cfg)
	if len(password) < setting.MinPasswordLength {
		return fmt.Errorf("a password needs at least %d characters", setting.MinPasswordLength)
	}
	if utf8.RuneCountInString(password) > 255 { // the sign-in form takes no more
		return errors.New("a password has at most 255 characters")
	}
	if !pwd.IsComplexEnough(password) {
		return errors.New("the password doesn't meet the PASSWORD_COMPLEXITY rules")
	}
	return nil
}
