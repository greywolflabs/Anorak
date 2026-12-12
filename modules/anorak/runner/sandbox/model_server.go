// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"
)

// modelCheckTimeout bounds the launcher's model-server op, past the runner's own bound on the job.
const modelCheckTimeout = 2*agent.ModelCheckKind + agent.ModelCheckList

// modelServer is the launcher's model-server op: it checks the model server its request names from the person's own
// account, where their engines call it from, and answers the result. The key comes on its standard input.
func modelServer(ctx context.Context, stdin io.Reader, stdout io.Writer) error {
	var req runner.ModelCheckRequest
	if err := json.NewDecoder(io.LimitReader(stdin, 64*1024)).Decode(&req); err != nil {
		return fmt.Errorf("model-server reads a request: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, modelCheckTimeout)
	defer cancel()
	res := runner.CheckModelServer(ctx, &req, runner.ModelCheckOptions{})
	return json.NewEncoder(stdout).Encode(&res)
}

// CheckModelServer checks a model server as the person's OS user.
func (u *UnixUser) CheckModelServer(ctx context.Context, person int64, req *runner.ModelCheckRequest) (*agent.ModelServerCheckResult, error) {
	osUser, err := u.osUser(person)
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	out, err := run(u.command(ctx, osUser, person, "model-server"), b)
	if err != nil {
		return nil, err
	}
	var res agent.ModelServerCheckResult
	if err := json.Unmarshal(out, &res); err != nil {
		return nil, fmt.Errorf("the launcher's model-server answered no result: %w", err)
	}
	return &res, nil
}

// withModelServer points the engine's environment at the turn's model server, one value per variable.
func withModelServer(env []string, engine string, h *ExecHeader, home, dir string) []string {
	set, drop := agent.ModelServerEnv(engine, h.ModelServer, h.Model, home, dir, h.Node)
	for _, kv := range set {
		k, _, _ := strings.Cut(kv, "=")
		drop = append(drop, k)
	}
	env = slices.DeleteFunc(env, func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return slices.Contains(drop, k)
	})
	return append(env, set...)
}
