// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runners

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
)

// What an Add runner container may take, as its unit sets
const (
	oneOffCPU    = 2.0
	oneOffMemory = 3 * 1024 * 1024 * 1024
)

// Capacity compares a fleet's peak with the machine
type Capacity struct {
	CPUs       float64 // the machine's, as the account's user session may use them
	Memory     int64
	PeakCPUs   float64 // the fleet's runners, the runners on their way out, and the Add runner containers
	PeakMemory int64
	Limits     bool // the user session hands containers the cpu and memory controllers, so the limits hold
}

// Needs is what an apply of this fleet needs confirmed
func (c Capacity) Needs() int {
	needs := 0
	if !c.Limits {
		needs |= anorak_model.FleetNeedsLimits
	}
	if c.PeakCPUs > c.CPUs || c.PeakMemory > c.Memory {
		needs |= anorak_model.FleetNeedsCapacity
	}
	return needs
}

// FleetCapacity is the peak of applying spec: its runners, every slot on its way out or that this apply retires (busy or
// not, as one may still run a job it had claimed beside its replacement), and the runner containers outside the fleet
// but those in leaving, which the apply removes.
func FleetCapacity(ctx context.Context, spec *anorak_model.FleetSpec, leaving map[int64]bool) (Capacity, error) {
	acc, err := CurrentAccount()
	if err != nil {
		return Capacity{}, err
	}
	have, err := Controllers(acc.UID)
	if err != nil {
		return Capacity{}, err
	}
	c := Capacity{Limits: slices.Contains(have, "cpu") && slices.Contains(have, "memory")}
	if c.CPUs, c.Memory, err = Machine(acc.UID); err != nil {
		return Capacity{}, err
	}
	for _, t := range spec.Templates {
		c.PeakCPUs += float64(t.Count) * t.CPU
		c.PeakMemory += int64(t.Count) * t.Memory
	}
	slots, err := anorak_model.ListFleetSlots(ctx, 0)
	if err != nil {
		return Capacity{}, err
	}
	for _, s := range slots {
		if s.LeavesWith(spec) {
			c.PeakCPUs += s.CPU
			c.PeakMemory += s.Memory
		}
	}
	oneOff, err := managed(ctx)
	if err != nil {
		return Capacity{}, err
	}
	oneOff = slices.DeleteFunc(oneOff, func(r *actions_model.ActionRunner) bool { return leaving[r.ID] })
	c.PeakCPUs += float64(len(oneOff)) * oneOffCPU
	c.PeakMemory += int64(len(oneOff)) * oneOffMemory
	return c, nil
}

// Machine is the CPUs and memory the account's user session may use: the host's, lowered by the session's cgroup
// limits. Tests swap it.
var Machine = func(uid string) (float64, int64, error) {
	cpus := float64(runtime.NumCPU())
	memory, err := memTotal()
	if err != nil {
		return 0, 0, err
	}
	dir := fmt.Sprintf("/sys/fs/cgroup/user.slice/user-%[1]s.slice/user@%[1]s.service", uid)
	if data, err := os.ReadFile(dir + "/cpu.max"); err == nil {
		if f := strings.Fields(string(data)); len(f) == 2 && f[0] != "max" {
			quota, qerr := strconv.ParseFloat(f[0], 64)
			period, perr := strconv.ParseFloat(f[1], 64)
			if qerr == nil && perr == nil && period > 0 {
				cpus = min(cpus, quota/period)
			}
		}
	}
	if data, err := os.ReadFile(dir + "/memory.max"); err == nil {
		if n, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64); err == nil {
			memory = min(memory, n)
		}
	}
	return cpus, memory, nil
}

func memTotal() (int64, error) {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, err
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if rest, ok := strings.CutPrefix(line, "MemTotal:"); ok {
			kb, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimSpace(rest), " kB"), 10, 64)
			return kb * 1024, err
		}
	}
	return 0, errors.New("no MemTotal in /proc/meminfo")
}
