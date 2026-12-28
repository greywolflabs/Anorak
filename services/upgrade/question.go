// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package upgrade

import (
	"context"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"

	"xorm.io/builder"
)

// DrainMinutes is how long an upgrade on a multi-user install waits for people's agents: install.sh's --drain-wait
// default, which the helper's run of it keeps.
const DrainMinutes = 10

// TurnsStopped counts the agent turns the restart stops: those on the hosts that run on this server, the built-in
// host and people's containers. Hosts on other machines keep theirs.
func TurnsStopped(ctx context.Context) (int64, error) {
	return db.GetEngine(ctx).Table("anorak_agent_lease").
		Join("INNER", "anorak_agent_runner", "anorak_agent_runner.id = anorak_agent_lease.runner_id").
		Where(builder.Or(builder.Eq{"anorak_agent_runner.builtin": true}, builder.Eq{"anorak_agent_runner.level": anorak_model.HostLevelPerson})).
		And(builder.In("anorak_agent_lease.state", anorak_model.LeaseActive, anorak_model.LeaseExpiring)).
		Count()
}
