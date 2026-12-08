// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"
)

// The runner fleet's files (runners/fleet.yaml and runners/templates/<name>.yaml), edited as the Fleet page's form
// asks, keeping comments and order. The caller parses the result with runnerfleet for its problems.

var (
	runnerTemplateKeys    = []string{"labels", "image", "resources", "lifetime", "repos", "takes-jobs-from", "secrets", "cache"}
	runnerTemplateSubKeys = map[string][]string{
		"image":           {"from", "packages", "run", "containerfile"},
		"resources":       {"cpu", "memory"},
		"takes-jobs-from": {"refs", "events"},
	}
	// RunnerTemplateScalars and RunnerTemplateLists are the fields the form sets
	RunnerTemplateScalars = []string{"lifetime", "image.from", "image.containerfile", "resources.cpu", "resources.memory"}
	RunnerTemplateLists   = []string{"labels", "image.packages", "image.run", "repos", "takes-jobs-from.refs", "takes-jobs-from.events", "secrets"}
	cpuRE                 = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)
)

// rawScalar is a value written as is, for a number scalarValue would quote (a CPU count like 1.5)
type rawScalar struct {
	text    string
	decoded any
}

// blankDoc reports whether content holds no YAML node: empty, or only comments
func blankDoc(content []byte) bool {
	var doc yaml.Node
	return yaml.Unmarshal(content, &doc) == nil && (doc.Kind == 0 || len(doc.Content) == 0)
}

// appendBlank writes entries after a blank file's comments
func appendBlank(content []byte, entries []kv) ([]byte, error) {
	e := &editor{t: newText(content), unit: 2, seq: 2}
	var b strings.Builder
	if err := e.render(&b, entries, 0, ""); err != nil {
		return nil, err
	}
	out := slices.Clone(content)
	if len(out) > 0 && out[len(out)-1] != '\n' {
		out = append(out, e.t.nl...)
	}
	out = append(out, b.String()...)
	var got map[string]any
	if err := yaml.Unmarshal(out, &got); err != nil || !reflect.DeepEqual(got, wantOf(entries)) {
		return nil, fmt.Errorf("couldn't write %s", entries[0].key)
	}
	return out, nil
}

// SetFleetCount sets a template's runner count in runners/fleet.yaml, appending it when it's missing
func SetFleetCount(content []byte, template string, n int) ([]byte, error) {
	if n < 0 {
		return nil, fmt.Errorf("%d isn't a runner count", n)
	}
	value := strconv.Itoa(n)
	if blankDoc(content) {
		return appendBlank(content, []kv{{template, value}})
	}
	e, err := openDoc(content, template, "runners/fleet.yaml must be a block mapping")
	if err != nil {
		return nil, err
	}
	if err := e.setKey(e.root, e.want, template, value, -1); err != nil {
		return nil, err
	}
	return e.finish()
}

// RemoveFleetCount drops a template from runners/fleet.yaml
func RemoveFleetCount(content []byte, template string) ([]byte, error) {
	if blankDoc(content) {
		return content, nil
	}
	e, err := openDoc(content, template, "runners/fleet.yaml must be a block mapping")
	if err != nil {
		return nil, err
	}
	if keyIndex(e.root, template) < 0 {
		return content, nil
	}
	if err := e.removeKey(e.root, e.want, template); err != nil {
		return nil, err
	}
	return e.finish()
}

// SetRunnerTemplateField sets one of RunnerTemplateScalars; empty removes it
func SetRunnerTemplateField(content []byte, field, value string) ([]byte, error) {
	if !slices.Contains(RunnerTemplateScalars, field) {
		return nil, fmt.Errorf("%s isn't a field the form sets", field)
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return RemoveRunnerTemplateField(content, field)
	}
	if strings.ContainsAny(value, "\r\n") {
		return nil, fmt.Errorf("%s is one line", field)
	}
	var v any = value
	if field == "resources.cpu" {
		if !cpuRE.MatchString(value) {
			return nil, fmt.Errorf("%s isn't a number of CPUs like 2 or 0.5", value)
		}
		if strings.Contains(value, ".") {
			f, _ := strconv.ParseFloat(value, 64)
			v = rawScalar{value, f}
		}
	}
	return setTemplateEntry(content, field, v)
}

// SetRunnerTemplateList sets one of RunnerTemplateLists as a flow list; none removes it, and a parent left empty
func SetRunnerTemplateList(content []byte, field string, values []string) ([]byte, error) {
	if !slices.Contains(RunnerTemplateLists, field) {
		return nil, fmt.Errorf("%s isn't a list the form sets", field)
	}
	var items []string
	for _, s := range values {
		if s = strings.TrimSpace(s); s != "" {
			items = append(items, s)
		}
	}
	if len(items) == 0 {
		return RemoveRunnerTemplateField(content, field)
	}
	return setTemplateEntry(content, field, flowList(items))
}

// RemoveRunnerTemplateField removes a field; a parent mapping it leaves empty goes too
func RemoveRunnerTemplateField(content []byte, field string) ([]byte, error) {
	if !slices.Contains(RunnerTemplateScalars, field) && !slices.Contains(RunnerTemplateLists, field) {
		return nil, fmt.Errorf("%s isn't a field the form sets", field)
	}
	if blankDoc(content) {
		return content, nil
	}
	e, err := openDoc(content, field, "a runner template must be a block mapping")
	if err != nil {
		return nil, err
	}
	parent, key, nested := strings.Cut(field, ".")
	switch p := mapGet(e.root, parent); {
	case !nested:
		if keyIndex(e.root, parent) < 0 {
			return content, nil
		}
		err = e.removeKey(e.root, e.want, parent)
	case p == nil || keyIndex(p, key) < 0:
		return content, nil
	case len(p.Content) == 2:
		err = e.removeKey(e.root, e.want, parent)
	default:
		want := wantMap(e.want, parent)
		if want == nil {
			return nil, e.refuse("is in a " + parent + " that isn't a mapping")
		}
		if err = e.shared(p); err == nil {
			if p.Style&yaml.FlowStyle != 0 {
				err = e.removeFromFlowMap(p, want, key)
			} else {
				err = e.removeKey(p, want, key)
			}
		}
	}
	if err != nil {
		return nil, err
	}
	return e.finish()
}

// setTemplateEntry sets field, key or parent.key, to a string, rawScalar or flowList, adding its parent when missing
func setTemplateEntry(content []byte, field string, value any) ([]byte, error) {
	parent, key, nested := strings.Cut(field, ".")
	if blankDoc(content) {
		if nested {
			return appendBlank(content, []kv{{parent, []kv{{key, value}}}})
		}
		return appendBlank(content, []kv{{parent, value}})
	}
	e, err := openDoc(content, field, "a runner template must be a block mapping")
	if err != nil {
		return nil, err
	}
	if !nested {
		err = e.setEntry(e.root, e.want, parent, value, orderedAt(e.root, runnerTemplateKeys, parent), false)
	} else {
		entry := []kv{{key, value}}
		switch p := mapGet(e.root, parent); {
		case p == nil:
			err = e.insertEntry(e.root, orderedAt(e.root, runnerTemplateKeys, parent), parent, entry)
			e.want[parent] = wantOf(entry)
		case isEmpty(p):
			err = e.replaceScalarWithMap(e.root, p, key, value)
			e.want[parent] = wantOf(entry)
		default:
			want := wantMap(e.want, parent)
			if p.Kind != yaml.MappingNode || want == nil {
				return nil, e.refuse("is in a " + parent + " that isn't a mapping")
			}
			if err = e.shared(p); err == nil {
				err = e.setEntry(p, want, key, value, orderedAt(p, runnerTemplateSubKeys[parent], key), p.Style&yaml.FlowStyle != 0)
			}
		}
	}
	if err != nil {
		return nil, err
	}
	return e.finish()
}

// setEntry sets key in mapping m; a key missing from a flow mapping is written into it
func (e *editor) setEntry(m *yaml.Node, want map[string]any, key string, value any, at int, flow bool) error {
	i := keyIndex(m, key)
	if i < 0 && flow {
		return e.addToFlowMap(m, want, key, value, at)
	}
	switch v := value.(type) {
	case flowList:
		return e.setFlowList(m, want, key, v, at)
	case rawScalar:
		if i < 0 {
			if err := e.insertEntry(m, at, key, v); err != nil {
				return err
			}
		} else if err := e.replaceRaw(m.Content[i+1], v.text); err != nil {
			return err
		}
		want[key] = v.decoded
		return nil
	}
	s, _ := value.(string)
	return e.setKey(m, want, key, s, at)
}

// replaceRaw writes text in place of the plain or quoted scalar v
func (e *editor) replaceRaw(v *yaml.Node, text string) error {
	if err := e.shared(v); err != nil {
		return err
	}
	switch {
	case v.Kind != yaml.ScalarNode:
		return e.refuse("is a list or a mapping")
	case v.Style&yaml.TaggedStyle != 0:
		return e.refuse("has a YAML tag (" + v.Tag + ")")
	case v.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0:
		return e.refuse("is a block scalar")
	}
	x := e.m.ext[v]
	if x.start == x.end {
		text = " " + text
	}
	e.splice(x.start, x.end, text)
	return nil
}

// addToFlowMap writes key: value into the flow mapping m, before its entry at (a key index), or last when at is -1
func (e *editor) addToFlowMap(m *yaml.Node, want map[string]any, key string, value any, at int) error {
	var text string
	switch v := value.(type) {
	case flowList:
		text = flowText(v)
	case rawScalar:
		text = v.text
	default:
		str, _ := value.(string)
		s, err := e.valueText(str, 0, true)
		if err != nil {
			return err
		}
		text = s[1:]
	}
	entry := key + ": " + text
	switch {
	case at >= 0:
		start := e.m.ext[m.Content[at]].start
		e.splice(start, start, entry+", ")
	case len(m.Content) > 0:
		end := e.m.ext[m.Content[len(m.Content)-1]].end
		e.splice(end, end, ", "+entry)
	default:
		start := e.m.ext[m].start + 1
		e.splice(start, start, entry)
	}
	want[key] = wantOf(value)
	return nil
}

// removeFromFlowMap drops key and its value from the flow mapping m, which holds another entry too
func (e *editor) removeFromFlowMap(m *yaml.Node, want map[string]any, key string) error {
	i := keyIndex(m, key)
	if err := e.shared(m.Content[i+1]); err != nil {
		return err
	}
	if i+2 < len(m.Content) {
		e.splice(e.m.ext[m.Content[i]].start, e.m.ext[m.Content[i+2]].start, "")
	} else {
		e.splice(e.m.ext[m.Content[i-1]].end, e.m.ext[m.Content[i+1]].end, "")
	}
	delete(want, key)
	return nil
}

// RunnerTemplateFields are a new runner template's fields as the form gives them; empty ones are left out
type RunnerTemplateFields struct {
	Labels        []string `json:"labels"`
	From          string   `json:"from"`
	Packages      []string `json:"packages"`
	Run           []string `json:"run"`
	Containerfile string   `json:"containerfile"`
	CPU           string   `json:"cpu"`
	Memory        string   `json:"memory"`
	Lifetime      string   `json:"lifetime"`
	Repos         []string `json:"repos"`
	Refs          []string `json:"refs"`
	Events        []string `json:"events"`
	Secrets       []string `json:"secrets"`
}

// NewRunnerTemplate writes a new runner template in the docs' key order
func NewRunnerTemplate(f RunnerTemplateFields) ([]byte, error) {
	var entries []kv
	list := func(to *[]kv, key string, items []string) {
		if len(items) > 0 {
			*to = append(*to, kv{key, flowList(items)})
		}
	}
	scalar := func(to *[]kv, key, value string) {
		if value = strings.TrimSpace(value); value != "" {
			*to = append(*to, kv{key, value})
		}
	}
	list(&entries, "labels", f.Labels)
	var image []kv
	if cf := strings.TrimSpace(f.Containerfile); cf != "" {
		scalar(&image, "containerfile", cf)
	} else {
		scalar(&image, "from", f.From)
		list(&image, "packages", f.Packages)
		list(&image, "run", f.Run)
	}
	if len(image) > 0 {
		entries = append(entries, kv{"image", image})
	}
	var resources []kv
	if cpu := strings.TrimSpace(f.CPU); cpu != "" {
		if !cpuRE.MatchString(cpu) {
			return nil, fmt.Errorf("%s isn't a number of CPUs like 2 or 0.5", cpu)
		}
		var v any = cpu
		if strings.Contains(cpu, ".") {
			n, _ := strconv.ParseFloat(cpu, 64)
			v = rawScalar{cpu, n}
		}
		resources = append(resources, kv{"cpu", v})
	}
	scalar(&resources, "memory", f.Memory)
	if len(resources) > 0 {
		entries = append(entries, kv{"resources", resources})
	}
	scalar(&entries, "lifetime", f.Lifetime)
	list(&entries, "repos", f.Repos)
	var jobs []kv
	list(&jobs, "refs", f.Refs)
	list(&jobs, "events", f.Events)
	if len(jobs) > 0 {
		entries = append(entries, kv{"takes-jobs-from", jobs})
	}
	list(&entries, "secrets", f.Secrets)
	if len(entries) == 0 {
		return []byte{}, nil
	}
	return appendBlank(nil, entries)
}
