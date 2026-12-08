// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package source

import (
	"bufio"
	"bytes"
	"encoding/xml"
	"strings"
)

// robots is a robots.txt (RFC 9309) as it applies to the user agent Anorak: its group, or the * group when it has none.
type robots struct {
	rules    []robotsRule
	sitemaps []string
}

type robotsRule struct {
	allow   bool
	pattern string
}

func parseRobots(body []byte) *robots {
	r := &robots{}
	var own, star []robotsRule
	var agents []string
	inRules, named := false, false
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 0, 4096), len(body)+1)
	for sc.Scan() {
		line, _, _ := strings.Cut(sc.Text(), "#")
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key, value = strings.ToLower(strings.TrimSpace(key)), strings.TrimSpace(value)
		switch key {
		case "user-agent":
			if inRules {
				agents, inRules = nil, false
			}
			agents = append(agents, strings.ToLower(value))
			named = named || strings.EqualFold(value, UserAgent)
		case "allow", "disallow":
			inRules = true
			if value == "" {
				continue
			}
			rule := robotsRule{allow: key == "allow", pattern: value}
			for _, a := range agents {
				switch a {
				case strings.ToLower(UserAgent):
					own = append(own, rule)
				case "*":
					star = append(star, rule)
				}
			}
		case "sitemap":
			r.sitemaps = append(r.sitemaps, value)
		}
	}
	r.rules = star
	if named {
		r.rules = own
	}
	return r
}

// allowed applies the longest matching rule to a path with its query; on a tie Allow wins.
func (r *robots) allowed(path string) bool {
	best, allow := -1, true
	for _, rule := range r.rules {
		if n := len(rule.pattern); robotsMatch(rule.pattern, path) && (n > best || n == best && rule.allow) {
			best, allow = n, rule.allow
		}
	}
	return allow
}

// robotsMatch matches a rule's pattern, with * for any run and a final $ for the end, from the path's start.
func robotsMatch(pattern, path string) bool {
	end := strings.HasSuffix(pattern, "$")
	pattern = strings.TrimSuffix(pattern, "$")
	parts := strings.Split(pattern, "*")
	if !strings.HasPrefix(path, parts[0]) {
		return false
	}
	pos := len(parts[0])
	for i, part := range parts[1:] {
		if end && i == len(parts)-2 {
			return strings.HasSuffix(path[pos:], part)
		}
		idx := strings.Index(path[pos:], part)
		if idx < 0 {
			return false
		}
		pos += idx + len(part)
	}
	return !end || pos == len(path)
}

// parseSitemap reads a sitemap's page addresses, or a sitemap index's sitemaps, up to most of them.
func parseSitemap(body []byte, most int) (pages, sitemaps []string) {
	d := xml.NewDecoder(bytes.NewReader(body))
	d.Strict = false
	var stack []string
	for len(pages)+len(sitemaps) < most {
		tok, err := d.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			stack = append(stack, t.Name.Local)
		case xml.EndElement:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		case xml.CharData:
			if len(stack) < 2 || stack[len(stack)-1] != "loc" {
				continue
			}
			loc := strings.TrimSpace(string(t))
			switch stack[len(stack)-2] {
			case "url":
				pages = append(pages, loc)
			case "sitemap":
				sitemaps = append(sitemaps, loc)
			}
		}
	}
	return pages, sitemaps
}
