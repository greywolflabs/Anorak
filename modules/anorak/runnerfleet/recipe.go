// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runnerfleet

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gitea.dev/modules/anorak/imageref"
	"gitea.dev/modules/json"
)

// GeneratorVersion goes into every recipe hash: change it whenever rendering or building changes how an image comes out
const GeneratorVersion = "anorak-fleet-image/1"

// HasRecipe reports whether the template's image is built rather than used as it is
func (img *Image) HasRecipe() bool {
	return len(img.Packages) > 0 || len(img.Run) > 0 || img.Containerfile != ""
}

const noManager = "image.packages needs a base image with apt, apk or dnf: use containerfile: instead"

// Generated is the Containerfile of a from/packages/run image, its base held to digest. It has no build context, so
// nothing can be copied in. The package manager is picked inside the builder, from the base image's os-release.
func Generated(img *Image, from imageref.Ref, digest string) string {
	var b strings.Builder
	b.WriteString("FROM " + from.Pinned(digest) + "\n")
	if len(img.Packages) > 0 {
		dnf := make([]string, len(img.Packages))
		for i, p := range img.Packages {
			name, ver, ok := strings.Cut(p, "=")
			dnf[i] = name
			if ok {
				dnf[i] += "-" + ver
			}
		}
		pkgs := strings.Join(img.Packages, " ")
		b.WriteString(`RUN set -eu; if [ ! -r /etc/os-release ]; then echo "` + noManager + `" >&2; exit 1; fi; . /etc/os-release; ` +
			`case " ${ID:-} ${ID_LIKE:-} " in ` +
			`*" debian "*|*" ubuntu "*) apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ` + pkgs + ` && rm -rf /var/lib/apt/lists/* ;; ` +
			`*" alpine "*) apk add --no-cache ` + pkgs + ` ;; ` +
			`*" fedora "*|*" rhel "*|*" centos "*) dnf install -y ` + strings.Join(dnf, " ") + ` && dnf clean all ;; ` +
			`*) echo "` + noManager + `" >&2; exit 1 ;; esac` + "\n")
	}
	for _, r := range img.Run {
		b.WriteString("RUN " + r + "\n")
	}
	return b.String()
}

// RecipeHash names what an image is built from; the same hash gives the same image, which is built once
func RecipeHash(builder, arch, contextTree, containerfile string) string {
	data, _ := json.Marshal([]string{GeneratorVersion, builder, arch, contextTree, containerfile})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Containerfile is a template's own Containerfile, checked
type Containerfile struct {
	lines []cfLine
	bases []imageref.Ref
}

type cfLine struct {
	raw   string // as written, continuations kept
	from  *imageref.Ref
	flags []string
	stage string
}

var (
	instructions = []string{
		"FROM", "RUN", "CMD", "LABEL", "MAINTAINER", "EXPOSE", "ENV", "ADD", "COPY", "ENTRYPOINT",
		"VOLUME", "USER", "WORKDIR", "ARG", "ONBUILD", "STOPSIGNAL", "HEALTHCHECK", "SHELL",
	}
	directiveRE = regexp.MustCompile(`^#\s*([A-Za-z]+)\s*=`)
	heredocRE   = regexp.MustCompile(`<<-?\s*["']?[A-Za-z_]`)
	stageRE     = regexp.MustCompile(`^[a-z][a-z0-9_.-]*$`)
	urlRE       = regexp.MustCompile(`^(?:[A-Za-z][A-Za-z0-9+.-]*://|git@)`)
)

// CheckContainerfile reads a template's Containerfile: its downloads must be in the recipe hash, so ADD takes no URL,
// every image a FROM names is pinned at build time (no variables), and --from names only an earlier stage. Heredocs and
// the escape directive, which this line reader doesn't follow, are refused. file is its path in messages.
func CheckContainerfile(file string, data []byte) (*Containerfile, Errors) {
	c := &Containerfile{}
	var errs Errors
	fail := func(line int, format string, args ...any) {
		errs = append(errs, &Error{File: file, Line: line, Message: fmt.Sprintf(format, args...)})
	}
	var stages []string
	seen := map[string]bool{}
	var logical, raw []string
	start, directives := 0, true
	phys := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	for i, l := range phys {
		trimmed := strings.TrimSpace(l)
		if directives && len(logical) == 0 {
			if m := directiveRE.FindStringSubmatch(trimmed); m != nil {
				if strings.EqualFold(m[1], "escape") {
					fail(i+1, "the escape directive isn't supported here")
				}
				continue
			}
			directives = false
		}
		if strings.HasPrefix(trimmed, "#") || trimmed == "" {
			if len(logical) > 0 {
				raw = append(raw, l)
			}
			continue
		}
		if len(logical) == 0 {
			start = i + 1
		}
		raw = append(raw, l)
		if body, cont := strings.CutSuffix(strings.TrimRight(l, " \t"), `\`); cont && i < len(phys)-1 {
			logical = append(logical, body)
			continue
		}
		logical = append(logical, l)
		text := strings.TrimSpace(strings.Join(logical, " "))
		line := cfLine{raw: strings.Join(raw, "\n")}
		logical, raw = nil, nil
		cmd, args := splitInstruction(text)
		if len(c.lines) == 0 && cmd != "FROM" && cmd != "ARG" {
			fail(start, "starts with %s: a Containerfile starts with FROM, or ARG before FROM", cmd)
		}
		if cmd == "FROM" {
			line.flags, line.from, line.stage = checkFrom(args, stages, func(f string, a ...any) { fail(start, f, a...) })
			if line.from != nil && !seen[line.from.String()] {
				seen[line.from.String()] = true
				c.bases = append(c.bases, *line.from)
			}
			stages = append(stages, line.stage)
		} else {
			checkInstruction(cmd, args, stages, false, func(f string, a ...any) { fail(start, f, a...) })
		}
		c.lines = append(c.lines, line)
	}
	if len(stages) == 0 && errs == nil {
		fail(0, "has no FROM")
	}
	if errs != nil {
		return nil, errs.sorted()
	}
	return c, nil
}

func splitInstruction(text string) (cmd, args string) {
	cmd, args, _ = strings.Cut(text, " ")
	if i := strings.IndexAny(cmd, "\t"); i >= 0 {
		cmd, args = cmd[:i], cmd[i+1:]+" "+args
	}
	return strings.ToUpper(cmd), strings.TrimSpace(args)
}

// checkFrom reads FROM [--platform=…] image [AS name]: scratch and earlier stages aren't pinned, any other image is
func checkFrom(args string, stages []string, fail func(string, ...any)) (flags []string, from *imageref.Ref, stage string) {
	f := strings.Fields(args)
	for len(f) > 0 && strings.HasPrefix(f[0], "--") {
		if !strings.HasPrefix(f[0], "--platform=") {
			fail("FROM takes only --platform, not %s", f[0])
		}
		flags, f = append(flags, f[0]), f[1:]
	}
	switch {
	case len(f) == 3 && strings.EqualFold(f[1], "AS"):
		stage = strings.ToLower(f[2])
		if !stageRE.MatchString(stage) || slices.Contains(stages, stage) {
			fail("%q isn't a new stage name", f[2])
		}
	case len(f) != 1:
		fail("FROM takes an image and an optional AS name")
		return flags, nil, ""
	}
	image := f[0]
	switch {
	case strings.EqualFold(image, "scratch") || slices.Contains(stages, strings.ToLower(image)):
		return flags, nil, stage
	case strings.Contains(image, "$"):
		fail("FROM %s: an image named by a variable can't be pinned", image)
		return flags, nil, stage
	}
	r, err := imageref.Parse(image)
	if err != nil {
		fail("FROM: %v", err)
		return flags, nil, stage
	}
	return flags, &r, stage
}

func checkInstruction(cmd, args string, stages []string, onbuild bool, fail func(string, ...any)) {
	if !slices.Contains(instructions, cmd) {
		fail("%s isn't a Containerfile instruction", cmd)
		return
	}
	switch cmd {
	case "ONBUILD":
		inner, innerArgs := splitInstruction(args)
		if onbuild || inner == "FROM" || inner == "ONBUILD" {
			fail("ONBUILD can't hold %s", inner)
			return
		}
		checkInstruction(inner, innerArgs, stages, true, fail)
	case "RUN", "ADD", "COPY":
		if heredocRE.MatchString(args) {
			fail("%s: heredocs aren't supported here", cmd)
			return
		}
		rest := args
		for strings.HasPrefix(rest, "--") {
			var flag string
			flag, rest, _ = strings.Cut(rest, " ")
			rest = strings.TrimSpace(rest)
			checkFlag(cmd, flag, stages, fail)
		}
		if cmd == "ADD" {
			checkAddSources(rest, fail)
		}
	}
}

// checkFlag lets --from and a --mount's from= name only an earlier stage, by name or number
func checkFlag(cmd, flag string, stages []string, fail func(string, ...any)) {
	var froms []string
	if v, ok := strings.CutPrefix(flag, "--from="); ok {
		froms = append(froms, v)
	}
	if v, ok := strings.CutPrefix(flag, "--mount="); ok && cmd == "RUN" {
		for kv := range strings.SplitSeq(v, ",") {
			k, val, _ := strings.Cut(kv, "=")
			switch {
			case strings.EqualFold(k, "from"):
				froms = append(froms, val)
			case strings.EqualFold(k, "type") && (strings.EqualFold(val, "secret") || strings.EqualFold(val, "ssh")):
				fail("RUN %s: image builds get no secrets or SSH agent", flag)
			}
		}
	}
	for _, from := range froms {
		n, err := strconv.Atoi(from)
		earlier := len(stages) - 1 // the current stage is the last one
		if (err == nil && n >= 0 && n < earlier) || (from != "" && slices.Contains(stages[:max(earlier, 0)], strings.ToLower(from))) {
			continue
		}
		fail("%s %s: from must name an earlier build stage, as an image there wouldn't be pinned", cmd, flag)
	}
}

func checkAddSources(rest string, fail func(string, ...any)) {
	var parts []string
	if strings.HasPrefix(rest, "[") {
		if err := json.Unmarshal([]byte(rest), &parts); err != nil {
			fail("ADD: %s isn't a JSON list", rest)
			return
		}
	} else {
		parts = strings.Fields(rest)
	}
	for i, src := range parts {
		if i == len(parts)-1 && len(parts) > 1 {
			break // the destination
		}
		switch {
		case strings.Contains(src, "$"):
			fail("ADD %s: a source named by a variable could be a download, which the recipe hash doesn't cover", src)
		case urlRE.MatchString(src):
			fail("ADD %s: downloads aren't in the recipe hash: put the file in the template's folder, or fetch it in a RUN line", src)
		}
	}
}

// Bases lists the images the FROM lines name, once each, in order
func (c *Containerfile) Bases() []imageref.Ref { return c.bases }

// Render writes the Containerfile with each image FROM held to its digest from digests, keyed by Ref.String()
func (c *Containerfile) Render(digests map[string]string) string {
	var b strings.Builder
	for _, l := range c.lines {
		if l.from == nil {
			b.WriteString(l.raw + "\n")
			continue
		}
		parts := append(append([]string{"FROM"}, l.flags...), l.from.Pinned(digests[l.from.String()]))
		if l.stage != "" {
			parts = append(parts, "AS", l.stage)
		}
		b.WriteString(strings.Join(parts, " ") + "\n")
	}
	return b.String()
}
