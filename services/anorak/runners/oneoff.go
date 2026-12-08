// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runners

import "context"

// What the fleet's capacity counts each Add runner container at
const (
	OneOffCPU    = oneOffCPU
	OneOffMemory = oneOffMemory
)

// OneOffCount is how many Add runner containers there are, the runners outside the fleet that its capacity counts
func OneOffCount(ctx context.Context) (int, error) {
	all, err := managed(ctx)
	return len(all), err
}
