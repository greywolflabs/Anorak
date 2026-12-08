// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"fmt"
	"regexp"
	"strings"

	actions_model "gitea.dev/models/actions"

	"github.com/kballard/go-shellquote"
	"go.yaml.in/yaml/v4"
)

// RunnerContainerPrefix starts an Add runner container's key, which is its unit, container and runner name
const RunnerContainerPrefix = "anorak-container-"

var runnerContainerRE = regexp.MustCompile(`^` + RunnerContainerPrefix + `[0-9a-f]{12}$`)

// IsRunnerContainer reports whether a runner is an Add runner container, by its name, which Add sets before anything else
func IsRunnerContainer(r *actions_model.ActionRunner) bool {
	return r.OwnerID == 0 && r.RepoID == 0 && IsRunnerContainerKey(r.Name)
}

func IsRunnerContainerKey(key string) bool { return runnerContainerRE.MatchString(key) }

// jobOptionFlags are the docker run flags a job on a long-lived runner container may set in its container or service
// options, true for a boolean, as act_runner 0.6.1's flag set has them. Each touches only the container it's given to.
var jobOptionFlags = map[string]bool{
	"env": false, "user": false, "workdir": false, "hostname": false, "entrypoint": false, "label": false,
	"memory": false, "memory-swap": false, "memory-reservation": false, "cpus": false, "shm-size": false,
	"pids-limit": false, "tmpfs": false, "add-host": false, "stop-signal": false, "stop-timeout": false,
	"health-cmd": false, "health-interval": false, "health-retries": false, "health-timeout": false,
	"health-start-period": false, "init": true,
	"tty": true, "interactive": true, "read-only": true, "no-healthcheck": true,
}

var jobOptionShorthands = map[byte]string{'e': "env", 'u': "user", 'w': "workdir", 'h': "hostname", 'l': "label", 'm': "memory", 't': "tty", 'i': "interactive"}

const unreadable = "something Anorak can't read"

// JobOptionsRefusal names what in a job's container or service options a long-lived runner container doesn't run, or
// "" when there is nothing. act_runner passes every docker run flag there to the job's Docker but --privileged, so one
// like --cap-add or --pid reaches the runner's own processes; anything that can't be read for sure is refused.
func JobOptionsRefusal(job *actions_model.ActionRunJob) string {
	j, err := job.ParseJob()
	if err != nil {
		return unreadable
	}
	if j.RawContainer.Kind != 0 && j.RawContainer.Kind != yaml.ScalarNode { // a string is only the image
		var c map[string]any
		if j.RawContainer.Decode(&c) != nil {
			return unreadable
		}
		if why := optionsRefusal(c["options"]); why != "" {
			return why
		}
	}
	if j.Services.Kind != 0 {
		var services map[string]map[string]any
		if j.Services.Decode(&services) != nil {
			return unreadable
		}
		for _, s := range services {
			if why := optionsRefusal(s["options"]); why != "" {
				return why
			}
		}
	}
	return ""
}

func optionsRefusal(v any) string {
	if v == nil {
		return ""
	}
	s, ok := v.(string)
	if !ok {
		return unreadable
	}
	if strings.Contains(s, "${{") {
		return "an expression" // only the runner knows what it gives
	}
	args, err := shellquote.Split(s)
	if err != nil {
		return unreadable
	}
	return flagsRefusal(args)
}

// flagsRefusal reads args as pflag does, which is how act_runner reads them: a value flag takes the rest of its own
// argument or else the next one, whatever it looks like
func flagsRefusal(args []string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case strings.HasPrefix(a, "--") && len(a) > 2:
			name, _, hasValue := strings.Cut(a[2:], "=")
			isBool, ok := jobOptionFlags[name]
			if !ok {
				return "--" + name
			}
			if !isBool && !hasValue {
				i++ // the value; a missing one fails the job in act_runner
			}
		case strings.HasPrefix(a, "-") && len(a) > 1 && a != "--":
			for k := 1; k < len(a); k++ {
				name, ok := jobOptionShorthands[a[k]]
				if !ok {
					return "-" + string(a[k])
				}
				if k+1 < len(a) && a[k+1] == '=' {
					break // the rest is this flag's value
				}
				if !jobOptionFlags[name] {
					if k+1 == len(a) {
						i++
					}
					break
				}
			}
		default:
			return fmt.Sprintf("%q", a) // an argument that is no flag, or what follows --
		}
	}
	return ""
}
