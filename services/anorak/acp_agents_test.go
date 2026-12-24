// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"slices"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const acpListFixture = `{"version":"1.0.0","agents":[
{"id":"goose","name":"goose","version":"1.62.0","description":"d","authors":["Block"],"license":"Apache-2.0","distribution":{"binary":{
 "linux-x86_64":{"archive":"https://github.com/block/goose/releases/download/v1.62.0/goose-x86_64-unknown-linux-gnu.tar.bz2","cmd":"./goose","args":["acp"],"sha256":"f161f421c5ccf604b344d750dbeab85fa1b651a2fe6ea6e697f0b7a0762acdb2"},
 "windows-x86_64":{"archive":"https://github.com/block/goose/releases/download/v1.62.0/goose.zip","cmd":"./goose.exe","sha256":"918cc14ba4c9c07683ee99492c2e0e0ea3d229c76fba359e8c4318bf64141207"}}}},
{"id":"cursor","name":"Cursor","version":"2026.12.04","distribution":{"binary":{"linux-x86_64":{"archive":"https://downloads.cursor.com/x.tar.gz","cmd":"./cursor-agent","args":["acp"],"env":{"CURSOR_X":"1"}}}}},
{"id":"qwen-code","name":"Qwen Code","version":"0.29.7","distribution":{"npx":{"package":"@qwen-code/qwen-code@0.29.7","args":["--acp"]}}},
{"id":"gemini","name":"Gemini CLI","version":"0.73.0","distribution":{"npx":{"package":"@google/gemini-cli@0.73.0"}}},
{"id":"Bad Id","name":"x","version":"1.0.0","distribution":{}}
]}`

func TestACPList(t *testing.T) {
	entries, err := parseACPList([]byte(acpListFixture))
	require.NoError(t, err)
	require.Len(t, entries, 4, "an id Anorak can't take is left out")
	byID := map[string]*ACPListEntry{}
	for i := range entries {
		byID[entries[i].ID] = &entries[i]
	}
	engine, builtIn := byID["gemini"].BuiltIn()
	assert.True(t, builtIn)
	assert.Equal(t, agent.EngineGemini, engine, "Connect opens its engine")
	_, err = ACPCandidate(byID["gemini"], nil)
	require.Error(t, err)
	qwen, err := ACPCandidate(byID["qwen-code"], nil)
	require.NoError(t, err, "a package's set is worked out by its check")
	assert.Equal(t, agent.ACPNpm, qwen.Kind)
	assert.Equal(t, &agent.ACPPackage{Name: "@qwen-code/qwen-code", Version: "0.29.7", Args: []string{"--acp"}, Env: []agent.EnvVar{}}, qwen.Package)
	require.Error(t, qwen.Validate(), "not a pin until its check wrote its packages down")

	pin, err := ACPCandidate(byID["goose"], nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"linux-x86_64"}, mapKeys(pin.Downloads), "only the kinds of machine Anorak runs agents on")
	assert.Equal(t, agent.SourceList, pin.Downloads["linux-x86_64"].Source)

	assert.Equal(t, []string{"linux-x86_64"}, byID["cursor"].Missing())
	_, err = ACPCandidate(byID["cursor"], nil)
	require.ErrorContains(t, err, "paste one")
	pasted := "9ac44fb6fc40325683dfcd58fe6948c44e412168fff0e2ac29fa6de386489bc7"
	pin, err = ACPCandidate(byID["cursor"], map[string]string{"linux-x86_64": pasted})
	require.NoError(t, err)
	assert.Equal(t, agent.ACPDownload{
		URL: "https://downloads.cursor.com/x.tar.gz", SHA256: pasted, Source: agent.SourceAdmin, Cmd: "./cursor-agent", Args: []string{"acp"},
		Env: []agent.EnvVar{{Name: "CURSOR_X", Value: "1"}},
	}, pin.Downloads["linux-x86_64"])
	_, err = ACPCandidate(byID["cursor"], map[string]string{"linux-x86_64": "not a sum"})
	require.Error(t, err)
}

func mapKeys[V any](m map[string]V) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestACPAgentChecks(t *testing.T) {
	t.Cleanup(func() { agent.SetACPAgents(nil, "") })
	f := newAgentsFixture(t)
	host := fixtureRunner(t, f)
	entries, err := parseACPList([]byte(acpListFixture))
	require.NoError(t, err)
	i := slices.IndexFunc(entries, func(e ACPListEntry) bool { return e.ID == "goose" })
	candidate, err := ACPCandidate(&entries[i], nil)
	require.NoError(t, err)
	require.Equal(t, "goose", candidate.ID)

	_, err = QueueACPCheck(f.ctx, f.user.ID, host.ID, anorak_model.ACPCheckAdd, candidate, 0)
	require.ErrorIs(t, err, errACPHostNoAgents)
	host.Capabilities.Extensions = []string{agent.ExtensionACPAgents}
	_, err = db.GetEngine(f.ctx).ID(host.ID).Cols("capabilities").Update(host)
	require.NoError(t, err)
	require.NoError(t, anorak_model.SetAgentHostUsers(f.ctx, host, hostUsers(f.user.ID), agent.ReportFormat2))
	_, err = QueueACPCheck(f.ctx, 4, host.ID, anorak_model.ACPCheckAdd, candidate, 0)
	require.ErrorIs(t, err, errACPHostUnmapped, "the check runs as the admin, who needs an account there")

	checkID, err := QueueACPCheck(f.ctx, f.user.ID, host.ID, anorak_model.ACPCheckAdd, candidate, 0)
	require.NoError(t, err)
	require.ErrorIs(t, AllowACPAgent(f.ctx, f.user.ID, checkID, nil, ""), errACPCheckNotOK, "not run yet")
	jobs := offerACPChecks(f.ctx, host, 1)
	require.Len(t, jobs, 1)
	assert.Equal(t, f.user.ID, jobs[0].Person)
	assert.Empty(t, offerACPChecks(f.ctx, host, 1), "claimed once")

	stale := agent.ACPCheckResult{ClaimGen: jobs[0].ClaimGen - 1}
	require.ErrorIs(t, ApplyACPCheck(f.ctx, host, checkID, &stale), errACPCheckFenced)
	ok := agent.ACPCheckResult{ClaimGen: jobs[0].ClaimGen, Platform: "linux-x86_64", Version: "1.62.0", SignIn: []string{"configure"}, Modes: []string{"auto", "approve"}}
	require.NoError(t, ApplyACPCheck(f.ctx, host, checkID, &ok))
	c, err := GetACPAgentCheck(f.ctx, checkID)
	require.NoError(t, err)
	assert.Equal(t, []string{"auto", "approve"}, c.Result.Modes)

	assert.Nil(t, acpAgentsFor(f.ctx, host, ""), "none allowed yet, none held")
	require.NoError(t, AllowACPAgent(f.ctx, f.user.ID, checkID, []string{"configure"}, "approve"))
	require.ErrorIs(t, AllowACPAgent(f.ctx, f.user.ID, checkID, nil, ""), errACPAgentThere)
	e, has := agent.EngineByName("goose")
	require.True(t, has, "the server's engine list has it at once")
	assert.Equal(t, "approve", e.ACP.Mode)

	box, err := ACPAdminBox(f.ctx)
	require.NoError(t, err)
	require.Len(t, box, 1)
	assert.Equal(t, "github.com/block/goose", box[0].Source)
	assert.Equal(t, "g", box[0].Letter)
	require.NotEmpty(t, box[0].Hosts)
	i = slices.IndexFunc(box[0].Hosts, func(h ACPAdminHost) bool { return h.ID == host.ID })
	assert.Equal(t, ACPPending, box[0].Hosts[i].State, "it takes them and hasn't reported this one")
	host.Capabilities.Engines = append(host.Capabilities.Engines, agent.EngineInfo{Name: "goose", Version: "1.62.0", Logins: []agent.Login{agent.LoginSubscription}, Checked: 1700000000})
	host.Capabilities.Platform = "linux-x86_64"
	_, err = db.GetEngine(f.ctx).ID(host.ID).Cols("capabilities").Update(host)
	require.NoError(t, err)
	box, err = ACPAdminBox(f.ctx)
	require.NoError(t, err)
	assert.Equal(t, ACPAdminHost{ID: host.ID, Name: host.Name, Platform: "linux-x86_64", State: ACPInstalled, Checked: 1700000000}, box[0].Hosts[i])
	assert.Equal(t, 1, box[0].On)

	pins := acpAgentsFor(f.ctx, host, "")
	require.NotNil(t, pins)
	require.Len(t, *pins, 1)
	assert.Equal(t, int64(1), (*pins)[0].Revision)
	assert.Nil(t, acpAgentsFor(f.ctx, host, agent.ACPAgentsDigest(*pins)), "the host holds them")

	require.NoError(t, TryAgainACPAgent(f.ctx, "goose"))
	pins = acpAgentsFor(f.ctx, host, agent.ACPAgentsDigest(*pins))
	require.NotNil(t, pins, "a new revision goes to the hosts")
	assert.Equal(t, int64(2), (*pins)[0].Revision)

	next := candidate
	next.Version = "1.63.0"
	updateID, err := UpdateACPAgent(f.ctx, f.user.ID, host.ID, next)
	require.NoError(t, err)
	jobs = offerACPChecks(f.ctx, host, 1)
	require.Len(t, jobs, 1)
	assert.Equal(t, int64(3), jobs[0].Pin.Revision)
	assert.Equal(t, []string{"configure"}, jobs[0].Pin.SignIn, "an update keeps the sign-in")
	require.NoError(t, TryAgainACPAgent(f.ctx, "goose")) // revision 3 now: the update's base is gone
	row := unittest.AssertExistsAndLoadBean(t, &anorak_model.ACPAgent{AgentID: "goose"})
	saved, err := savePin(f.ctx, row.ID, 2, jobs[0].Pin)
	require.NoError(t, err)
	assert.False(t, saved, "a change fenced on an older revision saves nothing")
	require.NoError(t, ApplyACPCheck(f.ctx, host, updateID, &agent.ACPCheckResult{ClaimGen: jobs[0].ClaimGen, Version: "1.63.0"}))
	e, _ = agent.EngineByName("goose")
	assert.Equal(t, "1.62.0", e.ACP.Pinned, "a stale update applies nothing")

	updateID, err = UpdateACPAgent(f.ctx, f.user.ID, host.ID, next)
	require.NoError(t, err)
	jobs = offerACPChecks(f.ctx, host, 1)
	require.NoError(t, ApplyACPCheck(f.ctx, host, updateID, &agent.ACPCheckResult{ClaimGen: jobs[0].ClaimGen, Version: "1.63.0"}))
	e, _ = agent.EngineByName("goose")
	assert.Equal(t, "1.63.0", e.ACP.Pinned)

	require.NoError(t, RemoveACPAgent(f.ctx, "goose"))
	_, has = agent.EngineByName("goose")
	assert.False(t, has)
	pins = acpAgentsFor(f.ctx, host, "x")
	require.NotNil(t, pins)
	assert.Empty(t, *pins, "an empty list takes them away")
	require.ErrorIs(t, RemoveACPAgent(f.ctx, "goose"), errACPAgentGone)
	_, err = parseACPList([]byte(`{}`))
	require.Error(t, err, "an empty answer doesn't replace the last good list")
	_, err = parseACPList([]byte(`{"version":"1.0.0","agents":[{"id":"Bad Id","name":"x"}]}`))
	require.Error(t, err, "nor one with no agent Anorak reads")
}

func TestACPCheckResultClean(t *testing.T) {
	r := agent.ACPCheckResult{Problem: "boom"}.Clean()
	assert.Equal(t, agent.ACPCheckFailed, r.Problem)
	r = agent.ACPCheckResult{Platform: "plan9", Version: "1.0\x00", Modes: []string{"a", "a", ""}}.Clean()
	assert.Empty(t, r.Platform)
	assert.Empty(t, r.Version)
	assert.Equal(t, []string{"a"}, r.Modes)
}
