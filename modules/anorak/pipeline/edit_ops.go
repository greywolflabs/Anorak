// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"
)

var jobIDPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)

// ownFunction names the operation that edits a job key SetField leaves alone.
var ownFunction = map[string]string{"needs": "SetNeeds", "if": "SetIf", "steps": "the step operations", "with": "with.<input>"}

// fieldHolder finds the mapping a node's field lives in: the job itself, or for with.<input> the node step's with: of
// agent, prompt, approval, tool and custom nodes and the job's with: of workflow nodes. create adds a missing with:.
func (e *editor) fieldHolder(id, field string) (*yaml.Node, map[string]any, string, error) {
	_, job, n, err := e.job(id)
	if err != nil {
		return nil, nil, "", err
	}
	input, isInput := strings.CutPrefix(field, "with.")
	if !isInput {
		if fn, ok := ownFunction[field]; ok {
			return nil, nil, "", fmt.Errorf("%s has its own function: %s", field, fn)
		}
		if n.Kind != KindJob && n.Kind != KindWorkflow && (field == "runs-on" || field == "uses") || n.Kind == KindJob && field == "uses" {
			return nil, nil, "", fmt.Errorf("changing %s changes what kind of node %s is", field, id)
		}
		return job, e.wantJob(id), field, nil
	}
	if input == "" {
		return nil, nil, "", errors.New("with. needs an input name")
	}
	holder, want := job, e.wantJob(id)
	switch n.Kind {
	case KindJob:
		return nil, nil, "", fmt.Errorf("%s is a job; its inputs belong to its steps", id)
	case KindWorkflow:
	default:
		steps := job.Content[keyIndex(job, "steps")+1]
		holder = steps.Content[0]
		want = wantStep(want)
	}
	if err := e.shared(holder); err != nil {
		return nil, nil, "", err
	}
	i := keyIndex(holder, "with")
	if i < 0 || isEmpty(holder.Content[i+1]) {
		return holder, want, field, nil // with: is added with the input
	}
	with, ok := want["with"].(map[string]any)
	if !ok || holder.Content[i+1].Kind != yaml.MappingNode {
		return nil, nil, "", e.refuse("isn't a mapping")
	}
	return holder.Content[i+1], with, input, nil
}

// SetField sets one field of a node to a string: a job key such as name, runs-on or timeout-minutes, a workflow node's
// uses, or an input as with.<name>. A missing field is added; a field holding a list or a mapping is refused.
func SetField(content []byte, node, field, value string) ([]byte, error) {
	e, err := open(content, "jobs."+node+"."+field)
	if err != nil {
		return nil, err
	}
	holder, want, key, err := e.fieldHolder(node, field)
	if err != nil {
		return nil, err
	}
	if key == field && strings.HasPrefix(field, "with.") { // no with: yet
		input := strings.TrimPrefix(field, "with.")
		i := keyIndex(holder, "with")
		if i >= 0 {
			if err := e.replaceScalarWithMap(holder, holder.Content[i+1], input, value); err != nil {
				return nil, err
			}
		} else if err := e.insertEntry(holder, -1, "with", []kv{{input, value}}); err != nil {
			return nil, err
		}
		want["with"] = wantOf([]kv{{input, value}})
		return e.finish()
	}
	at := -1
	if holder.Kind == yaml.MappingNode && want != nil && e.m.parent[holder] == e.jobs {
		at = keyIndex(holder, "steps")
		if key == "name" {
			at = 0
		}
	}
	if err := e.setKey(holder, want, key, value, at); err != nil {
		return nil, err
	}
	return e.finish()
}

// replaceScalarWithMap fills an empty key, such as with:, with its first entry, on the lines below the key.
func (e *editor) replaceScalarWithMap(holder, empty *yaml.Node, key string, value any) error {
	if err := e.block(holder); err != nil {
		return err
	}
	var b strings.Builder
	if err := e.render(&b, []kv{{key, value}}, e.m.blockIndent(holder)+e.unit, ""); err != nil {
		return err
	}
	e.insert(e.t.nextLine(e.m.ext[empty].start), b.String())
	return nil
}

// RemoveField removes one field of a node, named as for SetField. An input that was the only one takes with: along.
func RemoveField(content []byte, node, field string) ([]byte, error) {
	e, err := open(content, "jobs."+node+"."+field)
	if err != nil {
		return nil, err
	}
	holder, want, key, err := e.fieldHolder(node, field)
	if err != nil {
		return nil, err
	}
	if key == field && strings.HasPrefix(field, "with.") {
		return content, nil // no with: at all
	}
	if key != field && len(holder.Content) == 2 && holder.Content[0].Value == key {
		parent := e.m.parent[holder] // the step or job that holds with:
		_, job, _, _ := e.job(node)
		w := e.wantJob(node)
		if parent != job {
			w = wantStep(w)
		}
		if err := e.removeKey(parent, w, "with"); err != nil {
			return nil, err
		}
		return e.finish()
	}
	if err := e.removeKey(holder, want, key); err != nil {
		return nil, err
	}
	return e.finish()
}

// NewNode is a node AddNode writes.
type NewNode struct {
	ID    string
	Name  string
	Needs []string
	If    string
	// Uses is anorak/<kind>@v1 or ./nodes/<name>.yaml for a node, ./<file>.yaml for a workflow node, and empty for a job.
	Uses   string
	RunsOn string    // a job's runner label
	With   []Input   // a node's or a workflow node's inputs
	Steps  []NewStep // a job's steps
	At     *Point    // its canvas spot
}

type Input struct {
	Name  string
	Value string
}

type NewStep struct {
	Name string
	ID   string
	If   string
	Uses string
	With []Input
	Run  string
}

func inputs(in []Input) []kv {
	out := make([]kv, len(in))
	for i, x := range in {
		out[i] = kv{x.Name, x.Value}
	}
	return out
}

func (s NewStep) entries() ([]kv, error) {
	if (s.Uses == "") == (s.Run == "") {
		return nil, errors.New("a step has either uses or run")
	}
	var es []kv
	for _, f := range []kv{{"name", s.Name}, {"id", s.ID}, {"if", s.If}, {"uses", s.Uses}} {
		if f.value != "" {
			es = append(es, f)
		}
	}
	if len(s.With) > 0 {
		es = append(es, kv{"with", inputs(s.With)})
	}
	if s.Run != "" {
		es = append(es, kv{"run", s.Run})
	}
	return es, nil
}

func checkNeeds(needs []string) error {
	for i, n := range needs {
		if !jobIDPattern.MatchString(n) {
			return fmt.Errorf("%q isn't a node id", n)
		}
		if slices.Contains(needs[:i], n) {
			return fmt.Errorf("%s is needed twice", n)
		}
	}
	return nil
}

func needsValue(needs []string) any {
	if len(needs) == 1 {
		return needs[0]
	}
	return flowList(needs)
}

// AddNode adds a node at the end of jobs:.
func AddNode(content []byte, n NewNode) ([]byte, error) {
	e, err := open(content, "jobs."+n.ID)
	if err != nil {
		return nil, err
	}
	if !jobIDPattern.MatchString(n.ID) {
		return nil, fmt.Errorf("%q isn't a valid node id: letters, digits, - and _, starting with a letter or _", n.ID)
	}
	if keyIndex(e.jobs, n.ID) >= 0 {
		return nil, fmt.Errorf("a node %s already exists", n.ID)
	}
	if err := checkNeeds(n.Needs); err != nil {
		return nil, err
	}
	var es []kv
	if n.Name != "" {
		es = append(es, kv{"name", n.Name})
	}
	if len(n.Needs) > 0 {
		es = append(es, kv{"needs", needsValue(n.Needs)})
	}
	if n.If != "" {
		es = append(es, kv{"if", n.If})
	}
	_, _, nodeStep := nodeKind(n.Uses)
	_, local := localPath(n.Uses)
	switch {
	case n.Uses == "":
		if n.RunsOn == "" || len(n.Steps) == 0 {
			return nil, errors.New("a job needs runs-on and at least one step")
		}
		steps := make([][]kv, len(n.Steps))
		for i, s := range n.Steps {
			if steps[i], err = s.entries(); err != nil {
				return nil, err
			}
		}
		es = append(es, kv{"runs-on", n.RunsOn}, kv{"steps", steps})
	case nodeStep:
		step := []kv{{"uses", n.Uses}}
		if len(n.With) > 0 {
			step = append(step, kv{"with", inputs(n.With)})
		}
		es = append(es, kv{"runs-on", AnorakLabel}, kv{"steps", [][]kv{step}})
	case local && isYAML(n.Uses):
		es = append(es, kv{"uses", n.Uses})
		if len(n.With) > 0 {
			es = append(es, kv{"with", inputs(n.With)})
		}
	default:
		return nil, fmt.Errorf("%q is neither a node (anorak/<kind>@v1, ./nodes/<name>.yaml) nor a pipeline file (./<file>.yaml)", n.Uses)
	}
	var b strings.Builder
	if n.At != nil {
		if !n.At.valid() {
			return nil, fmt.Errorf("a canvas spot must be within ±%d across and 0 to %d down", MaxPointX, MaxPointY)
		}
		b.WriteString(strings.Repeat(" ", e.jobIndent()) + n.At.marker() + e.t.nl)
	}
	if err := e.render(&b, []kv{{n.ID, es}}, e.jobIndent(), ""); err != nil {
		return nil, err
	}
	switch {
	case isEmpty(e.jobs):
		e.insert(e.t.nextLine(e.m.ext[e.jobs].start), b.String())
	default:
		if err := e.block(e.jobs); err != nil {
			return nil, err
		}
		last := len(e.jobs.Content) - 2
		end := e.entryEnd(e.jobs, last)
		text := b.String()
		if last > 0 {
			if start, _, err := e.lines(e.jobs.Content[last], e.jobs.Content[last+1]); err == nil && start > 0 && e.t.blank(e.t.lineStart(start-1)) {
				text = e.t.nl + text // the file keeps a blank line between jobs
			}
		}
		e.insert(end, text)
	}
	jobs := e.wantJobs()
	if jobs == nil {
		jobs = map[string]any{}
		e.want["jobs"] = jobs
	}
	jobs[n.ID] = wantOf(es)
	return e.finish()
}

func (e *editor) jobIndent() int {
	if len(e.jobs.Content) > 0 && e.jobs.Style&yaml.FlowStyle == 0 {
		return e.m.blockIndent(e.jobs)
	}
	return e.m.blockIndent(e.root) + e.unit
}

// readers lists the expressions that read node id: needs.<id> in jobs, jobs.<id> in workflow_call outputs. It refuses
// when a read can't be pinned down: a computed key in a job that needs the node or in an output, or an alias whose target
// reads the node, since neither can be checked or rewritten here.
func (e *editor) readers(id string) ([]exprUse, error) {
	var uses []exprUse
	var bad error
	visit := func(root string, needed bool) func(*yaml.Node, []any, string) {
		return func(n *yaml.Node, path []any, key string) {
			if n.Kind == yaml.AliasNode {
				found := false
				e.scalars(n.Alias, nil, key, func(t *yaml.Node, _ []any, k string) {
					spans, dynamic := idSpans(t.Value, k == "if" || k == "fail-if", root, id)
					found = found || len(spans) > 0 || dynamic && needed
				})
				if found && bad == nil {
					bad = e.refuse(fmt.Sprintf("is read through an alias (*%s) at line %d", n.Value, n.Line))
				}
				return
			}
			if root == "needs" && key == "needs" && len(path) >= 3 && len(path) <= 4 {
				return // the job's own needs list
			}
			spans, dynamic := idSpans(n.Value, key == "if" || key == "fail-if", root, id)
			if dynamic && needed && bad == nil {
				bad = e.refuse(fmt.Sprintf("may be read by a computed key at line %d", n.Line))
			}
			if len(spans) > 0 {
				uses = append(uses, exprUse{n, path, spans})
			}
		}
	}
	for i := 0; i+1 < len(e.jobs.Content); i += 2 {
		job := e.jobs.Content[i].Value
		needed := slices.ContainsFunc(e.decodedNeeds(job), func(n string) bool { return strings.EqualFold(n, id) })
		e.scalars(e.jobs.Content[i+1], []any{"jobs", job}, "", visit("needs", needed))
	}
	found := 0
	if on := mapGet(e.root, "on"); on != nil {
		if call := mapGet(on, "workflow_call"); call != nil {
			if out := mapGet(call, "outputs"); out != nil {
				before := len(uses)
				e.scalars(out, []any{"on", "workflow_call", "outputs"}, "", visit("jobs", true))
				for _, u := range uses[before:] {
					found += len(u.spans)
				}
			}
		}
	}
	if bad == nil && e.outputReads(id) != found {
		bad = e.refuse("is read by workflow_call outputs written through an alias or a merge")
	}
	return uses, bad
}

// outputReads counts the reads of jobs.<id> in the decoded workflow_call outputs, which a merge or an alias may bring in
// where the node tree doesn't show them.
func (e *editor) outputReads(id string) int {
	on, _ := e.want["on"].(map[string]any)
	call, _ := on["workflow_call"].(map[string]any)
	n := 0
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			spans, dynamic := idSpans(v, false, "jobs", id)
			n += len(spans)
			if dynamic {
				n++
			}
		case map[string]any:
			for _, c := range v {
				walk(c)
			}
		case []any:
			for _, c := range v {
				walk(c)
			}
		}
	}
	walk(call["outputs"])
	return n
}

// exprUse is a scalar whose expressions read a node id, at the value offsets in spans.
type exprUse struct {
	node  *yaml.Node
	path  []any
	spans []int
}

// scalars calls fn for every scalar and alias under n with its path; an alias's target is visited where it's written.
func (e *editor) scalars(n *yaml.Node, path []any, key string, fn func(*yaml.Node, []any, string)) {
	switch n.Kind {
	case yaml.ScalarNode, yaml.AliasNode:
		fn(n, path, key)
	case yaml.SequenceNode:
		for i, c := range n.Content {
			e.scalars(c, append(slices.Clone(path), i), key, fn)
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i].Value
			e.scalars(n.Content[i+1], append(slices.Clone(path), k), k, fn)
		}
	}
}

// idSpans finds where expressions in s read root.<id> or root['<id>'], as offsets of id in s; contexts and ids match
// without case, as in Actions. dynamic reports a read of root by a computed key or as a whole. bare says s is an
// expression even without ${{ }}, as if: and fail-if are.
func idSpans(s string, bare bool, root, id string) (spans []int, dynamic bool) {
	bodies := exprRanges(s)
	if len(bodies) == 0 && bare {
		bodies = [][2]int{{0, len(s)}}
	}
	for _, r := range bodies {
		expr := s[r[0]:r[1]]
		for i := 0; i < len(expr); {
			c := expr[i]
			switch {
			case c == '\'':
				i = skipString(expr, i)
			case isIdentStart(c):
				j := i
				for j < len(expr) && isIdent(expr[j]) {
					j++
				}
				if !afterDot(expr, i) && strings.EqualFold(expr[i:j], root) {
					switch at, key := refKey(expr, j); {
					case key == "":
						dynamic = true
					case strings.EqualFold(key, id):
						spans = append(spans, r[0]+at)
					}
				}
				i = j
			default:
				i++
			}
		}
	}
	return spans, dynamic
}

// refKey reads the .key or ['key'] after a context name at expr[i], with the key's offset.
func refKey(expr string, i int) (int, string) {
	switch {
	case i < len(expr) && expr[i] == '.':
		j := i + 1
		for j < len(expr) && isIdent(expr[j]) {
			j++
		}
		return i + 1, expr[i+1 : j]
	case i < len(expr) && expr[i] == '[':
		q := i + 1
		for q < len(expr) && expr[q] == ' ' {
			q++
		}
		if q < len(expr) && expr[q] == '\'' {
			end := skipString(expr, q)
			if end-1 > q && !strings.Contains(expr[q+1:end-1], "'") {
				return q + 1, expr[q+1 : end-1]
			}
		}
	}
	return 0, ""
}

// exprRanges returns the offsets of each ${{ }} body in s.
func exprRanges(s string) [][2]int {
	var out [][2]int
	for off := 0; ; {
		start := strings.Index(s[off:], "${{")
		if start < 0 {
			return out
		}
		body := off + start + 3
		end := closeIndex(s[body:])
		if end < 0 {
			return out
		}
		out = append(out, [2]int{body, body + end})
		off = body + end + 2
	}
}

// rewriteID replaces the id at the value offsets spans of scalar n with newID, in the scalar's own text. The id's
// occurrences in the value and in the text must match one to one, else escapes or folding make the text uncertain.
func (e *editor) rewriteID(u exprUse, id, newID string) error {
	lower := strings.ToLower(id)
	occ := func(s string) []int {
		s = strings.ToLower(s)
		var at []int
		for i := 0; ; {
			j := strings.Index(s[i:], lower)
			if j < 0 {
				return at
			}
			j += i
			if (j == 0 || !isIdent(s[j-1])) && (j+len(id) == len(s) || !isIdent(s[j+len(id)])) {
				at = append(at, j)
			}
			i = j + len(id)
		}
	}
	x := e.m.ext[u.node]
	start := x.start
	if u.node.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		start = e.t.nextLine(start) // past the header, whose comment isn't the value
	}
	src := string(e.t.src[start:max(start, x.end)])
	inValue, inText := occ(u.node.Value), occ(src)
	if len(inValue) != len(inText) || u.node.Style&yaml.DoubleQuotedStyle != 0 && strings.Contains(src, "\\") {
		return e.refuse(fmt.Sprintf("reads %s in a way the editor can't rewrite at line %d", id, u.node.Line))
	}
	for _, span := range u.spans {
		k := slices.Index(inValue, span)
		if k < 0 {
			return e.refuse(fmt.Sprintf("reads %s in a way the editor can't rewrite at line %d", id, u.node.Line))
		}
		e.splice(start+inText[k], start+inText[k]+len(id), newID)
	}
	return nil
}

// RemoveNode removes a node and drops it from other nodes' needs. It refuses while an expression still reads the node.
func RemoveNode(content []byte, id string) ([]byte, error) {
	e, err := open(content, "jobs."+id)
	if err != nil {
		return nil, err
	}
	k, job, _, err := e.job(id)
	if err != nil {
		return nil, err
	}
	if holdsAnchor(job) {
		return nil, e.refuse("holds an anchor (&) other parts of the file may use")
	}
	uses, err := e.readers(id)
	if err != nil {
		return nil, err
	}
	if len(uses) > 0 {
		return nil, fmt.Errorf("%s is still read at line %d (needs.%s or jobs.%s); change that first", id, uses[0].node.Line, id, id)
	}
	if err := e.block(e.jobs); err != nil {
		return nil, err
	}
	for i := 0; i+1 < len(e.jobs.Content); i += 2 {
		other := e.jobs.Content[i].Value
		if other == id {
			continue
		}
		if err := e.hiddenNeed(other, e.jobs.Content[i+1], id); err != nil {
			return nil, err
		}
		if err := e.dropNeed(other, e.jobs.Content[i+1], id); err != nil {
			return nil, err
		}
	}
	start, end, err := e.lines(k, job)
	if err != nil {
		return nil, err
	}
	e.remove(start, end)
	delete(e.wantJobs(), id)
	return e.finish()
}

// decodedNeeds lists a job's needs as YAML resolves them, through merges and aliases.
func (e *editor) decodedNeeds(jobID string) []string {
	switch v := e.wantJob(jobID)["needs"].(type) {
	case string:
		return []string{v}
	case []any:
		var out []string
		for _, n := range v {
			if s, ok := n.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// hiddenNeed refuses when a job needs id only through a merge (<<) or an alias, whose text belongs to other places too.
func (e *editor) hiddenNeed(jobID string, job *yaml.Node, id string) error {
	same := func(n string) bool { return strings.EqualFold(n, id) }
	if needs := mapGet(job, "needs"); needs != nil {
		items := []*yaml.Node{needs}
		if needs.Kind == yaml.SequenceNode {
			items = needs.Content
		}
		if slices.ContainsFunc(items, func(n *yaml.Node) bool { return n.Kind == yaml.ScalarNode && same(n.Value) }) {
			return nil
		}
	}
	if slices.ContainsFunc(e.decodedNeeds(jobID), same) {
		return &EditError{Field: "jobs." + id, Reason: "is needed by " + jobID + " through a merge (<<) or an alias"}
	}
	return nil
}

// dropNeed removes id from a job's needs.
func (e *editor) dropNeed(jobID string, job *yaml.Node, id string) error {
	i := keyIndex(job, "needs")
	if i < 0 {
		return nil
	}
	needs := job.Content[i+1]
	var names []string
	switch needs.Kind {
	case yaml.ScalarNode:
		names = []string{needs.Value}
	case yaml.SequenceNode:
		for _, n := range needs.Content {
			names = append(names, n.Value)
		}
	}
	same := func(n string) bool { return strings.EqualFold(n, id) }
	if !slices.ContainsFunc(names, same) {
		return nil
	}
	e.field = "jobs." + jobID + ".needs"
	return e.writeNeeds(job, e.wantJob(jobID), slices.DeleteFunc(names, same))
}

// writeNeeds sets a job's needs, keeping a block list a block list; empty removes the key.
func (e *editor) writeNeeds(job *yaml.Node, want map[string]any, needs []string) error {
	if err := e.shared(job); err != nil {
		return err
	}
	i := keyIndex(job, "needs")
	switch {
	case len(needs) == 0:
		return e.removeKey(job, want, "needs")
	case i < 0:
		if err := e.insertEntry(job, after(job, "name"), "needs", needsValue(needs)); err != nil {
			return err
		}
		want["needs"] = wantOf(needsValue(needs))
		return nil
	}
	v := job.Content[i+1]
	if err := e.shared(v); err != nil {
		return err
	}
	x := e.m.ext[v]
	var text string
	switch {
	case v.Kind == yaml.SequenceNode && v.Style&yaml.FlowStyle == 0:
		want["needs"] = wantOf(flowList(needs))
		return e.writeBlockNeeds(v, needs)
	case v.Kind == yaml.ScalarNode && len(needs) == 1:
		if v.Style&yaml.TaggedStyle != 0 {
			return e.refuse("has a YAML tag (" + v.Tag + ")")
		}
		text = needs[0]
		want["needs"] = needs[0]
	default:
		text = flowText(needs)
		want["needs"] = wantOf(flowList(needs))
	}
	if x.start == x.end {
		text = " " + text
	}
	e.splice(x.start, x.end, text)
	return nil
}

// writeBlockNeeds edits a block needs list item by item when the new list keeps the old order, dropping items and adding
// new ones last, so comments between items stay; any other change rewrites the list, unless it holds comments.
func (e *editor) writeBlockNeeds(v *yaml.Node, needs []string) error {
	x := e.m.ext[v]
	dash := x.start - e.t.lineStart(x.start)
	old := make([]string, len(v.Content))
	for i, n := range v.Content {
		old[i] = n.Value
	}
	kept := slices.DeleteFunc(slices.Clone(old), func(n string) bool { return !slices.Contains(needs, n) })
	if slices.Equal(kept, needs[:min(len(kept), len(needs))]) {
		last := -1
		for i, n := range v.Content {
			if slices.Contains(needs, old[i]) {
				last = i
				continue
			}
			start, end, err := e.lines(n, n)
			if err != nil {
				return err
			}
			e.splice(start, end, "") // not remove(): blank lines inside a needs list stay as they are
		}
		var b strings.Builder
		for _, n := range needs[len(kept):] {
			b.WriteString(strings.Repeat(" ", dash) + "- " + n + e.t.nl)
		}
		if b.Len() > 0 {
			at := e.linesEnd(v.Content[max(last, 0)], dash)
			if last < 0 {
				at, _, _ = e.lines(v.Content[0], v.Content[0])
			}
			e.insert(at, b.String())
		}
		return nil
	}
	if strings.Contains(string(e.t.src[x.start:x.end]), "#") {
		return e.refuse("has comments between its items, which a reordered list can't keep")
	}
	lines := make([]string, len(needs))
	for j, n := range needs {
		lines[j] = "- " + n
	}
	e.splice(x.start, x.end, strings.Join(lines, e.t.nl+strings.Repeat(" ", dash)))
	return nil
}

// RenameNode renames a node, in other nodes' needs and in every expression that reads it: needs.<id> in jobs,
// jobs.<id> in workflow_call outputs.
func RenameNode(content []byte, id, newID string) ([]byte, error) {
	e, err := open(content, "jobs."+id)
	if err != nil {
		return nil, err
	}
	k, _, _, err := e.job(id)
	if err != nil {
		return nil, err
	}
	if !jobIDPattern.MatchString(newID) {
		return nil, fmt.Errorf("%q isn't a valid node id: letters, digits, - and _, starting with a letter or _", newID)
	}
	if newID == id {
		return content, nil
	}
	if keyIndex(e.jobs, newID) >= 0 {
		return nil, fmt.Errorf("a node %s already exists", newID)
	}
	if k.Style&yaml.TaggedStyle != 0 || k.Anchor != "" {
		return nil, e.refuse("has a YAML tag or anchor on its key")
	}
	x := e.m.ext[k]
	e.splice(x.start, x.end, newID)
	for i := 0; i+1 < len(e.jobs.Content); i += 2 {
		job := e.jobs.Content[i+1]
		if err := e.hiddenNeed(e.jobs.Content[i].Value, job, id); err != nil {
			return nil, err
		}
		needs := mapGet(job, "needs")
		if needs == nil || job.Kind != yaml.MappingNode {
			continue
		}
		items := []*yaml.Node{needs}
		if needs.Kind == yaml.SequenceNode {
			items = needs.Content
		}
		for j, n := range items {
			if n.Kind != yaml.ScalarNode || !strings.EqualFold(n.Value, id) {
				continue
			}
			e.field = "jobs." + e.jobs.Content[i].Value + ".needs"
			if err := e.shared(n); err != nil {
				return nil, err
			}
			nx := e.m.ext[n]
			e.splice(nx.start, nx.end, newID)
			w := e.wantJob(e.jobs.Content[i].Value)
			if list, ok := w["needs"].([]any); ok {
				list[j] = newID
			} else {
				w["needs"] = newID
			}
		}
	}
	e.field = "jobs." + id
	uses, err := e.readers(id)
	if err != nil {
		return nil, err
	}
	for _, u := range uses {
		if err := e.shared(u.node); err != nil {
			return nil, err
		}
		if err := e.rewriteID(u, id, newID); err != nil {
			return nil, err
		}
		value := u.node.Value
		for _, span := range slices.Backward(u.spans) {
			value = value[:span] + newID + value[span+len(id):]
		}
		setAt(e.want, u.path, value)
	}
	jobs := e.wantJobs()
	jobs[newID] = jobs[id]
	delete(jobs, id)
	return e.finish()
}

// setAt sets the decoded value at path.
func setAt(doc any, path []any, value any) {
	for i, p := range path {
		last := i == len(path)-1
		key, isKey := p.(string)
		index, _ := p.(int)
		switch d := doc.(type) {
		case map[string]any:
			if last && isKey {
				d[key] = value
				return
			}
			doc = d[key]
		case []any:
			if index >= len(d) {
				return
			}
			if last {
				d[index] = value
				return
			}
			doc = d[index]
		}
	}
}

// SetNeeds sets the nodes a node needs; empty removes needs:.
func SetNeeds(content []byte, id string, needs []string) ([]byte, error) {
	e, err := open(content, "jobs."+id+".needs")
	if err != nil {
		return nil, err
	}
	_, job, _, err := e.job(id)
	if err != nil {
		return nil, err
	}
	if err := checkNeeds(needs); err != nil {
		return nil, err
	}
	if err := e.writeNeeds(job, e.wantJob(id), needs); err != nil {
		return nil, err
	}
	return e.finish()
}

// SetIf sets a node's if: condition; empty removes it.
func SetIf(content []byte, id, cond string) ([]byte, error) {
	e, err := open(content, "jobs."+id+".if")
	if err != nil {
		return nil, err
	}
	_, job, _, err := e.job(id)
	if err != nil {
		return nil, err
	}
	if cond == "" {
		err = e.removeKey(job, e.wantJob(id), "if")
	} else {
		err = e.setKey(job, e.wantJob(id), "if", cond, after(job, "name", "needs"))
	}
	if err != nil {
		return nil, err
	}
	return e.finish()
}

// SetFailIf sets the fail-if of an agent or prompt node; empty removes it.
func SetFailIf(content []byte, id, cond string) ([]byte, error) {
	g, err := ParseGraph("", content)
	if g == nil {
		return nil, err
	}
	i := slices.IndexFunc(g.Nodes, func(n Node) bool { return n.ID == id })
	if i < 0 {
		return nil, fmt.Errorf("no node %q", id)
	}
	if k := g.Nodes[i].Kind; k != KindAgent && k != KindPrompt {
		return nil, fmt.Errorf("%s nodes have no fail-if; only agent and prompt nodes do", k)
	}
	if cond == "" {
		return RemoveField(content, id, "with.fail-if")
	}
	return SetField(content, id, "with.fail-if", cond)
}

// steps returns a job's block steps: list.
func (e *editor) steps(id string) (*yaml.Node, *yaml.Node, []any, error) {
	_, job, n, err := e.job(id)
	if err != nil {
		return nil, nil, nil, err
	}
	if n.Kind != KindJob && n.Kind != KindWorkflow {
		return nil, nil, nil, fmt.Errorf("%s runs one node step; edit its inputs instead", id)
	}
	if n.Kind == KindWorkflow {
		return nil, nil, nil, fmt.Errorf("%s calls a workflow and has no steps", id)
	}
	i := keyIndex(job, "steps")
	if i < 0 {
		return job, nil, nil, nil
	}
	steps := job.Content[i+1]
	if err := e.shared(steps); err != nil {
		return nil, nil, nil, err
	}
	if steps.Kind != yaml.SequenceNode && !isEmpty(steps) {
		return nil, nil, nil, e.refuse("isn't a list")
	}
	list, _ := e.wantJob(id)["steps"].([]any)
	return job, steps, list, nil
}

func (e *editor) stepIndex(steps *yaml.Node, i int) error {
	if steps == nil || i < 0 || i >= len(steps.Content) {
		return fmt.Errorf("no step %d", i)
	}
	return nil
}

// AddStep inserts a step into a job before step at, or last when at is the number of steps.
func AddStep(content []byte, id string, at int, s NewStep) ([]byte, error) {
	e, err := open(content, "jobs."+id+".steps")
	if err != nil {
		return nil, err
	}
	job, steps, list, err := e.steps(id)
	if err != nil {
		return nil, err
	}
	entries, err := s.entries()
	if err != nil {
		return nil, err
	}
	count := 0
	if steps != nil && steps.Kind == yaml.SequenceNode {
		count = len(steps.Content)
	}
	if at < 0 || at > count {
		return nil, fmt.Errorf("no step position %d", at)
	}
	if count == 0 {
		if steps != nil {
			if err := e.removeKey(job, e.wantJob(id), "steps"); err != nil {
				return nil, err
			}
		}
		if err := e.insertEntry(job, -1, "steps", [][]kv{entries}); err != nil {
			return nil, err
		}
		e.wantJob(id)["steps"] = []any{wantOf(entries)}
		return e.finish()
	}
	if err := e.block(steps); err != nil {
		return nil, err
	}
	dash := e.m.dash(e.m.ext[steps.Content[0]].start)
	indent := dash - e.t.lineStart(dash)
	var b strings.Builder
	if err := e.render(&b, entries, indent+2, strings.Repeat(" ", indent)+"- "); err != nil {
		return nil, err
	}
	if at < count {
		start, _, err := e.lines(steps.Content[at], steps.Content[at])
		if err != nil {
			return nil, err
		}
		e.insert(start, b.String())
	} else {
		_, end, err := e.lines(steps.Content[count-1], steps.Content[count-1])
		if err != nil {
			return nil, err
		}
		e.insert(end, b.String())
	}
	e.wantJob(id)["steps"] = slices.Insert(list, at, wantOf(entries))
	return e.finish()
}

// RemoveStep removes a job's step.
func RemoveStep(content []byte, id string, index int) ([]byte, error) {
	e, err := open(content, "jobs."+id+".steps")
	if err != nil {
		return nil, err
	}
	_, steps, list, err := e.steps(id)
	if err != nil {
		return nil, err
	}
	if err := e.stepIndex(steps, index); err != nil {
		return nil, err
	}
	if err := e.block(steps); err != nil {
		return nil, err
	}
	if len(steps.Content) == 1 {
		return nil, fmt.Errorf("%s has only this step; a job needs at least one", id)
	}
	start, end, err := e.lines(steps.Content[index], steps.Content[index])
	if err != nil {
		return nil, err
	}
	e.remove(start, end)
	e.wantJob(id)["steps"] = slices.Delete(list, index, index+1)
	return e.finish()
}

// MoveStep moves a job's step from one position to another, its lines and comments unchanged.
func MoveStep(content []byte, id string, from, to int) ([]byte, error) {
	e, err := open(content, "jobs."+id+".steps")
	if err != nil {
		return nil, err
	}
	_, steps, list, err := e.steps(id)
	if err != nil {
		return nil, err
	}
	if err := e.stepIndex(steps, from); err != nil {
		return nil, err
	}
	if err := e.stepIndex(steps, to); err != nil {
		return nil, err
	}
	if from == to {
		return content, nil
	}
	if err := e.block(steps); err != nil {
		return nil, err
	}
	start, end, err := e.lines(steps.Content[from], steps.Content[from])
	if err != nil {
		return nil, err
	}
	text := string(e.t.src[start:end])
	if !strings.HasSuffix(text, "\n") {
		text += e.t.nl
	}
	var at int
	if to > from {
		_, at, err = e.lines(steps.Content[to], steps.Content[to])
	} else {
		at, _, err = e.lines(steps.Content[to], steps.Content[to])
	}
	if err != nil {
		return nil, err
	}
	e.remove(start, end)
	e.insert(at, text)
	step := list[from]
	list = slices.Delete(list, from, from+1)
	e.wantJob(id)["steps"] = slices.Insert(list, to, step)
	return e.finish()
}

// disabledPrefix starts the if: of a step DisableStep turned off that already had a condition.
const disabledPrefix = "false && ("

// Disabled reports whether a step is turned off by an if: false, as DisableStep writes it.
func (s Step) Disabled() bool {
	return s.If == "false" || strings.HasPrefix(s.If, disabledPrefix) && strings.HasSuffix(s.If, ")")
}

// Cond is the step's own condition: what a step DisableStep turned off goes back to when it's turned on.
func (s Step) Cond() string {
	switch {
	case !s.Disabled():
		return s.If
	case s.If == "false":
		return ""
	}
	return strings.TrimSuffix(strings.TrimPrefix(s.If, disabledPrefix), ")")
}

// DisableStep turns a job's step off with if: false, keeping a condition it had as if: false && (<condition>), or turns it
// back on.
func DisableStep(content []byte, id string, index int, disabled bool) ([]byte, error) {
	e, err := open(content, fmt.Sprintf("jobs.%s.steps[%d].if", id, index))
	if err != nil {
		return nil, err
	}
	_, steps, list, err := e.steps(id)
	if err != nil {
		return nil, err
	}
	if err := e.stepIndex(steps, index); err != nil {
		return nil, err
	}
	step := steps.Content[index]
	want, ok := list[index].(map[string]any)
	if step.Kind != yaml.MappingNode || !ok {
		return nil, e.refuse("isn't a mapping")
	}
	cur, wrap := Step{}, func(s string) string { return s }
	if i := keyIndex(step, "if"); i >= 0 {
		raw := step.Content[i+1].Value
		if cur.If = stripExpr(raw); cur.If != strings.TrimSpace(raw) {
			wrap = func(s string) string { return "${{ " + s + " }}" } // keep the condition's ${{ }}
		}
	}
	switch {
	case disabled == cur.Disabled():
		return content, nil
	case disabled && cur.If == "":
		err = e.setKey(step, want, "if", "false", -1)
	case disabled:
		err = e.setKey(step, want, "if", wrap(disabledPrefix+cur.If+")"), -1)
	case cur.If == "false":
		err = e.removeKey(step, want, "if")
	default:
		err = e.setKey(step, want, "if", wrap(cur.Cond()), -1)
	}
	if err != nil {
		return nil, err
	}
	return e.finish()
}
