// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package jobparser

import (
	"gitea.dev/actionslib/pkg/model"
)

// StrategyAndMatrix returns an expanded job's strategy and matrix contexts, for Anorak's own runner, which evaluates its job on the server.
func (j *Job) StrategyAndMatrix() (strategy, matrix map[string]any, err error) {
	strategy = j.Strategy.context()
	if j.Strategy.RawMatrix.Kind == 0 {
		return strategy, map[string]any{}, nil
	}
	combos, err := (&model.Job{Strategy: j.Strategy.actStrategy()}).GetMatrixes()
	if err != nil {
		return nil, nil, err
	}
	if len(combos) != 1 {
		return strategy, map[string]any{}, nil // not expanded into one combination, so no matrix values yet
	}
	return strategy, combos[0], nil
}
