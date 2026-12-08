// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runnerfleet

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"
)

// yamlPlaceRE finds where go-yaml puts a problem: "… at L1.C9-L2.C1: message", or "line 3: message".
var yamlPlaceRE = regexp.MustCompile(`(?s)^(?:yaml: )?(?:.*? at L(\d+)\.C\d+(?:-L\d+\.C\d+)?|line (\d+)): (.*)$`)

func yamlError(file string, err error) *Error {
	m := yamlPlaceRE.FindStringSubmatch(err.Error())
	if m == nil {
		return &Error{File: file, Message: strings.TrimPrefix(err.Error(), "yaml: ")}
	}
	line, _ := strconv.Atoi(m[1] + m[2])
	return &Error{File: file, Line: line, Message: m[3]}
}

func nodeLine(n *yaml.Node) int {
	for n != nil && n.Line == 0 && len(n.Content) > 0 {
		n = n.Content[0]
	}
	if n == nil {
		return 0
	}
	return n.Line
}

// decode reads a file's one YAML document as its top mapping, nil for an empty file. Duplicate keys are refused at
// every level, which decoding into a node doesn't do, and anchors and aliases are refused, so no alias can expand.
func decode(file string, data []byte) (*yaml.Node, Errors) {
	if len(data) > MaxFileSize {
		return nil, Errors{{File: file, Message: "is over 64 KiB"}}
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
		return nil, nil
	} else if err != nil {
		return nil, Errors{yamlError(file, err)}
	}
	var more yaml.Node
	if err := dec.Decode(&more); err == nil {
		return nil, Errors{{File: file, Line: nodeLine(&more), Message: "holds more than one YAML document"}}
	} else if !errors.Is(err, io.EOF) {
		return nil, Errors{yamlError(file, err)}
	}
	root := &doc
	if doc.Kind == yaml.DocumentNode && len(doc.Content) == 1 {
		root = doc.Content[0]
	}
	if errs := structure(file, root); errs != nil {
		return nil, errs
	}
	if root.Kind == yaml.ScalarNode && root.ShortTag() == "!!null" {
		return nil, nil
	}
	if root.Kind != yaml.MappingNode {
		return nil, Errors{{File: file, Line: nodeLine(root), Message: "must be a mapping of keys"}}
	}
	return root, nil
}

func structure(file string, n *yaml.Node) Errors {
	var errs Errors
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		if n.Kind == yaml.AliasNode || n.Anchor != "" {
			errs = append(errs, &Error{File: file, Line: n.Line, Message: "anchors and aliases aren't supported here"})
			return
		}
		if n.Kind == yaml.MappingNode {
			seen := map[string]bool{}
			for i := 0; i+1 < len(n.Content); i += 2 {
				k := n.Content[i]
				if k.Kind != yaml.ScalarNode {
					if k.Kind != yaml.AliasNode {
						errs = append(errs, &Error{File: file, Line: nodeLine(k), Message: "keys are plain names"})
					}
					continue
				}
				if seen[k.Value] {
					errs = append(errs, &Error{File: file, Line: k.Line, Message: fmt.Sprintf("duplicate key %q", k.Value)})
				}
				seen[k.Value] = true
			}
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(n)
	return errs
}

type parser struct {
	file string
	errs Errors
}

func (p *parser) add(n *yaml.Node, field, format string, args ...any) {
	p.errs = append(p.errs, &Error{File: p.file, Line: nodeLine(n), Field: field, Message: fmt.Sprintf(format, args...)})
}

type keyValue struct{ key, val *yaml.Node }

// keys reads a mapping whose keys must be among allowed.
func (p *parser) keys(n *yaml.Node, field string, allowed ...string) map[string]keyValue {
	m := map[string]keyValue{}
	if n == nil {
		return m
	}
	if n.Kind != yaml.MappingNode {
		p.add(n, field, "must be a mapping of %s", strings.Join(allowed, ", "))
		return m
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := n.Content[i]
		if !slices.Contains(allowed, k.Value) {
			p.add(k, field, "unknown key %q", k.Value)
			continue
		}
		m[k.Value] = keyValue{k, n.Content[i+1]}
	}
	return m
}

func (p *parser) str(n *yaml.Node, field string) (string, bool) {
	if n.Kind != yaml.ScalarNode || n.ShortTag() != "!!str" {
		p.add(n, field, "must be text")
		return "", false
	}
	return n.Value, true
}

// strs reads a list of min to max texts. norm rewrites each before check, which gives a problem or "". dedupe gives the
// key two items mustn't share, or is nil to allow repeats.
func (p *parser) strs(n *yaml.Node, field string, minLen, maxLen int, norm, check, dedupe func(string) string) []string {
	if n.Kind != yaml.SequenceNode {
		p.add(n, field, "must be a list, like [a, b]")
		return nil
	}
	if len(n.Content) < minLen || len(n.Content) > maxLen {
		if minLen > 0 {
			p.add(n, field, "must list %d to %d", minLen, maxLen)
		} else {
			p.add(n, field, "must list at most %d", maxLen)
		}
		return nil
	}
	out := make([]string, 0, len(n.Content))
	seen := map[string]bool{}
	for _, item := range n.Content {
		s, ok := p.str(item, field)
		if !ok {
			continue
		}
		if norm != nil {
			s = norm(s)
		}
		if msg := check(s); msg != "" {
			p.add(item, field, "%s", msg)
			continue
		}
		if dedupe != nil {
			k := dedupe(s)
			if seen[k] {
				p.add(item, field, "%s is listed twice", s)
				continue
			}
			seen[k] = true
		}
		out = append(out, s)
	}
	return out
}
