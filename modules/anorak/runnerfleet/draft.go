// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runnerfleet

import (
	"cmp"
	"encoding/xml"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"

	"golang.org/x/mod/modfile"
)

// DraftFiles are the root files a draft reads, each up to MaxFileSize
var DraftFiles = []string{"go.mod", "pom.xml", "build.gradle", "build.gradle.kts", "pyproject.toml", ".python-version", "package.json", ".nvmrc"}

// Stacks are the stacks a draft picks an image for, in the order a tie goes
var Stacks = []string{"go", "maven", "gradle", "python", "node", "rust"}

// LangShare is a repository language's share of its code, in percent
type LangShare struct {
	Language string
	Percent  float64
}

// Draft is a runner template drafted from a repository's files and languages
type Draft struct {
	Name         string
	File         string
	Content      string
	Signals      []DraftSignal
	Alternatives []DraftAlternative
	Notes        []string
}

type DraftSignal struct {
	File  string `json:"file"`
	Found string `json:"found"`
}

type DraftAlternative struct {
	Stack string `json:"stack"`
	From  string `json:"from"`
}

const (
	defaultJava = 21
	noteDefault = "%s names no version a draft reads, so it takes %s: change it to the version you build with"
)

// languageStacks maps languages to stacks; Java goes to maven with a pom.xml, else gradle
var languageStacks = map[string]string{"Go": "go", "Kotlin": "gradle", "Python": "python", "JavaScript": "node", "TypeScript": "node", "Rust": "rust"}

// DraftTemplate drafts a runner template that runs jobs in the official image of the repository's stack: from its
// manifests, else its languages, the largest share winning; stack picks another. The image is "from" only, so it
// applies without a build.
func DraftTemplate(files map[string][]byte, langs []LangShare, stack, name string) (*Draft, error) {
	if stack != "" && !slices.Contains(Stacks, stack) {
		return nil, fmt.Errorf("stack is one of %s", strings.Join(Stacks, ", "))
	}
	d := &Draft{}
	shares := map[string]float64{}
	found := map[string]bool{}
	for _, l := range langs {
		s := languageStacks[l.Language]
		if l.Language == "Java" {
			s = "gradle"
			if files["pom.xml"] != nil {
				s = "maven"
			}
		}
		if s != "" {
			shares[s] += l.Percent
			found[s] = true
		}
	}
	for s, names := range map[string][]string{"go": {"go.mod"}, "maven": {"pom.xml"}, "gradle": {"build.gradle", "build.gradle.kts"}, "python": {"pyproject.toml", ".python-version"}, "node": {"package.json", ".nvmrc"}} {
		if slices.ContainsFunc(names, func(n string) bool { return files[n] != nil }) {
			found[s] = true
		}
	}
	var candidates []string
	for _, s := range Stacks {
		if found[s] {
			candidates = append(candidates, s)
		}
	}
	slices.SortStableFunc(candidates, func(a, b string) int { return cmp.Compare(shares[b], shares[a]) })
	if len(langs) > 0 {
		parts := make([]string, 0, len(langs))
		for _, l := range langs {
			parts = append(parts, fmt.Sprintf("%s %.1f%%", l.Language, l.Percent))
		}
		d.Signals = append(d.Signals, DraftSignal{File: "languages", Found: strings.Join(parts, ", ")})
	}
	switch {
	case stack != "":
	case len(candidates) > 0:
		stack = candidates[0]
	case len(langs) > 0:
		return nil, fmt.Errorf("no image for %s: write the template with list_runner_templates' format", langs[0].Language)
	default:
		return nil, fmt.Errorf("found none of %s and no languages: give stack", strings.Join(DraftFiles, ", "))
	}
	from := d.image(stack, files, true)
	for _, s := range candidates {
		if s != stack {
			d.Alternatives = append(d.Alternatives, DraftAlternative{Stack: s, From: d.image(s, files, false)})
		}
	}
	d.Name = cmp.Or(name, stack)
	if !nameRE.MatchString(d.Name) {
		return nil, errors.New("name is " + nameRule)
	}
	d.File = TemplatesDir + "/" + d.Name + ".yaml"
	content, err := pipeline.NewRunnerTemplate(pipeline.RunnerTemplateFields{Labels: []string{d.Name}, From: from})
	if err != nil {
		return nil, err
	}
	if _, problems := ParseTemplate(d.Name, content); problems != nil {
		return nil, problems
	}
	d.Content = string(content)
	d.Notes = append(d.Notes, "It takes 2 CPUs, 3G of memory and one job per runner by default: add resources: or lifetime: to change that. To add tools the image lacks, list them under image: packages:, which builds an image on top and needs packages turned on.")
	return d, nil
}

// image is a stack's official image at the version its files name, noting their signals and any default it took
func (d *Draft) image(stack string, files map[string][]byte, note bool) string {
	signal := func(file, found string) {
		if note {
			d.Signals = append(d.Signals, DraftSignal{File: file, Found: found})
		}
	}
	fallback := func(why, image string) string {
		if note {
			d.Notes = append(d.Notes, fmt.Sprintf(noteDefault, why, image))
		}
		return image
	}
	switch stack {
	case "go":
		if v, file := goVersion(files["go.mod"]); v != "" {
			signal("go.mod", file)
			return "golang:" + v
		}
		return fallback(cmp.Or(fileIf(files, "go.mod"), "the repository"), "golang:1")
	case "maven":
		if v, found := mavenJava(files["pom.xml"]); v > 0 {
			signal("pom.xml", found)
			return fmt.Sprintf("maven:3-eclipse-temurin-%d", v)
		}
		return fallback(cmp.Or(fileIf(files, "pom.xml"), "the repository"), fmt.Sprintf("maven:3-eclipse-temurin-%d", defaultJava))
	case "gradle":
		for _, f := range []string{"build.gradle.kts", "build.gradle"} {
			if v, found := gradleJava(files[f]); v > 0 {
				signal(f, found)
				return fmt.Sprintf("gradle:jdk%d", v)
			}
		}
		return fallback(cmp.Or(fileIf(files, "build.gradle.kts"), fileIf(files, "build.gradle"), "the repository"), fmt.Sprintf("gradle:jdk%d", defaultJava))
	case "python":
		if line, _, _ := strings.Cut(string(files[".python-version"]), "\n"); majorMinorRE.MatchString(strings.TrimSpace(line)) {
			v := majorMinorRE.FindStringSubmatch(strings.TrimSpace(line))
			signal(".python-version", strings.TrimSpace(line))
			return "python:" + v[1] + "." + v[2]
		}
		if c := pythonConstraint(files["pyproject.toml"]); c != "" {
			if major, minor, ok := lowerBound(c, false); ok {
				signal("pyproject.toml", "python "+c)
				if minor < 0 {
					return fmt.Sprintf("python:%d", major)
				}
				return fmt.Sprintf("python:%d.%d", major, minor)
			}
			return fallback("pyproject.toml's python "+c, "python:3")
		}
		return fallback(cmp.Or(fileIf(files, ".python-version"), fileIf(files, "pyproject.toml"), "the repository"), "python:3")
	case "node":
		if line, _, _ := strings.Cut(strings.TrimSpace(string(files[".nvmrc"])), "\n"); line != "" {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "lts/") || line == "node" {
				signal(".nvmrc", line)
				return "node:lts"
			}
			if major, _, ok := lowerBound(line, true); ok {
				signal(".nvmrc", line)
				return fmt.Sprintf("node:%d", major)
			}
		}
		var pkg struct {
			Engines struct {
				Node string `json:"node"`
			} `json:"engines"`
		}
		if json.Unmarshal(files["package.json"], &pkg) == nil && pkg.Engines.Node != "" {
			if major, _, ok := lowerBound(pkg.Engines.Node, true); ok {
				signal("package.json", "engines.node "+pkg.Engines.Node)
				return fmt.Sprintf("node:%d", major)
			}
			return fallback("package.json's engines.node "+pkg.Engines.Node, "node:lts")
		}
		return fallback(cmp.Or(fileIf(files, ".nvmrc"), fileIf(files, "package.json"), "the repository"), "node:lts")
	default: // rust, from its language alone
		return "rust:1"
	}
}

func fileIf(files map[string][]byte, name string) string {
	if files[name] != nil {
		return name
	}
	return ""
}

var (
	majorMinorRE = regexp.MustCompile(`^v?(\d+)\.(\d+)`)
	goVersionRE  = regexp.MustCompile(`^(?:go)?(\d+)\.(\d+)`)
	javaRE       = regexp.MustCompile(`^(?:1\.)?(\d+)`)
	gradleRE     = []*regexp.Regexp{
		regexp.MustCompile(`JavaLanguageVersion\.of\(\s*["']?(\d+)`),
		regexp.MustCompile(`JavaVersion\.VERSION_(?:1_)?(\d+)`),
		regexp.MustCompile(`(?m)^\s*(?:java\.)?sourceCompatibility\s*=\s*['"]?(?:1\.)?(\d+)`),
	}
	tomlSectionRE   = regexp.MustCompile(`(?m)^\s*\[([^\]]+)\]\s*$`)
	requiresPython  = regexp.MustCompile(`(?m)^\s*requires-python\s*=\s*["']([^"']+)["']`)
	poetryPython    = regexp.MustCompile(`(?m)^\s*python\s*=\s*["']([^"']+)["']`)
	clauseRE        = regexp.MustCompile(`^(>=|>|==|~=|~>|\^|~|=)?v?(\d+)(?:\.(\d+|[x*]))?`)
	operatorSpaceRE = regexp.MustCompile(`([<>=~^!]+)\s+`)
	limitRE         = regexp.MustCompile(`^(<=|<|!=)v?(\d+)(?:\.(\d+))?`)
)

// goVersion is go.mod's toolchain version, else its go line, as major.minor
func goVersion(data []byte) (string, string) {
	if data == nil {
		return "", ""
	}
	f, err := modfile.Parse("go.mod", data, nil)
	if err != nil { // a newer Go's directive: the lax parse skips it, and the toolchain line with it
		if f, err = modfile.ParseLax("go.mod", data, nil); err != nil {
			return "", ""
		}
	}
	if f.Toolchain != nil {
		if m := goVersionRE.FindStringSubmatch(f.Toolchain.Name); m != nil {
			return m[1] + "." + m[2], "toolchain " + f.Toolchain.Name
		}
	}
	if f.Go != nil {
		if m := goVersionRE.FindStringSubmatch(f.Go.Version); m != nil {
			return m[1] + "." + m[2], "go " + f.Go.Version
		}
	}
	return "", ""
}

// mavenJava is the Java version pom.xml builds for, a ${property} resolved one level through its properties
func mavenJava(data []byte) (int, string) {
	if data == nil {
		return 0, ""
	}
	var pom struct {
		Properties struct {
			Items []struct {
				XMLName xml.Name
				Value   string `xml:",chardata"`
			} `xml:",any"`
		} `xml:"properties"`
		Plugins []struct {
			ArtifactID string `xml:"artifactId"`
			Release    string `xml:"configuration>release"`
		} `xml:"build>plugins>plugin"`
	}
	if xml.Unmarshal(data, &pom) != nil {
		return 0, ""
	}
	props := map[string]string{}
	for _, p := range pom.Properties.Items {
		props[p.XMLName.Local] = strings.TrimSpace(p.Value)
	}
	resolve := func(v string) string {
		if name, ok := strings.CutPrefix(v, "${"); ok && strings.HasSuffix(name, "}") {
			return props[strings.TrimSuffix(name, "}")]
		}
		return v
	}
	try := func(name, v string) (int, string) {
		if m := javaRE.FindStringSubmatch(resolve(v)); m != nil {
			n, _ := strconv.Atoi(m[1])
			return n, name + " " + v
		}
		return 0, ""
	}
	for _, name := range []string{"maven.compiler.release", "maven.compiler.source", "java.version"} {
		if v := props[name]; v != "" {
			return try(name, v)
		}
	}
	for _, p := range pom.Plugins {
		if p.ArtifactID == "maven-compiler-plugin" && p.Release != "" {
			return try("maven-compiler-plugin release", strings.TrimSpace(p.Release))
		}
	}
	return 0, ""
}

// gradleJava is the Java version a Gradle build file names in its toolchain or compatibility
func gradleJava(data []byte) (int, string) {
	for _, re := range gradleRE {
		if m := re.FindSubmatch(data); m != nil {
			n, _ := strconv.Atoi(string(m[1]))
			return n, strings.TrimSpace(string(m[0]))
		}
	}
	return 0, ""
}

// pythonConstraint is pyproject.toml's requires-python, else Poetry's python dependency
func pythonConstraint(data []byte) string {
	if m := requiresPython.FindSubmatch(data); m != nil {
		return string(m[1])
	}
	sections := tomlSectionRE.FindAllSubmatchIndex(data, -1)
	for i, s := range sections {
		if strings.TrimSpace(string(data[s[2]:s[3]])) != "tool.poetry.dependencies" {
			continue
		}
		end := len(data)
		if i+1 < len(sections) {
			end = sections[i+1][0]
		}
		if m := poetryPython.FindSubmatch(data[s[1]:end]); m != nil {
			return string(m[1])
		}
	}
	return ""
}

// lowerBound is the lowest version a constraint takes: the largest lower bound of the clauses of each alternative, the
// lowest of the alternatives; minor is -1 when it names none, or always with majorOnly, for images tagged by major. An
// alternative counts only when its pick meets all its clauses, so one with a strict > or only upper bounds has none.
func lowerBound(constraint string, majorOnly bool) (major, minor int, ok bool) {
	for alt := range strings.SplitSeq(operatorSpaceRE.ReplaceAllString(constraint, "$1"), "||") {
		altMajor, altMinor, altOK := 0, -1, false
		var limits []string
		for _, c := range strings.FieldsFunc(alt, func(r rune) bool { return r == ',' || r == ' ' }) {
			if strings.HasPrefix(c, "<") || strings.HasPrefix(c, "!") {
				limits = append(limits, c)
				continue
			}
			m := clauseRE.FindStringSubmatch(c)
			if m == nil {
				continue
			}
			if m[1] == ">" { // the next version above it isn't known here
				altOK = false
				break
			}
			maj, _ := strconv.Atoi(m[2])
			mi, err := strconv.Atoi(m[3])
			if err != nil {
				mi = -1 // x, * or none: any minor
			}
			switch { // the upper bound a clause also sets
			case m[1] == "^" && maj == 0 && mi >= 0:
				limits = append(limits, fmt.Sprintf("<0.%d", mi+1))
			case m[1] == "^" || m[1] == "~>" || m[1] == "~=" || m[1] == "~" && mi < 0:
				limits = append(limits, fmt.Sprintf("<%d", maj+1))
			case m[1] == "~":
				limits = append(limits, fmt.Sprintf("<%d.%d", maj, mi+1))
			case (m[1] == "" || m[1] == "=" || m[1] == "==") && !majorOnly: // a pin's major tag is close enough
				limits = append(limits, "<="+strings.TrimLeft(c, "=v"))
			}
			if majorOnly {
				mi = -1
			}
			if !altOK || maj > altMajor || maj == altMajor && mi > altMinor {
				altMajor, altMinor, altOK = maj, mi, true
			}
		}
		if altOK && withinLimits(altMajor, altMinor, limits) && (!ok || altMajor < major || altMajor == major && altMinor < minor) {
			major, minor, ok = altMajor, altMinor, true
		}
	}
	return major, minor, ok
}

// withinLimits reports whether a pick meets every <, <= and != clause; a pick of any minor (minor -1) has to meet
// them with every minor of its major
func withinLimits(major, minor int, limits []string) bool {
	for _, l := range limits {
		m := limitRE.FindStringSubmatch(l)
		if m == nil {
			return false
		}
		maj, _ := strconv.Atoi(m[2])
		mi, err := strconv.Atoi(m[3])
		hasMinor := err == nil
		var bad bool
		switch {
		case minor < 0 || !hasMinor:
			bad = m[1] == "<" && major >= maj ||
				m[1] == "<=" && (major > maj || major == maj && hasMinor) ||
				m[1] == "!=" && major == maj && (!hasMinor || minor < 0)
		default:
			c := cmp.Or(cmp.Compare(major, maj), cmp.Compare(minor, mi))
			bad = m[1] == "<" && c >= 0 || m[1] == "<=" && c > 0 || m[1] == "!=" && c == 0
		}
		if bad {
			return false
		}
	}
	return true
}
