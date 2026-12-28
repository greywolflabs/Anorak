// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package upgrade

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"slices"
	"sync"
	"time"

	audit_model "gitea.dev/models/audit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/system"
	"gitea.dev/modules/updatechecker"
	"gitea.dev/services/audit"
)

// AskState is the last upgrade an admin asked for, kept so the restarted server knows which result and refusal are
// its own: they come after the baseline the status folder had when it asked.
type AskState struct {
	Version       string `json:"version"`
	From          string `json:"from"`
	At            int64  `json:"at"`
	UserID        int64  `json:"user_id"`
	BaseResultID  int64  `json:"base_result_id"`
	BaseRefused   string `json:"base_refused"` // status/refused's last line before it
	AllowedNewest string `json:"allowed_newest"`
	Withdrawn     bool   `json:"withdrawn"`
}

func (*AskState) Name() string { return "anorak-upgrade-ask" }

// The states of an ask, as the progress page shows them.
const (
	StateNone      = "none"
	StateWaiting   = "waiting" // asked, the helper hasn't started
	StateStuck     = "stuck"   // asked over a minute ago and the helper hasn't started
	StateRunning   = "running"
	StateRefused   = "refused"
	StateEnded     = "ended"
	StateWithdrawn = "withdrawn"
)

// stuckAfter is how long a request may wait for the helper, which starts within seconds, before the page says so.
var stuckAfter = 60 * time.Second

// Progress is where the last ask is.
type Progress struct {
	State   string
	Ask     *AskState
	Steps   []string
	Result  *Result
	Refusal *Refusal
}

// Underway reports an ask the server still runs for: the line stays until Anorak stops.
func (p *Progress) Underway() bool {
	switch p.State {
	case StateWaiting, StateStuck:
		return true
	case StateRunning:
		return !slices.Contains(p.Steps, "stopping")
	}
	return false
}

var (
	ErrNoButton   = errors.New("this server can't be upgraded from here")
	ErrNotOffered = errors.New("that isn't the release offered")
	ErrUnderway   = errors.New("an upgrade is already under way")
	ErrTaken      = errors.New("the upgrade helper has taken the request")

	askMu sync.Mutex
)

func loadAsk(ctx context.Context) *AskState {
	ask := new(AskState)
	if err := system.AppState.Get(ctx, ask); err != nil {
		log.Error("upgrade: read the ask: %v", err)
		return nil
	}
	if ask.Version == "" {
		return nil
	}
	return ask
}

// Current reads where the last ask is now.
func Current(ctx context.Context) *Progress {
	ask := loadAsk(ctx)
	if ask == nil {
		return &Progress{State: StateNone}
	}
	p := progressOf(ask, ReadStatus(), time.Now())
	if p.State == StateRefused && p.Refusal.Reason == "not-newest" && p.Refusal.Newest != ask.AllowedNewest &&
		updatechecker.IsReleaseVersion(p.Refusal.Newest) && updatechecker.Newer(p.Refusal.Newest, setting.AppVer) {
		askMu.Lock()
		if kept := loadAsk(ctx); kept != nil && *kept == *ask { // not replaced by a new ask meanwhile
			kept.AllowedNewest = p.Refusal.Newest
			if err := system.AppState.Set(ctx, kept); err != nil {
				log.Error("upgrade: keep the newest the helper named: %v", err)
			}
			p.Ask = kept
		}
		askMu.Unlock()
	}
	return p
}

func progressOf(ask *AskState, st *Status, now time.Time) *Progress {
	p := &Progress{Ask: ask}
	if r := st.Result; r != nil && r.ID > ask.BaseResultID && r.Version == ask.Version {
		p.Result, p.Steps = r, st.StepsOf(r.ID)
		if r.Ended() {
			p.State = StateEnded
		} else {
			p.State = StateRunning
		}
		return p
	}
	if r := refusalOf(ask, st.Refused); r != nil {
		p.State, p.Refusal = StateRefused, r
		return p
	}
	switch {
	case ask.Withdrawn:
		p.State = StateWithdrawn
	case now.Sub(time.Unix(ask.At, 0)) >= stuckAfter:
		p.State = StateStuck
	default:
		p.State = StateWaiting
	}
	return p
}

// refusalOf is the ask's refusal: a line after the baseline that names its version or none.
func refusalOf(ask *AskState, refused []Refusal) *Refusal {
	after := slices.IndexFunc(refused, func(r Refusal) bool { return r.At >= ask.At }) // the baseline rotated out
	for i := len(refused) - 1; ask.BaseRefused != "" && i >= 0; i-- {
		if refused[i].line == ask.BaseRefused {
			after = i + 1
			break
		}
	}
	if after < 0 {
		return nil
	}
	for i := len(refused) - 1; i >= after; i-- {
		if r := refused[i]; r.Version == ask.Version || r.Version == "" {
			return &r
		}
	}
	return nil
}

func requestName(version string) string { return "upgrade-v" + version }

func requestThere(version string) bool {
	root, err := openRequests()
	if err != nil {
		return false
	}
	defer root.Close()
	_, err = root.Lstat(requestName(version))
	return err == nil
}

// Allowed reports a version an admin may be asked about: the offer, or the newest release the helper named when it
// refused the last ask as not the newest.
func Allowed(ctx context.Context, offer *updatechecker.Release, version string) bool {
	if !updatechecker.IsReleaseVersion(version) || !updatechecker.Newer(version, setting.AppVer) {
		return false
	}
	if offer != nil && offer.Version == version {
		return true
	}
	ask := loadAsk(ctx)
	return ask != nil && ask.AllowedNewest == version
}

// Ask writes the request for version, the one shown to doer (rule 6): first the ask with its baseline, then the
// request, so whatever the helper does with it is told apart from what came before.
func Ask(ctx context.Context, doer *user_model.User, offer *updatechecker.Release, version string) error {
	askMu.Lock()
	defer askMu.Unlock()
	if !ButtonWorks() {
		return ErrNoButton
	}
	if !Allowed(ctx, offer, version) {
		return ErrNotOffered
	}
	st := ReadStatus()
	if last := loadAsk(ctx); last != nil {
		p := progressOf(last, st, time.Now())
		if p.Underway() || requestThere(last.Version) {
			return ErrUnderway
		}
		if p.State == StateEnded { // before the watcher may have kept it, as the helper overwrites it
			if err := Keep(ctx, p.Result); err != nil {
				return err
			}
		}
	}
	ask := &AskState{Version: version, From: setting.AppVer, At: time.Now().Unix(), UserID: doer.ID}
	if st.Result != nil {
		ask.BaseResultID = st.Result.ID
	}
	if n := len(st.Refused); n > 0 {
		ask.BaseRefused = st.Refused[n-1].line
	}
	if err := system.AppState.Set(ctx, ask); err != nil {
		return err
	}
	root, err := openRequests()
	if err == nil {
		var f *os.File
		if f, err = root.OpenFile(requestName(version), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); err == nil {
			err = f.Close()
		} else if errors.Is(err, fs.ErrExist) {
			err = nil
		}
		_ = root.Close()
	}
	if err != nil {
		if clearErr := system.AppState.Set(ctx, &AskState{}); clearErr != nil {
			log.Error("upgrade: forget the ask whose request failed: %v", clearErr)
		}
		return err
	}
	audit.RecordAs(ctx, doer, audit_model.SystemAnorakUpgradeAsk, nil, "version", version)
	startWatch()
	return nil
}

// Withdraw takes the request back while the helper hasn't: only when removing it here wins, as the helper acts on a
// request only after its own removal of it succeeds.
func Withdraw(ctx context.Context) error {
	askMu.Lock()
	defer askMu.Unlock()
	ask := loadAsk(ctx)
	if ask == nil || ask.Withdrawn {
		return nil
	}
	root, err := openRequests()
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.Remove(requestName(ask.Version)); errors.Is(err, fs.ErrNotExist) {
		return ErrTaken
	} else if err != nil {
		return err
	}
	ask.Withdrawn = true
	return system.AppState.Set(ctx, ask)
}
