// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package runnerfleet reads the instance fleet's runner templates, the files in a CI repo's runners/ folder
// (docs/anorak/design.md, Runner fleet). Callers hand it the files; it reads no repository itself.
package runnerfleet

import (
	"fmt"
	"math"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"gitea.dev/modules/anorak/pipeline"

	"go.yaml.in/yaml/v4"
)

const (
	Dir            = "runners"
	TemplatesDir   = Dir + "/templates"
	FleetFile      = Dir + "/fleet.yaml"
	MaxFileSize    = 64 * 1024
	MaxTemplates   = 64
	MaxPerTemplate = 32
	MaxTotal       = 64
	MaxErrors      = 50
	// MaxEntries bounds what a caller lists of each folder: templates, their build context folders and a few others.
	MaxEntries = 4 * MaxTemplates

	DefaultCPU    = 2.0
	DefaultMemory = 3 * 1024 * 1024 * 1024
)

type Lifetime string

const (
	PerJob    Lifetime = "per-job"
	LongLived Lifetime = "long-lived"
)

type Template struct {
	Name     string // the file name without .yaml
	Labels   []string
	Image    Image
	CPU      float64
	Memory   int64 // bytes
	Lifetime Lifetime
	Repos    []string // owner/name, lowercased; none is an open template
	JobsFrom *JobsFrom
	Secrets  []string // nil when left out, which is none on a restricted template
	Cache    []string // absolute paths in the job container
	Context  string   // a containerfile's build context folder's git tree ID, which the caller notes
}

// Restricted reports whether the template takes only its repos' jobs.
func (t *Template) Restricted() bool { return len(t.Repos) > 0 }

type Image struct {
	From          string
	Packages      []string
	Run           []string
	Containerfile string // a file in runners/templates/<name>/, which replaces From, Packages and Run
}

// JobsFrom limits which of the repos' runs a restricted template takes; a nil list is any.
type JobsFrom struct {
	Refs   []string
	Events []string
}

type Fleet struct {
	Templates []*Template    // by name
	Counts    map[string]int // runners per template, 0 for one fleet.yaml leaves out
}

// Labels maps each label the fleet's templates take to its template.
func (f *Fleet) Labels() map[string]string {
	labels := map[string]string{}
	for _, t := range f.Templates {
		for _, l := range t.Labels {
			labels[l] = t.Name
		}
	}
	return labels
}

func (f *Fleet) Total() int {
	total := 0
	for _, n := range f.Counts {
		total += n
	}
	return total
}

type EntryKind int

const (
	EntryFile EntryKind = iota
	EntryDir
	EntryOther // a symlink or submodule
)

// Entry is a path under runners/ as the git tree lists it. Data is read for .yaml files only, up to MaxFileSize+1 bytes.
type Entry struct {
	Path string
	Kind EntryKind
	Size int64
	Data []byte
}

var (
	nameRE     = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)
	labelRE    = regexp.MustCompile(`^[a-z][a-z0-9.-]{0,30}$`) // dots too, for runs-on: ubuntu-24.04
	imageRE    = regexp.MustCompile(`^(?:[a-z0-9.-]+(?::[0-9]+)?/)?[a-z0-9]+(?:[._-][a-z0-9]+)*(?:/[a-z0-9]+(?:[._-][a-z0-9]+)*)*(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?(?:@sha256:[a-f0-9]{64})?$`)
	packageRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9.+_-]*(=[A-Za-z0-9.+:~_-]+)?$`)
	fileNameRE = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	memoryRE   = regexp.MustCompile(`^([1-9][0-9]{0,6})([MmGg])$`)
	repoRE     = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	secretRE   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	cacheRE    = regexp.MustCompile(`^(/[A-Za-z0-9._@+-]+)+$`)
	countRE    = regexp.MustCompile(`^[0-9]+$`)
)

// Events lists the events a restricted template may take jobs from. Pull request, comment and workflow_run events stay
// out: people outside the repo can set them off.
var Events = []string{"push", "release", "workflow_dispatch", "schedule", "create", "delete"}

const (
	nameRule  = "a lowercase letter, then lowercase letters, digits or dashes, up to 31 characters"
	labelRule = "a lowercase letter, then lowercase letters, digits, dots or dashes, up to 31 characters"
)

type parsed struct {
	t                 *Template
	labelLines        map[string]int
	containerfileLine int
}

// ParseTemplate reads runners/templates/<name>.yaml.
func ParseTemplate(name string, data []byte) (*Template, Errors) {
	res, errs := parseTemplate(name, data)
	if errs != nil {
		return nil, errs.sorted()
	}
	return res.t, nil
}

func parseTemplate(name string, data []byte) (*parsed, Errors) {
	p := &parser{file: TemplatesDir + "/" + name + ".yaml"}
	if !nameRE.MatchString(name) {
		p.add(nil, "", "template names are %s", nameRule)
	}
	root, errs := decode(p.file, data)
	if errs != nil {
		return nil, append(p.errs, errs...)
	}
	t := &Template{Name: name, CPU: DefaultCPU, Memory: DefaultMemory, Lifetime: PerJob}
	res := &parsed{t: t, labelLines: map[string]int{}}
	m := p.keys(root, "", "labels", "image", "resources", "lifetime", "repos", "takes-jobs-from", "secrets", "cache")

	if kv, ok := m["labels"]; ok {
		t.Labels = p.strs(kv.val, "labels", 1, 8, strings.ToLower, func(l string) string {
			switch {
			case !labelRE.MatchString(l):
				return fmt.Sprintf("%s isn't a label: labels are %s", l, labelRule)
			case l == pipeline.AnorakLabel:
				return "anorak is the label of the jobs Anorak runs itself, which no runner may take"
			}
			return ""
		}, strings.ToLower)
		for _, item := range kv.val.Content {
			if _, has := res.labelLines[strings.ToLower(item.Value)]; !has {
				res.labelLines[strings.ToLower(item.Value)] = item.Line
			}
		}
	} else {
		p.add(root, "labels", "required: the runs-on labels this template's runners take")
	}

	if kv, ok := m["image"]; ok {
		res.containerfileLine = p.image(name, kv.val, &t.Image)
	} else {
		p.add(root, "image", "required: the job image, with from or containerfile")
	}

	if kv, ok := m["resources"]; ok {
		r := p.keys(kv.val, "resources", "cpu", "memory")
		if c, ok := r["cpu"]; ok {
			tag := c.val.ShortTag()
			v, err := strconv.ParseFloat(c.val.Value, 64)
			if c.val.Kind != yaml.ScalarNode || (tag != "!!int" && tag != "!!float") || err != nil || math.IsNaN(v) || v < 0.1 || v > 256 {
				p.add(c.val, "resources.cpu", "must be a number of CPUs from 0.1 to 256")
			} else {
				t.CPU = v
			}
		}
		if mem, ok := r["memory"]; ok {
			if size, ok := p.memory(mem.val); ok {
				t.Memory = size
			}
		}
	}

	if kv, ok := m["lifetime"]; ok {
		if s, ok := p.str(kv.val, "lifetime"); ok {
			if l := Lifetime(s); l == PerJob || l == LongLived {
				t.Lifetime = l
			} else {
				p.add(kv.val, "lifetime", "must be per-job or long-lived")
			}
		}
	}

	if kv, ok := m["repos"]; ok {
		t.Repos = p.strs(kv.val, "repos", 1, 64, strings.ToLower, func(r string) string {
			owner, repo, _ := strings.Cut(r, "/")
			if !repoRE.MatchString(r) || owner == "." || owner == ".." || repo == "." || repo == ".." {
				return r + " isn't a repository like owner/name"
			}
			return ""
		}, strings.ToLower)
	}
	_, hasRepos := m["repos"]
	for _, field := range []string{"takes-jobs-from", "secrets", "cache"} {
		if kv, ok := m[field]; ok && !hasRepos {
			p.add(kv.key, field, "%s needs repos: list the repos whose jobs this template takes", field)
		}
	}

	if kv, ok := m["takes-jobs-from"]; ok {
		f := p.keys(kv.val, "takes-jobs-from", "refs", "events")
		if kv.val.Kind == yaml.MappingNode && len(f) == 0 {
			p.add(kv.val, "takes-jobs-from", "needs refs, events or both")
		}
		jobs := &JobsFrom{}
		if refs, ok := f["refs"]; ok {
			jobs.Refs = p.strs(refs.val, "takes-jobs-from.refs", 1, 32, nil, refProblem, identity)
		}
		if events, ok := f["events"]; ok {
			jobs.Events = p.strs(events.val, "takes-jobs-from.events", 1, 16, nil, eventProblem, identity)
		}
		t.JobsFrom = jobs
	}

	if kv, ok := m["secrets"]; ok {
		t.Secrets = p.strs(kv.val, "secrets", 0, 64, nil, func(s string) string {
			upper := strings.ToUpper(s)
			switch {
			case !secretRE.MatchString(s):
				return s + " isn't a secret name: letters, digits and underscores, not starting with a digit"
			case strings.HasPrefix(upper, "GITEA_") || strings.HasPrefix(upper, "GITHUB_") || upper == "CI":
				return s + " is a name Actions keeps for itself"
			}
			return ""
		}, strings.ToUpper)
	}

	if kv, ok := m["cache"]; ok {
		t.Cache = p.strs(kv.val, "cache", 1, 8, nil, cacheProblem, identity)
		for i, c := range t.Cache {
			for _, other := range t.Cache[:i] {
				if pathsOverlap(c, other) {
					p.add(kv.val, "cache", "%s and %s overlap: one is inside the other", other, c)
				}
			}
		}
	}

	return res, p.errs
}

func identity(s string) string { return s }

// actMounts are what act_runner 0.6.1 and Docker mount in every job container; a cache on, in or around one would hide
// it or be hidden
var actMounts = []string{
	"/workspace", "/run/act", "/opt/hostedtoolcache", "/var/run/docker.sock", "/run/docker.sock", "/etc/hosts", "/etc/hostname", "/etc/resolv.conf",
	"/proc", "/sys", "/dev",
}

func cacheProblem(c string) string {
	if len(c) > 255 || !cacheRE.MatchString(c) || path.Clean(c) != c {
		return c + " isn't an absolute path in the job container, like /root/.cache/go-build"
	}
	for _, m := range actMounts {
		if pathsOverlap(c, m) {
			return c + " overlaps " + m + ", which act_runner mounts itself"
		}
	}
	return ""
}

func pathsOverlap(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

// image reads image: and gives the line of its containerfile, 0 for none.
func (p *parser) image(name string, n *yaml.Node, img *Image) int {
	m := p.keys(n, "image", "from", "packages", "run", "containerfile")
	if n.Kind != yaml.MappingNode {
		return 0
	}
	if cf, ok := m["containerfile"]; ok {
		if len(m) > 1 {
			p.add(cf.key, "image.containerfile", "containerfile replaces from, packages and run")
			return 0
		}
		s, ok := p.str(cf.val, "image.containerfile")
		if !ok {
			return 0
		}
		if len(s) > 255 || !fileNameRE.MatchString(s) || s == "." || s == ".." {
			p.add(cf.val, "image.containerfile", "must be the name of a file in the template's folder %s/%s/", TemplatesDir, name)
			return 0
		}
		img.Containerfile = s
		return cf.val.Line
	}
	if from, ok := m["from"]; !ok {
		p.add(n, "image", "needs from, or containerfile")
	} else if s, ok := p.str(from.val, "image.from"); ok {
		if len(s) > 255 || !imageRE.MatchString(s) {
			p.add(from.val, "image.from", "must be an image reference like golang:1.27")
		} else {
			img.From = s
		}
	}
	if kv, ok := m["packages"]; ok {
		img.Packages = p.strs(kv.val, "image.packages", 0, 64, nil, func(s string) string {
			if len(s) > 128 || !packageRE.MatchString(s) {
				return s + " isn't a package like git or git=1:2.47.0"
			}
			return ""
		}, identity)
	}
	if kv, ok := m["run"]; ok {
		img.Run = p.strs(kv.val, "image.run", 0, 32, nil, func(s string) string {
			switch {
			case strings.ContainsAny(s, "\r\n\x00"):
				return "a run line can't hold a line break: each is one RUN line"
			case s == "" || len(s) > 4096:
				return "a run line holds 1 to 4096 characters"
			case strings.HasPrefix(s, "-"):
				return "a run line can't start with a RUN flag: use containerfile: for those"
			case strings.HasSuffix(strings.TrimRight(s, " \t"), `\`):
				return "a run line can't end with a backslash, which would join it to the next"
			case heredocRE.MatchString(s):
				return "a run line can't hold a heredoc, whose text would be the lines after it"
			}
			return ""
		}, nil)
	}
	return 0
}

func (p *parser) memory(n *yaml.Node) (int64, bool) {
	const rule = "must be a size like 512M or 3G, from 64M to 1024G"
	s, ok := p.str(n, "resources.memory")
	if !ok {
		return 0, false
	}
	m := memoryRE.FindStringSubmatch(s)
	if m == nil {
		p.add(n, "resources.memory", rule)
		return 0, false
	}
	v, _ := strconv.ParseInt(m[1], 10, 64)
	if strings.EqualFold(m[2], "g") {
		v *= 1024
	}
	if v < 64 || v > 1024*1024 {
		p.add(n, "resources.memory", rule)
		return 0, false
	}
	return v * 1024 * 1024, true
}

func refProblem(r string) string {
	rest, ok := strings.CutPrefix(r, "refs/heads/")
	if !ok {
		rest, ok = strings.CutPrefix(r, "refs/tags/")
	}
	switch {
	case !ok || rest == "":
		return r + " isn't a full branch or tag ref like refs/heads/main"
	case len(r) > 255, strings.ContainsAny(r, "~^:?*[\\"), strings.Contains(r, ".."), strings.Contains(r, "//"),
		strings.Contains(r, "@{"), strings.Contains(r, "/."), strings.HasSuffix(r, "/"), strings.HasSuffix(r, "."),
		strings.HasSuffix(r, ".lock"), strings.IndexFunc(r, func(c rune) bool { return unicode.IsSpace(c) || unicode.IsControl(c) }) >= 0:
		return r + " isn't a valid git ref; refs match exactly, without wildcards"
	}
	return ""
}

func eventProblem(e string) string {
	switch {
	case slices.Contains(Events, e):
		return ""
	case strings.HasPrefix(e, "pull_request"):
		return e + ": pull request events never run on a restricted template"
	}
	return fmt.Sprintf("%s isn't an event a restricted template takes: %s", e, strings.Join(Events, ", "))
}

// ParseFleet reads runners/fleet.yaml: how many runners of each template.
func ParseFleet(data []byte) (map[string]int, Errors) {
	counts, _, errs := parseFleet(data)
	if errs != nil {
		return nil, errs.sorted()
	}
	return counts, nil
}

func parseFleet(data []byte) (counts, lines map[string]int, _ Errors) {
	p := &parser{file: FleetFile}
	root, errs := decode(FleetFile, data)
	if errs != nil {
		return nil, nil, errs
	}
	counts, lines = map[string]int{}, map[string]int{}
	if root == nil {
		return counts, lines, nil
	}
	total := 0
	for i := 0; i+1 < len(root.Content); i += 2 {
		k, v := root.Content[i], root.Content[i+1]
		if !nameRE.MatchString(k.Value) {
			p.add(k, "", "%s isn't a template name: template names are %s", k.Value, nameRule)
			continue
		}
		n, err := strconv.Atoi(v.Value)
		if v.Kind != yaml.ScalarNode || v.ShortTag() != "!!int" || !countRE.MatchString(v.Value) || err != nil || n > MaxPerTemplate {
			p.add(v, k.Value, "must be a whole number of runners from 0 to %d", MaxPerTemplate)
			continue
		}
		counts[k.Value], lines[k.Value] = n, k.Line
		total += n
	}
	if total > MaxTotal {
		p.add(root, "", "asks for %d runners, at most %d in all", total, MaxTotal)
	}
	return counts, lines, p.errs
}

// Load reads the fleet from the entries under runners/: runners/, runners/templates/ and each template's build
// context folder runners/templates/<name>/, one level each. No runners/ is an empty fleet.
func Load(entries []Entry) (*Fleet, Errors) {
	var errs Errors
	fail := func(file string, line int, field, format string, args ...any) {
		errs = append(errs, &Error{File: file, Line: line, Field: field, Message: fmt.Sprintf(format, args...)})
	}
	byPath := make(map[string]*Entry, len(entries))
	for i := range entries {
		byPath[entries[i].Path] = &entries[i]
	}
	templateFiles := map[string]*Entry{}
	var fleetFile *Entry
	for i := range entries {
		e := &entries[i]
		dir, base := path.Split(e.Path)
		dir = strings.TrimSuffix(dir, "/")
		if e.Path == Dir {
			if e.Kind != EntryDir {
				fail(e.Path, 0, "", "must be a folder")
			}
			continue
		}
		if dir != Dir && dir != TemplatesDir && path.Dir(dir) != TemplatesDir {
			continue
		}
		if e.Kind == EntryOther {
			fail(e.Path, 0, "", "isn't a regular file: links and submodules aren't read here")
			continue
		}
		if (dir == Dir || dir == TemplatesDir) && e.Kind == EntryFile && strings.HasSuffix(base, ".yml") {
			fail(e.Path, 0, "", "the fleet's files end in .yaml")
			continue
		}
		switch {
		case e.Path == FleetFile:
			if e.Kind != EntryFile {
				fail(e.Path, 0, "", "isn't a regular file")
			} else {
				fleetFile = e
			}
		case dir == TemplatesDir && strings.HasSuffix(base, ".yaml"):
			if e.Kind != EntryFile {
				fail(e.Path, 0, "", "isn't a regular file")
			} else {
				templateFiles[strings.TrimSuffix(base, ".yaml")] = e
			}
		case dir == TemplatesDir && e.Kind == EntryDir:
			if _, has := byPath[e.Path+".yaml"]; !has {
				fail(e.Path, 0, "", "build context folder %s/ has no template %s.yaml", base, base)
			}
		}
	}
	if len(templateFiles) > MaxTemplates {
		fail(TemplatesDir, 0, "", "holds %d templates, at most %d", len(templateFiles), MaxTemplates)
	}

	names := make([]string, 0, len(templateFiles))
	for name := range templateFiles {
		names = append(names, name)
	}
	slices.Sort(names)
	type owner struct {
		template string
		line     int
	}
	labelOwners := map[string][]owner{}
	templates := make([]*Template, 0, len(names))
	for _, name := range names {
		res, terrs := parseTemplate(name, templateFiles[name].Data)
		errs = append(errs, terrs...)
		if res == nil {
			continue
		}
		file := TemplatesDir + "/" + name + ".yaml"
		if cf := res.t.Image.Containerfile; cf != "" {
			p := TemplatesDir + "/" + name + "/" + cf
			switch e := byPath[p]; {
			case e == nil:
				fail(file, res.containerfileLine, "image.containerfile", "no file %s", p)
			case e.Kind != EntryFile:
				fail(file, res.containerfileLine, "image.containerfile", "%s isn't a regular file", p)
			case e.Size > MaxFileSize:
				fail(file, res.containerfileLine, "image.containerfile", "%s is over 64 KiB", p)
			}
		}
		for _, l := range res.t.Labels {
			labelOwners[l] = append(labelOwners[l], owner{name, res.labelLines[l]})
		}
		templates = append(templates, res.t)
	}
	for label, owners := range labelOwners {
		for i, o := range owners {
			other := owners[(i+1)%len(owners)]
			if other.template != o.template {
				fail(TemplatesDir+"/"+o.template+".yaml", o.line, "labels", "label %s is also in %s/%s.yaml", label, TemplatesDir, other.template)
			}
		}
	}

	counts := map[string]int{}
	if fleetFile != nil {
		c, lines, ferrs := parseFleet(fleetFile.Data)
		errs = append(errs, ferrs...)
		for name, n := range c {
			if _, has := templateFiles[name]; !has {
				fail(FleetFile, lines[name], name, "no template %s/%s.yaml", TemplatesDir, name)
			}
			counts[name] = n
		}
	}
	if errs != nil {
		return nil, errs.sorted()
	}
	for _, t := range templates {
		if _, has := counts[t.Name]; !has {
			counts[t.Name] = 0
		}
	}
	return &Fleet{Templates: templates, Counts: counts}, nil
}
