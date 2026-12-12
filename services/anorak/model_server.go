// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	"gitea.dev/modules/secret"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	"gitea.dev/services/cron"
	websocket_service "gitea.dev/services/websocket"

	"xorm.io/builder"
)

// Model servers of docs/anorak/agents.md ("Model servers"): a person's own on each of their agent hosts, checked from
// the host, with connection rows that make an engine Connected through them
//.

const (
	modelCheckPickup    = time.Minute
	modelCheckClaimList = 30 * time.Second
	modelCheckClaimFull = 150 * time.Second // a kind's request may wait 90 s for a model to load
	modelCheckEvery     = 4 * time.Minute   // the cron's list checks
	modelCheckOnOpen    = time.Minute       // opening Settings checks servers whose last check is older
	maxModelServerName  = 64
	problemCheckFailed  = "check_failed" // the host couldn't run it
)

var (
	errModelCheckFenced   = agentErr(http.StatusConflict, "fenced", "the model server check isn't this host's claim any more")
	errModelServerChanged = agentErr(http.StatusConflict, "changed", "the server changed meanwhile: check again")
	errModelServerHost    = agentErr(http.StatusConflict, "host", "this agent host can't check model servers: it's offline, or needs an update")
	errModelServerURL     = agentErr(http.StatusUnprocessableEntity, "url", "use an address that starts with http:// or https://")
	errModelServerName    = agentErr(http.StatusUnprocessableEntity, "name", "a name is at most 64 printable characters")
	errModelServerTaken   = agentErr(http.StatusConflict, "name_taken", "you already have a model server with this name on this host")
	errModelServerMany    = agentErr(http.StatusConflict, "too_many", "you have as many model servers on this host as it takes")
	errModelServerGone    = agentErr(http.StatusNotFound, "not_found", "no such model server")
	errModelServerKey     = agentErr(http.StatusConflict, "key", "the key can't be read; type it again")
	errModelServerOne     = agentErr(http.StatusConflict, "one", "this host has a model server for everyone already")
)

// runsModelServerChecks is a host that takes checks now.
func runsModelServerChecks(host *anorak_model.AgentRunner) bool {
	return host.Active() && slices.Contains(host.Capabilities.Extensions, agent.ExtensionModelServers)
}

func encryptKey(key string) (string, error) {
	if key == "" {
		return "", nil
	}
	return secret.EncryptSecret(setting.SecretKey, key)
}

func decryptKey(enc string) (string, error) {
	if enc == "" {
		return "", nil
	}
	key, err := secret.DecryptSecret(setting.SecretKey, enc)
	if err != nil {
		return "", errModelServerKey
	}
	return key, nil
}

// queueModelServerCheck queues c for its host to pick up within modelCheckPickup.
func queueModelServerCheck(ctx context.Context, c *anorak_model.ModelServerCheck) error {
	c.State, c.ExpiresUnix = anorak_model.ModelCheckQueued, timeutil.TimeStamp(time.Now().Add(modelCheckPickup).Unix())
	return db.Insert(ctx, c)
}

// queueServerCheck queues a list check of a saved server, unless one is queued or running already.
func queueServerCheck(ctx context.Context, s *anorak_model.ModelServer) error {
	pending, err := db.Exist[anorak_model.ModelServerCheck](ctx, builder.Eq{"server_id": s.ID, "form": false}.
		And(builder.In("state", anorak_model.ModelCheckQueued, anorak_model.ModelCheckClaimed)).And(builder.Gte{"expires_unix": timeutil.TimeStampNow()}))
	if err != nil || pending {
		return err
	}
	return queueModelServerCheck(ctx, &anorak_model.ModelServerCheck{
		ServerID: s.ID, Revision: s.Revision, RunnerID: s.RunnerID, Person: s.OwnerID, URL: s.URL, KeyEnc: s.KeyEnc,
	})
}

// queueStaleChecks queues a list check of each server among cond whose last check is older than age, on a host that
// takes checks and is online.
func queueStaleChecks(ctx context.Context, cond builder.Cond, age time.Duration) error {
	var servers []*anorak_model.ModelServer
	if err := db.GetEngine(ctx).Where(cond.And(builder.Lt{"checked_unix": time.Now().Add(-age).Unix()})).Find(&servers); err != nil {
		return err
	}
	hosts := map[int64]*anorak_model.AgentRunner{}
	for _, s := range servers {
		host, ok := hosts[s.RunnerID]
		if !ok {
			h, has, err := db.GetByID[anorak_model.AgentRunner](ctx, s.RunnerID)
			if err != nil {
				return err
			}
			if !has {
				h = nil
			}
			host, hosts[s.RunnerID] = h, h
		}
		if host == nil || !runsModelServerChecks(host) || !AgentHostOnline(host) {
			continue
		}
		if err := queueServerCheck(ctx, s); err != nil {
			return err
		}
	}
	return nil
}

var registerCheckModelServersTask = func() error {
	return cron.RegisterTask("anorak_check_model_servers", &cron.BaseConfig{Enabled: true, RunAtStart: true, Schedule: "@every 5m"},
		func(ctx context.Context, _ *user_model.User, _ *cron.BaseConfig) error {
			return queueStaleChecks(ctx, builder.NewCond(), modelCheckEvery)
		})
}

// QueueOwnModelServerChecks checks again the doer's servers whose last check is a minute old, as their Settings page
// opens.
func QueueOwnModelServerChecks(ctx context.Context, doer *user_model.User) error {
	return queueStaleChecks(ctx, builder.Eq{"owner_id": doer.ID}, modelCheckOnOpen)
}

// offerModelServerChecks claims up to room of the host's queued checks for it, oldest first.
func offerModelServerChecks(ctx context.Context, runner *anorak_model.AgentRunner, room int) []agent.ModelServerCheck {
	if room <= 0 || !runsModelServerChecks(runner) {
		return nil
	}
	var rows []*anorak_model.ModelServerCheck
	err := db.GetEngine(ctx).Where(builder.Eq{"runner_id": runner.ID, "state": anorak_model.ModelCheckQueued}.And(builder.Gte{"expires_unix": timeutil.TimeStampNow()})).
		OrderBy("id").Limit(min(room, agent.MaxModelChecks)).Find(&rows)
	var jobs []agent.ModelServerCheck
	for _, c := range rows {
		if err != nil {
			break
		}
		key, keyErr := decryptKey(c.KeyEnc)
		until := time.Now().Add(util.Iif(c.Full, modelCheckClaimFull, modelCheckClaimList))
		state := util.Iif(keyErr == nil, anorak_model.ModelCheckClaimed, anorak_model.ModelCheckDone) // a key that can't be read ends it
		var took bool
		took, err = affected(db.Exec(ctx, "UPDATE `anorak_model_server_check` SET state = ?, claim_gen = ?, expires_unix = ?, result = ? WHERE id = ? AND claim_gen = ? AND state = ?",
			state, c.ClaimGen+1, until.Unix(), util.Iif(keyErr == nil, "{}", `{"problem":"`+problemCheckFailed+`"}`), c.ID, c.ClaimGen, anorak_model.ModelCheckQueued))
		if err == nil && took && keyErr == nil {
			jobs = append(jobs, agent.ModelServerCheck{
				ID: c.ID, ClaimGen: c.ClaimGen + 1, ServerID: c.ServerID, Revision: c.Revision, Person: c.Person, URL: c.URL, Key: key, Full: c.Full, Model: c.Model, ExpiresAt: until,
			})
		}
	}
	if err != nil {
		log.Error("%s model server checks for host %d: %v", logPrefix, runner.ID, err)
	}
	return jobs
}

// cleanCheckResult keeps of a host's result only what Anorak shows: valid model IDs, known kinds and outcomes and a
// known problem.
func cleanCheckResult(res *agent.ModelServerCheckResult) agent.ModelServerCheckResult {
	out := agent.ModelServerCheckResult{Answered: res.Answered, Millis: max(res.Millis, 0)}
	var models []agent.ModelInfo
	for _, m := range res.Models {
		if m, ok := agent.SanitizeModel(agent.ModelInfo{ID: m.ID}); ok {
			models = append(models, m)
		}
	}
	out.Models = agent.CleanModels(models)
	if len(out.Models) > agent.MaxModelServerModels {
		out.Models = out.Models[:agent.MaxModelServerModels]
	}
	for _, k := range agent.ModelServerKinds {
		if v := res.Kinds[k]; slices.Contains([]string{agent.KindWorks, agent.KindKeyRefused, agent.KindMissing, agent.KindError}, v) {
			if out.Kinds == nil {
				out.Kinds = map[agent.ModelServerKind]string{}
			}
			out.Kinds[k] = v
		}
	}
	switch res.Problem {
	case "", agent.ProblemNoAnswer, agent.ProblemKeyRefused, agent.ProblemNotHTTP, agent.ProblemRedirect, agent.ProblemTLS, agent.ProblemBadAnswer, agent.ProblemBlockedAddress, problemCheckFailed:
		out.Problem = res.Problem
	default:
		out.Problem = problemCheckFailed
	}
	return out
}

// checkStatus is what a check's result says of its server.
func checkStatus(res *agent.ModelServerCheckResult) anorak_model.ModelServerStatus {
	switch {
	case res.Problem == "" && res.Answered:
		return anorak_model.ModelServerAnswers
	case res.Problem == agent.ProblemKeyRefused:
		return anorak_model.ModelServerKeyRefused
	case res.Problem == agent.ProblemNoAnswer, res.Problem == "":
		return anorak_model.ModelServerNoAnswer
	}
	return anorak_model.ModelServerError
}

// workingKinds are the kinds a full check found working.
func workingKinds(res *agent.ModelServerCheckResult) []agent.ModelServerKind {
	kinds := []agent.ModelServerKind{}
	for _, k := range agent.ModelServerKinds {
		if res.Kinds[k] == agent.KindWorks {
			kinds = append(kinds, k)
		}
	}
	return kinds
}

// withCheckResult sets what a done check found on s, keeping its models while it doesn't answer.
func withCheckResult(s *anorak_model.ModelServer, full bool, res *agent.ModelServerCheckResult) {
	now := timeutil.TimeStampNow()
	s.Status, s.Problem, s.CheckedUnix = checkStatus(res), res.Problem, now
	if s.Status == anorak_model.ModelServerAnswers {
		s.AnsweredUnix, s.Models = now, res.Models
		if full {
			s.Kinds = workingKinds(res)
		}
	}
}

// ApplyModelServerCheck takes a host's result of a check it claimed: dropped unless the claim is the latest, given
// back to the queue when the host was busy, else kept on the check and, for a saved server's own check, applied to
// the server while it is still at the check's revision and no newer check was applied to it.
func ApplyModelServerCheck(ctx context.Context, runner *anorak_model.AgentRunner, id int64, in *agent.ModelServerCheckResult) error {
	var server *anorak_model.ModelServer
	err := db.WithTx(ctx, func(ctx context.Context) error {
		c, has, err := db.Get[anorak_model.ModelServerCheck](ctx, builder.Eq{"id": id, "runner_id": runner.ID})
		if err != nil {
			return err
		}
		if !has || c.ClaimGen != in.ClaimGen || c.State != anorak_model.ModelCheckClaimed {
			return errModelCheckFenced
		}
		if in.Busy {
			_, err := db.GetEngine(ctx).ID(c.ID).Cols("state", "expires_unix").Update(&anorak_model.ModelServerCheck{
				State: anorak_model.ModelCheckQueued, ExpiresUnix: timeutil.TimeStamp(time.Now().Add(modelCheckPickup).Unix()),
			})
			return err
		}
		res := cleanCheckResult(in)
		if _, err := db.GetEngine(ctx).ID(c.ID).Cols("state", "result").Update(&anorak_model.ModelServerCheck{State: anorak_model.ModelCheckDone, Result: res}); err != nil {
			return err
		}
		if c.Form || c.ServerID == 0 {
			return nil
		}
		fence := builder.Eq{"id": c.ServerID, "runner_id": runner.ID, "revision": c.Revision}.And(builder.Lt{"applied_check_id": c.ID})
		s, has, err := db.Get[anorak_model.ModelServer](ctx, fence)
		if err != nil || !has {
			return err // deleted, edited or checked by a newer check since: the result stays on the check
		}
		withCheckResult(s, c.Full, &res)
		s.AppliedCheckID = c.ID
		n, err := db.GetEngine(ctx).Where(fence).Cols("status", "problem", "checked_unix", "answered_unix", "models", "kinds", "applied_check_id").Update(s)
		if err != nil || n == 0 {
			return err
		}
		server = s
		_, err = syncServerRows(ctx, s, runner)
		return err
	})
	if err == nil && server != nil {
		tellServerPeople(ctx, server, runner)
	}
	return err
}

// modelServerChanged tells the people's pages that their model servers changed.
func modelServerChanged(people ...int64) {
	for _, id := range people {
		if id == 0 {
			continue
		}
		ForgetAgentsPill(id)
		websocket_service.PublishAgentConnections(id)
	}
}

// hostPeople are the people the host maps, as hostLists counts them.
func hostPeople(ctx context.Context, host *anorak_model.AgentRunner) ([]int64, error) {
	var ids []int64
	if err := db.GetEngine(ctx).Table(new(anorak_model.AgentHostUser)).Where(builder.Eq{"host_id": host.ID}).Cols("user_id").Find(&ids); err != nil {
		return nil, err
	}
	instance, err := anorak_model.GetAgentInstance(ctx)
	if err != nil {
		return nil, err
	}
	if only, ok := hostOnlyMaps(host, instance); ok {
		ids = slices.DeleteFunc(ids, func(id int64) bool { return id != only })
	}
	return ids, nil
}

// syncServerRows keeps the server's connection rows, for the admin's server those of the host's people who left it on,
// and returns the people whose rows changed.
func syncServerRows(ctx context.Context, s *anorak_model.ModelServer, host *anorak_model.AgentRunner) ([]int64, error) {
	var people []int64
	if s.OwnerID == 0 {
		var err error
		if people, err = hostPeople(ctx, host); err != nil {
			return nil, err
		}
	}
	return anorak_model.SyncModelServerConnections(ctx, s, host, people)
}

// tellServerPeople tells everyone whose page shows the server that it changed: its owner, or the host's people.
func tellServerPeople(ctx context.Context, s *anorak_model.ModelServer, host *anorak_model.AgentRunner) {
	if s.OwnerID != 0 {
		modelServerChanged(s.OwnerID)
		return
	}
	people, err := hostPeople(ctx, host)
	if err != nil {
		log.Error("%s people of host %d: %v", logPrefix, host.ID, err)
		return
	}
	modelServerChanged(people...)
}

// syncHostModelServers keeps the connection rows of the host's servers after its engines changed.
func syncHostModelServers(ctx context.Context, host *anorak_model.AgentRunner) error {
	var servers []*anorak_model.ModelServer
	if err := db.GetEngine(ctx).Where(builder.Eq{"runner_id": host.ID}).Find(&servers); err != nil {
		return err
	}
	for _, s := range servers {
		changed, err := syncServerRows(ctx, s, host)
		if err != nil {
			return err
		}
		modelServerChanged(changed...)
	}
	return nil
}

// syncHostAdminServer keeps the admin's server's connection rows after the people the host maps changed, and returns
// the people whose rows changed, to tell once the write is done.
func syncHostAdminServer(ctx context.Context, host *anorak_model.AgentRunner) ([]int64, error) {
	s, has, err := db.Get[anorak_model.ModelServer](ctx, builder.Eq{"runner_id": host.ID, "owner_id": 0})
	if err != nil || !has {
		return nil, err
	}
	return syncServerRows(ctx, s, host)
}

// ownServerHost is a host of the doer's that takes model server checks, for their form.
func ownServerHost(ctx context.Context, doer *user_model.User, hostID int64) (*anorak_model.AgentRunner, error) {
	hosts, err := signInHosts(ctx, doer)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(hosts, func(h *anorak_model.AgentRunner) bool { return h.ID == hostID })
	if i < 0 || !runsModelServerChecks(hosts[i]) {
		return nil, errModelServerHost
	}
	return hosts[i], nil
}

// adminServerHost refuses a host that can't have a model server for everyone: a person's own, or one that takes no
// checks now.
func adminServerHost(host *anorak_model.AgentRunner) error {
	if IsPersonHost(host) || !runsModelServerChecks(host) {
		return errModelServerHost
	}
	return nil
}

// serverScope is where a form's server lives: a person's own on one of their hosts, or for owner 0 the host admin's,
// which the host's own account checks.
type serverScope struct {
	host  *anorak_model.AgentRunner
	owner int64
}

// server is the scope's server of that ID.
func (sc serverScope) server(ctx context.Context, id int64) (*anorak_model.ModelServer, error) {
	s, has, err := db.Get[anorak_model.ModelServer](ctx, builder.Eq{"id": id, "owner_id": sc.owner, "runner_id": sc.host.ID})
	if err != nil {
		return nil, err
	}
	if !has {
		return nil, errModelServerGone
	}
	return s, nil
}

// ModelServerForm is what the Add and Edit form sends: an empty Key keeps an edited server's.
type ModelServerForm struct {
	Host    int64
	ID      int64 // 0 for a new server
	Name    string
	URL     string
	Key     string
	Engines []string
	Check   int64 // the form's check whose result the save takes
}

// formKey is the key a form's check and save use: the typed one, else the edited server's.
func formKey(f *ModelServerForm, s *anorak_model.ModelServer) (string, error) {
	if f.Key != "" {
		return f.Key, nil
	}
	return decryptKey(s.KeyEnc)
}

// CheckModelServerForm queues a full check of the form's address and key, run on the host as the doer.
func CheckModelServerForm(ctx context.Context, doer *user_model.User, f *ModelServerForm) (int64, error) {
	host, err := ownServerHost(ctx, doer, f.Host)
	if err != nil {
		return 0, err
	}
	return checkServerForm(ctx, doer, serverScope{host, doer.ID}, f)
}

// CheckAdminModelServerForm queues a full check of the host admin's form, run on the host as its own account.
func CheckAdminModelServerForm(ctx context.Context, doer *user_model.User, host *anorak_model.AgentRunner, f *ModelServerForm) (int64, error) {
	if err := adminServerHost(host); err != nil {
		return 0, err
	}
	return checkServerForm(ctx, doer, serverScope{host, 0}, f)
}

func checkServerForm(ctx context.Context, doer *user_model.User, sc serverScope, f *ModelServerForm) (int64, error) {
	host := sc.host
	if !AgentHostOnline(host) {
		return 0, errModelServerHost
	}
	clean, err := agent.CleanServerURL(f.URL)
	if err != nil {
		return 0, errModelServerURL
	}
	s := &anorak_model.ModelServer{}
	if f.ID != 0 {
		if s, err = sc.server(ctx, f.ID); err != nil {
			return 0, err
		}
	}
	key, err := formKey(f, s)
	if err != nil {
		return 0, err
	}
	enc, err := encryptKey(key)
	if err != nil {
		return 0, err
	}
	c := &anorak_model.ModelServerCheck{
		ServerID: s.ID, Revision: s.Revision, RunnerID: host.ID, Person: sc.owner, URL: clean, KeyEnc: enc, Full: true, Form: true, RequestedBy: doer.ID,
	}
	if err := queueModelServerCheck(ctx, c); err != nil {
		return 0, err
	}
	return c.ID, nil
}

// ModelServerCheckView is a form's check as its page polls it.
type ModelServerCheckView struct {
	State  anorak_model.ModelServerCheckState `json:"state"`
	Lapsed bool                               `json:"lapsed"` // the host didn't pick it up, or didn't finish it, in time
	Result *agent.ModelServerCheckResult      `json:"result"`
	Kinds  []agent.ModelServerKind            `json:"kinds"` // those that worked
}

// ModelServerFormCheck is the doer's form check.
func ModelServerFormCheck(ctx context.Context, doer *user_model.User, id int64) (*ModelServerCheckView, error) {
	c, has, err := db.Get[anorak_model.ModelServerCheck](ctx, builder.Eq{"id": id, "requested_by": doer.ID, "form": true})
	if err != nil {
		return nil, err
	}
	if !has {
		return nil, errModelServerGone
	}
	v := &ModelServerCheckView{State: c.State, Kinds: []agent.ModelServerKind{}}
	if c.State == anorak_model.ModelCheckDone {
		v.Result, v.Kinds = &c.Result, workingKinds(&c.Result)
	} else {
		v.Lapsed = c.ExpiresUnix < timeutil.TimeStampNow()
	}
	return v, nil
}

// cleanServerName is the name a form gives, else the address's host.
func cleanServerName(name, clean string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		u, _ := url.Parse(clean)
		name = u.Hostname()
	}
	if utf8.RuneCountInString(name) > maxModelServerName || !utf8.ValidString(name) || strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return "", errModelServerName
	}
	return name, nil
}

// SaveModelServer adds or edits the doer's own server from the form. A new address or key takes the form's check,
// which must have ended for this person, host, address and key, and for an edit the server as it was then.
func SaveModelServer(ctx context.Context, doer *user_model.User, f *ModelServerForm) (*anorak_model.ModelServer, error) {
	host, err := ownServerHost(ctx, doer, f.Host)
	if err != nil {
		return nil, err
	}
	s, err := saveServer(ctx, doer, serverScope{host, doer.ID}, f)
	if err != nil {
		return nil, err
	}
	modelServerChanged(doer.ID)
	return s, nil
}

// SaveAdminModelServer adds or edits the host admin's server for everyone on the host, as SaveModelServer does.
func SaveAdminModelServer(ctx context.Context, doer *user_model.User, host *anorak_model.AgentRunner, f *ModelServerForm) (*anorak_model.ModelServer, error) {
	if err := adminServerHost(host); err != nil {
		return nil, err
	}
	s, err := saveServer(ctx, doer, serverScope{host, 0}, f)
	if err != nil {
		return nil, err
	}
	tellServerPeople(ctx, s, host)
	return s, nil
}

func saveServer(ctx context.Context, doer *user_model.User, sc serverScope, f *ModelServerForm) (*anorak_model.ModelServer, error) {
	host := sc.host
	clean, err := agent.CleanServerURL(f.URL)
	if err != nil {
		return nil, errModelServerURL
	}
	name, err := cleanServerName(f.Name, clean)
	if err != nil {
		return nil, err
	}
	s := &anorak_model.ModelServer{RunnerID: host.ID, OwnerID: sc.owner}
	if f.ID != 0 {
		if s, err = sc.server(ctx, f.ID); err != nil {
			return nil, err
		}
	}
	key, err := formKey(f, s)
	if err != nil {
		return nil, err
	}
	oldKey, _ := decryptKey(s.KeyEnc) // one that can't be read differs from the typed one, which the form checked
	revision := s.Revision
	if f.ID == 0 || clean != s.URL || key != oldKey || f.Check != 0 {
		c, has, err := db.Get[anorak_model.ModelServerCheck](ctx, builder.Eq{"id": f.Check, "requested_by": doer.ID, "runner_id": host.ID, "person": sc.owner, "form": true, "state": anorak_model.ModelCheckDone})
		if err != nil {
			return nil, err
		}
		checkKey := ""
		if has {
			if checkKey, err = decryptKey(c.KeyEnc); err != nil {
				return nil, errModelServerChanged
			}
		}
		if !has || c.URL != clean || checkKey != key || c.ServerID != f.ID || c.Revision != revision {
			return nil, errModelServerChanged
		}
		res, now := &c.Result, timeutil.TimeStampNow()
		s.Status, s.Problem, s.CheckedUnix, s.Models, s.Kinds = checkStatus(res), res.Problem, now, res.Models, workingKinds(res)
		s.AnsweredUnix = util.Iif(s.Status == anorak_model.ModelServerAnswers, now, 0)
		s.AppliedCheckID = max(s.AppliedCheckID, c.ID)
		if s.KeyEnc, err = encryptKey(key); err != nil {
			return nil, err
		}
	}
	s.Name, s.LowerName, s.URL, s.Revision = name, strings.ToLower(name), clean, revision+1
	s.Engines = []string{}
	for _, e := range agent.Engines() {
		if slices.Contains(f.Engines, e.Name) && agent.ModelServerKindOf(e.Name) != "" {
			s.Engines = append(s.Engines, e.Name)
		}
	}
	lock := fmt.Sprintf("anorak_model_servers_%d_%d", host.ID, sc.owner) // so two saves never both pass the limits below
	err = globallock.LockAndDo(ctx, lock, func(ctx context.Context) error {
		return db.WithTx(ctx, func(ctx context.Context) error {
			taken, err := db.Exist[anorak_model.ModelServer](ctx, builder.Eq{"runner_id": host.ID, "owner_id": sc.owner, "lower_name": s.LowerName}.And(builder.Neq{"id": s.ID}))
			if err != nil {
				return err
			}
			if taken {
				return errModelServerTaken
			}
			if f.ID == 0 {
				n, err := db.GetEngine(ctx).Where(builder.Eq{"runner_id": host.ID, "owner_id": sc.owner}).Count(new(anorak_model.ModelServer))
				if err != nil {
					return err
				}
				if sc.owner == 0 && n > 0 {
					return errModelServerOne
				}
				if n >= anorak_model.MaxOwnModelServers {
					return errModelServerMany
				}
				if err := db.Insert(ctx, s); err != nil {
					return err
				}
			} else {
				n, err := db.GetEngine(ctx).Where(builder.Eq{"id": s.ID, "revision": revision}).AllCols().Update(s)
				if err != nil {
					return err
				}
				if n == 0 {
					return errModelServerChanged
				}
			}
			_, err = syncServerRows(ctx, s, host)
			return err
		})
	})
	if err != nil {
		return nil, err
	}
	return s, nil
}

// DeleteOwnModelServer deletes the doer's own server.
func DeleteOwnModelServer(ctx context.Context, doer *user_model.User, id int64) error {
	s, has, err := db.Get[anorak_model.ModelServer](ctx, builder.Eq{"id": id, "owner_id": doer.ID})
	if err != nil {
		return err
	}
	if !has {
		return errModelServerGone
	}
	if err := anorak_model.DeleteModelServer(ctx, s.ID); err != nil {
		return err
	}
	modelServerChanged(doer.ID)
	return nil
}

// DeleteAdminModelServer deletes the host admin's server for everyone on the host.
func DeleteAdminModelServer(ctx context.Context, host *anorak_model.AgentRunner) error {
	s, has, err := db.Get[anorak_model.ModelServer](ctx, builder.Eq{"runner_id": host.ID, "owner_id": 0})
	if err != nil {
		return err
	}
	if !has {
		return errModelServerGone
	}
	if err := anorak_model.DeleteModelServer(ctx, s.ID); err != nil {
		return err
	}
	tellServerPeople(ctx, s, host)
	return nil
}

// SetAdminModelServerOn turns the host admin's server on or off for the doer's own agents, on a host they may sign in
// on.
func SetAdminModelServerOn(ctx context.Context, doer *user_model.User, id int64, on bool) error {
	s, has, err := db.Get[anorak_model.ModelServer](ctx, builder.Eq{"id": id, "owner_id": 0})
	if err != nil {
		return err
	}
	if !has {
		return errModelServerGone
	}
	host, has, err := db.GetByID[anorak_model.AgentRunner](ctx, s.RunnerID)
	if err != nil {
		return err
	}
	if !has {
		return errModelServerGone
	}
	if ok, err := MaySignInOnHost(ctx, host, doer); err != nil || !ok {
		return cmp.Or[error](err, errModelServerGone)
	}
	err = db.WithTx(ctx, func(ctx context.Context) error {
		if err := anorak_model.SetModelServerOff(ctx, s, doer.ID, !on); err != nil {
			return err
		}
		_, err := syncServerRows(ctx, s, host)
		return err
	})
	if err != nil {
		return err
	}
	modelServerChanged(doer.ID)
	return nil
}

// QueueAdminModelServerCheck checks the host admin's server again as its host page opens, when its last check is a
// minute old.
func QueueAdminModelServerCheck(ctx context.Context, host *anorak_model.AgentRunner) error {
	return queueStaleChecks(ctx, builder.Eq{"runner_id": host.ID, "owner_id": 0}, modelCheckOnOpen)
}

// AdminModelServerCard is the host's card of its model server for everyone, as its host page shows it to whoever
// manages the host, with how many of its people left it on; none for a host that can't have one, or retires.
func AdminModelServerCard(ctx context.Context, host *anorak_model.AgentRunner) (card *HostConnections, ok bool, err error) {
	s, has, err := db.Get[anorak_model.ModelServer](ctx, builder.Eq{"runner_id": host.ID, "owner_id": 0})
	if err != nil || IsPersonHost(host) || !host.Active() || !has && !slices.Contains(host.Capabilities.Extensions, agent.ExtensionModelServers) {
		return nil, false, err
	}
	hc := &HostConnections{
		ID: host.ID, Name: host.Name, Builtin: host.Builtin, Online: AgentHostOnline(host) && runsModelServerChecks(host), Engines: []EngineConnection{},
		ServerEngines: serverEnginesOf(host), ModelServers: []ModelServerRow{},
	}
	if has {
		people, err := hostPeople(ctx, host)
		if err != nil {
			return nil, false, err
		}
		off, err := anorak_model.ModelServerOffFor(ctx, s.ID)
		if err != nil {
			return nil, false, err
		}
		row := serverRow(s, hc.ServerEngines, true)
		row.People = len(people)
		for _, id := range people {
			if !slices.Contains(off, id) {
				row.UsedBy++
			}
		}
		hc.ModelServers = append(hc.ModelServers, row)
	}
	return hc, true, nil
}

// hostModelServers are the model servers the person's agents may run on on the host, by name: their own, then the
// admin's while they leave it on.
func hostModelServers(ctx context.Context, host *anorak_model.AgentRunner, personID int64) ([]*anorak_model.ModelServer, error) {
	if !runsModelServerChecks(host) {
		return nil, nil
	}
	off := builder.Select("server_id").From("anorak_model_server_off").Where(builder.Eq{"user_id": personID})
	var servers []*anorak_model.ModelServer
	if err := db.GetEngine(ctx).Where(builder.Eq{"runner_id": host.ID}.And(builder.Or(
		builder.Eq{"owner_id": personID}, builder.Eq{"owner_id": 0}.And(builder.NotIn("id", off)),
	))).OrderBy("lower_name").Find(&servers); err != nil {
		return nil, err
	}
	slices.SortStableFunc(servers, func(a, b *anorak_model.ModelServer) int {
		return cmp.Compare(util.Iif(a.OwnerID == 0, 1, 0), util.Iif(b.OwnerID == 0, 1, 0))
	})
	return servers, nil
}

func serverSource(s *anorak_model.ModelServer) string {
	return util.Iif(s.OwnerID == 0, agent.ServerAdmin, agent.ServerOwn)
}

// serverRunning finds the server among servers that m names and the host runs m's engine on.
func serverRunning(host *anorak_model.AgentRunner, servers []*anorak_model.ModelServer, m agent.AIModel) *anorak_model.ModelServer {
	if m.Server == "" || !host.Capabilities.RunsModelServers(m.Engine) || host.Capabilities.Problem(m.Engine) != "" {
		return nil
	}
	i := slices.IndexFunc(servers, func(s *anorak_model.ModelServer) bool {
		return strings.EqualFold(s.Name, m.Server) && serverSource(s) == m.ServerSource && s.Uses(m.Engine)
	})
	if i < 0 {
		return nil
	}
	return servers[i]
}

// resolveServer is the model server m names among the person's on the host, nil when it isn't set up there for m's
// engine: never one of the other source, so the person's own "gpu" and the admin's never swap.
func resolveServer(ctx context.Context, host *anorak_model.AgentRunner, personID int64, m agent.AIModel) (*anorak_model.ModelServer, error) {
	servers, err := hostModelServers(ctx, host, personID)
	if err != nil {
		return nil, err
	}
	return serverRunning(host, servers, m), nil
}

// serverGroups are the models of the servers among servers that the host runs engine on, a group each.
func serverGroups(host *anorak_model.AgentRunner, servers []*anorak_model.ModelServer, engine string) []ModelGroup {
	groups := []ModelGroup{}
	for _, s := range servers {
		if serverRunning(host, []*anorak_model.ModelServer{s}, agent.AIModel{Engine: engine, Server: s.Name, ServerSource: serverSource(s)}) == nil {
			continue
		}
		g := ModelGroup{Server: s.Name, Source: serverSource(s), Answers: s.Status == anorak_model.ModelServerAnswers, Checked: s.CheckedUnix, Models: []ModelChoice{}}
		for _, m := range s.Models {
			g.Models = append(g.Models, ModelChoice{ID: m.ID, Name: cmp.Or(m.Name, m.ID), Efforts: []string{}})
		}
		groups = append(groups, g)
	}
	return groups
}
