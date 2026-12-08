// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package user

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"gitea.dev/modules/util"

	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
)

// MaxUsernameLength is the longest name the sign-up and admin forms take (their MaxSize(40))
const MaxUsernameLength = 40

var (
	suggestDropRE     = regexp.MustCompile(`[^-.\w]`)
	suggestCollapseRE = regexp.MustCompile(`([-._])[-._]+`)
)

// SuggestUsername derives a username from an email's local part, or "" when what is left isn't usable
func SuggestUsername(email string) string {
	local, _, _ := strings.CutLast(email, "@")
	local, _, _ = strings.Cut(local, "+")
	// a chain of its own each time, as a chain keeps state and invite links call this concurrently
	fold := transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC)
	name, _, err := transform.String(fold, globalVars().customCharsReplacement.Replace(local))
	if err != nil {
		return ""
	}
	name = suggestDropRE.ReplaceAllLiteralString(strings.ToLower(name), "")
	name = strings.Trim(suggestCollapseRE.ReplaceAllString(name, "$1"), "-._")
	if CheckNewUsername(name) != nil {
		return ""
	}
	return name
}

// CheckNewUsername checks a new name with CreateUser's rules and the forms' length limit, without the database
func CheckNewUsername(name string) error {
	if utf8.RuneCountInString(name) > MaxUsernameLength {
		return util.NewInvalidArgumentErrorf("name is longer than %d characters", MaxUsernameLength)
	}
	return IsUsableUsername(name)
}

// SuggestFreeUsername is SuggestUsername with -2, -3 and so on added while the name is taken, "" past -9
func SuggestFreeUsername(ctx context.Context, email string) (string, error) {
	base := SuggestUsername(email)
	if base == "" {
		return "", nil
	}
	for n := 1; n <= 9; n++ {
		name := base
		if n > 1 {
			name = fmt.Sprintf("%s-%d", base, n)
		}
		if CheckNewUsername(name) != nil {
			return "", nil // too long with its number
		}
		taken, err := IsUserExist(ctx, 0, name)
		if err != nil || !taken {
			return name, err
		}
	}
	return "", nil
}
