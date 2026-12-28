// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"

	"gitea.dev/actionslib/pkg/expreval"
	"gitea.dev/actionslib/pkg/exprparser"
	"gitea.dev/actionslib/pkg/model"
	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"
)

const (
	maxEventExprLen   = 1000
	maxEventInputs    = 50
	maxEventInputsLen = 32 * 1024 // all values of one run together, which its row keeps
)

// eventExprFields are the github context's fields a condition or a setting reads: what is known before a run exists.
var eventExprFields = []string{"event", "event_name", "ref", "ref_name", "sha", "actor", "repository"}

// TakesFilter reports whether an event config of this type may have filter. A schedule and ▶ Run now have no event to
// read, and Before publishing starts without matching.
func (et *EventType) TakesFilter(filter EventFilter) bool {
	if filter == FilterIf || filter == FilterInputs {
		return et.Name != "schedule" && et.Name != dispatchEvent && et.Name != BeforePublishingEvent
	}
	return slices.Contains(et.Filters, filter)
}

// eventCondExpr is a condition as ${{ }} text, which it may leave out.
func eventCondExpr(cond string) string {
	if strings.Contains(cond, "${{") {
		return cond
	}
	return "${{ " + cond + " }}"
}

// checkEventCond refuses a condition that isn't one expression on the event: text around a ${{ }} would always be true.
func checkEventCond(cond string) error {
	if strings.Contains(cond, "${{") && (!strings.HasPrefix(cond, "${{") || !strings.HasSuffix(cond, "}}") || strings.Count(cond, "${{") > 1) {
		return errors.New("write it as one expression, like github.event.is_pull && github.event.sender_can_write")
	} else if strings.TrimSpace(cond) == "" {
		return errors.New("is empty")
	}
	return checkEventExpr(eventCondExpr(cond))
}

// checkEventExpr refuses text whose ${{ }} doesn't parse or reads anything but the event.
func checkEventExpr(text string) error {
	if len(text) > maxEventExprLen {
		return fmt.Errorf("is longer than %d characters", maxEventExprLen)
	}
	var problem error
	seen := map[exprparser.ExprNode]bool{} // the github nodes under a field that is read
	known := func(name string) bool {
		return slices.ContainsFunc(eventExprFields, func(f string) bool { return exprparser.OrdinalIgnoreCaseEqual(f, name) })
	}
	bad := expreval.Match(text, func(node exprparser.ExprNode) bool {
		switch n := node.(type) {
		case *exprparser.ObjectDerefNode:
			if v, ok := n.Receiver.(*exprparser.VariableNode); ok && known(n.Property) {
				seen[v] = true
			}
		case *exprparser.IndexAccessNode:
			v, isVar := n.Operand.(*exprparser.VariableNode)
			if s, ok := n.Index.(*exprparser.StringNode); ok && isVar && known(s.Value) {
				seen[v] = true
			}
		case *exprparser.FuncCallNode:
			if exprparser.IsStatusFunctionCall(n) || exprparser.OrdinalIgnoreCaseEqual(n.Callee, "hashFiles") {
				problem = fmt.Errorf("%s() only works in a job", n.Callee)
			}
		case *exprparser.VariableNode:
			if !exprparser.OrdinalIgnoreCaseEqual(n.Name, "github") && !exprparser.OrdinalIgnoreCaseEqual(n.Name, "gitea") {
				problem = fmt.Errorf("%s isn't known before the run starts: read the event, like github.event.action", n.Name)
			} else if !seen[n] {
				problem = fmt.Errorf("read one of %s.%s", n.Name, strings.Join(eventExprFields, ", "+n.Name+"."))
			}
		}
		return problem != nil
	})
	if problem == nil && bad { // it doesn't parse: evaluating says why
		_, problem = expreval.New(exprparser.NewInterpeter(&exprparser.EvaluationEnvironment{Github: &model.GithubContext{}}, exprparser.Config{}).Evaluate).Interpolate(text)
		problem = cmp.Or(problem, errors.New("isn't a valid expression"))
	}
	return problem
}

// ParseEventInput splits an event's inputs entry, name=value, into the setting and what fills it.
func ParseEventInput(entry string) (name, value string, _ error) {
	name, value, ok := strings.Cut(entry, "=")
	name, value = strings.TrimSpace(name), strings.TrimSpace(value)
	switch {
	case !ok || name == "" || strings.ContainsFunc(name, unicode.IsSpace):
		return "", "", fmt.Errorf("%q isn't a setting and its value: write name=value, like environment=${{ github.event.command.args }}", entry)
	case value == "":
		return "", "", fmt.Errorf("%s has no value: leave it out to keep the setting's own", name)
	case strings.Contains(value, "${{"):
		if err := checkEventExpr(value); err != nil {
			return "", "", fmt.Errorf("%s: %w", name, err)
		}
	case len(value) > maxEventExprLen:
		return "", "", fmt.Errorf("%s: is longer than %d characters", name, maxEventExprLen)
	}
	return name, value, nil
}

// checkEventInputNames refuses more inputs than fit and a setting filled twice, neither of which one entry shows.
func checkEventInputNames(entries []string) error {
	if len(entries) > maxEventInputs {
		return fmt.Errorf("at most %d settings", maxEventInputs)
	}
	seen := map[string]bool{}
	for _, entry := range entries {
		name, _, _ := strings.Cut(entry, "=")
		if name = strings.TrimSpace(name); seen[name] {
			return fmt.Errorf("fills %s twice", name)
		}
		seen[name] = true
	}
	return nil
}

// checkEventParams checks a trigger's saved settings together with those its events fill: each event but ▶ Run now has to
// leave the pipeline startable, and a setting every event fills needs no saved value. Problems of the saved ones are named
// by the setting, those of an event's by its inputs.
func checkEventParams(params []pipeline.Param, saved map[string]any, events []*anorak_model.EventConfig) (settings, inputs pipeline.FieldErrors) {
	starts := 0
	filled := map[string]int{}
	for i, ev := range events {
		if ev.Type == dispatchEvent {
			continue
		}
		starts++
		for j, entry := range ev.Inputs {
			name, value, err := ParseEventInput(entry)
			if err != nil {
				continue // normalizeEvents reports it
			}
			filled[name]++
			k := slices.IndexFunc(params, func(p pipeline.Param) bool { return p.Name == name })
			var problem error
			if k < 0 {
				problem = fmt.Errorf("the pipeline has no setting %s", name)
			} else if !strings.Contains(value, "${{") {
				if errs, ok := errors.AsType[pipeline.FieldErrors](pipeline.ValidateParams(params[k:k+1], map[string]any{name: value})); ok {
					problem = errs[0]
				}
			}
			if problem != nil {
				inputs = append(inputs, pipeline.FieldError{Field: fmt.Sprintf("events[%d].inputs[%d]", i, j), Message: problem.Error()})
			}
		}
	}
	errs, _ := errors.AsType[pipeline.FieldErrors](pipeline.ValidateParams(params, saved))
	for _, e := range errs {
		if v := saved[e.Field]; (v == nil || v == "") && starts > 0 && filled[e.Field] == starts {
			continue
		}
		settings = append(settings, e)
	}
	return settings, inputs
}

// eventPayload is a request's payload plus who its sender is in the code repo, for conditions and jobs alike.
func eventPayload(ctx context.Context, repo *repo_model.Repository, req *RunRequest) (*EventPayload, error) {
	base, err := req.Payload()
	if err != nil {
		return nil, err
	}
	fields := map[string]json.Value{}
	if err := json.Unmarshal([]byte(base.JSON), &fields); err != nil {
		return nil, err
	}
	write, admin, err := senderAccess(ctx, repo, req.Doer)
	if err != nil {
		return nil, err
	}
	for name, v := range map[string]bool{"sender_can_write": write, "sender_is_admin": admin} {
		if fields[name], err = json.Marshal(v); err != nil {
			return nil, err
		}
	}
	out := *base
	b, err := json.MarshalDeterministic(fields)
	out.JSON = string(b)
	return &out, err
}

// senderAccess is whether doer may write repo's code and whether they manage it: neither for nobody, as a schedule.
func senderAccess(ctx context.Context, repo *repo_model.Repository, doer *user_model.User) (write, admin bool, _ error) {
	if doer == nil || doer.ID <= 0 {
		return false, false, nil
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	if err != nil {
		return false, false, err
	}
	return perm.CanWrite(unit_model.TypeCode), perm.IsAdmin(), nil
}

// eventEvaluator evaluates conditions and settings against the event of req, a run of event.
func eventEvaluator(ctx context.Context, repo *repo_model.Repository, req *RunRequest, event string) (*expreval.Evaluator, error) {
	payload, err := eventPayload(ctx, repo, req)
	if err != nil {
		return nil, err
	}
	github := &model.GithubContext{
		EventName: event, Ref: req.Ref.String(), RefName: req.Ref.ShortName(), Sha: req.CommitSHA, Repository: repo.FullName(),
	}
	if req.Doer != nil {
		github.Actor = req.Doer.Name
	}
	if err := json.Unmarshal([]byte(payload.JSON), &github.Event); err != nil {
		return nil, err
	}
	return new(expreval.New(exprparser.NewInterpeter(&exprparser.EvaluationEnvironment{Github: github}, exprparser.Config{}).Evaluate)), nil
}

// eventStart is how an event starts a trigger: with which settings filled, or why it can't.
type eventStart struct {
	inputs map[string]any
	err    error
}

// startOf decides how req's event starts a trigger with configs, those whose filters let it through: the first whose
// condition holds fills the settings. It is nil when every condition is false, so nothing runs. A condition that can't be
// evaluated only counts when no other holds, and then the run fails saying so.
func startOf(ctx context.Context, repo *repo_model.Repository, req *RunRequest, event string, configs []*anorak_model.EventConfig) *eventStart {
	var eval *expreval.Evaluator
	var failed *eventStart
	fail := func(err error) *eventStart { return &eventStart{err: fmt.Errorf("%s: %w", event, err)} }
	for _, ev := range configs {
		if ev.If == "" && len(ev.Inputs) == 0 {
			return &eventStart{}
		}
		if eval == nil { // the payload is only built when something reads it
			var err error
			if eval, err = eventEvaluator(ctx, repo, req, event); err != nil {
				return fail(err)
			}
		}
		if ev.If != "" {
			ok, err := eval.EvalBool(eventCondExpr(ev.If), exprparser.DefaultStatusCheckNone)
			if err != nil && failed == nil {
				failed = fail(fmt.Errorf("its condition can't be read: %w", err))
			}
			if err != nil || !ok {
				continue
			}
		}
		inputs, err := eventInputs(eval, ev.Inputs)
		if err != nil {
			return fail(err)
		}
		return &eventStart{inputs: inputs}
	}
	return failed
}

// eventInputs are the settings entries fill. An empty value fills nothing, so the setting keeps its own.
func eventInputs(eval *expreval.Evaluator, entries []string) (map[string]any, error) {
	inputs, size := map[string]any{}, 0
	for _, entry := range entries {
		name, value, err := ParseEventInput(entry)
		if err != nil {
			return nil, err
		}
		if value, err = eval.Interpolate(value); err != nil {
			return nil, fmt.Errorf("setting %s: %w", name, err)
		}
		if value = strings.TrimSpace(value); value == "" {
			continue
		}
		if size += len(value); size > maxEventInputsLen {
			return nil, fmt.Errorf("setting %s: the event's text is too long, %d KB at most", name, maxEventInputsLen/1024)
		}
		inputs[name] = value
	}
	return inputs, nil
}

// matchingEvents are the configs match accepts, stopping at the first that starts whatever the event holds.
func matchingEvents(events []*anorak_model.EventConfig, match func(*anorak_model.EventConfig) bool) (matched []*anorak_model.EventConfig) {
	for _, ev := range events {
		if match(ev) {
			matched = append(matched, ev)
			if ev.If == "" {
				break
			}
		}
	}
	return matched
}

// apply gives req the settings the event fills, over its trigger's saved ones, and why it can't run.
func (s *eventStart) apply(req *RunRequest) {
	req.Err = cmp.Or(req.Err, s.err)
	if len(s.inputs) > 0 {
		req.Params = maps.Clone(paramsOrEmpty(req.Params))
		maps.Copy(req.Params, s.inputs)
	}
}
