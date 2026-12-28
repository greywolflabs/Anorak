// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build ignore

package main

import (
	"flag"
	"fmt"
	"os"

	"gitea.dev/build/versionfile"
)

// Prints https://anorak.sh/version.json for a release tag, from the docs site's changelog page:
//
//	go run build/anorak-version.go -tag v1.2.3 -changelog docs/site/src/content/docs/changelog.md -date 2026-12-27
func main() {
	tag := flag.String("tag", "", "the release tag, like v1.2.3")
	changelog := flag.String("changelog", "", "the changelog page's Markdown")
	date := flag.String("date", "", "the tag's date, YYYY-MM-DD, for a release without a dated section")
	flag.Parse()
	page, err := os.ReadFile(*changelog)
	if err == nil {
		var b []byte
		if b, err = versionfile.Build(*tag, page, *date); err == nil {
			_, err = os.Stdout.Write(b)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
