// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package upgrade

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"

	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"
	"gitea.dev/modules/system"
)

// KeptResults are the upgrades that ended in the last 7 days: status/result holds only the last one, and each site
// admin sees each once (rule 9), also one who was away while two ran.
type KeptResults struct {
	Results []Result `json:"results"`
}

func (*KeptResults) Name() string { return "anorak-upgrade-results" }

const (
	keepResults = 7 * 24 * time.Hour
	maxKept     = 20
)

var keepMu sync.Mutex

// Keep adds an ended result, once; a later read of the same upgrade, such as a boot run's "interrupted", replaces it.
func Keep(ctx context.Context, r *Result) error {
	if !r.Ended() || time.Since(time.Unix(r.Finished, 0)) > keepResults {
		return nil
	}
	keepMu.Lock()
	defer keepMu.Unlock()
	kept := new(KeptResults)
	if err := system.AppState.Get(ctx, kept); err != nil {
		return fmt.Errorf("read the kept results: %w", err)
	}
	if i := slices.IndexFunc(kept.Results, func(k Result) bool { return k.ID == r.ID }); i >= 0 {
		if kept.Results[i] == *r {
			return nil
		}
		kept.Results[i] = *r
	} else {
		kept.Results = append(kept.Results, *r)
	}
	kept.Results = slices.DeleteFunc(kept.Results, func(k Result) bool { return time.Since(time.Unix(k.Finished, 0)) > keepResults })
	slices.SortFunc(kept.Results, func(a, b Result) int { return cmp.Compare(a.ID, b.ID) })
	kept.Results = kept.Results[max(0, len(kept.Results)-maxKept):]
	if err := system.AppState.Set(ctx, kept); err != nil {
		return fmt.Errorf("keep a result: %w", err)
	}
	return nil
}

// Unseen are the kept results this site admin hasn't been shown, oldest first.
func Unseen(ctx context.Context, doer *user_model.User) ([]Result, error) {
	if doer == nil || !doer.IsAdmin {
		return nil, nil
	}
	kept := new(KeptResults)
	if err := system.AppState.Get(ctx, kept); err != nil {
		return nil, fmt.Errorf("read the kept results: %w", err)
	}
	if len(kept.Results) == 0 {
		return nil, nil
	}
	seen, err := user_model.GetUserSetting(ctx, doer.ID, user_model.SettingsKeyUpgradeSeen)
	if err != nil {
		return nil, fmt.Errorf("read %s of %-v: %w", user_model.SettingsKeyUpgradeSeen, doer, err)
	}
	last, _ := strconv.ParseInt(seen, 10, 64)
	return slices.DeleteFunc(kept.Results, func(k Result) bool {
		return k.ID <= last || time.Since(time.Unix(k.Finished, 0)) > keepResults
	}), nil
}

var seenMu sync.Mutex

// MarkSeen records that doer was shown the results up to id; it only moves forward.
func MarkSeen(ctx context.Context, doer *user_model.User, id int64) {
	seenMu.Lock()
	defer seenMu.Unlock()
	seen, err := user_model.GetUserSetting(ctx, doer.ID, user_model.SettingsKeyUpgradeSeen)
	if err == nil {
		if last, _ := strconv.ParseInt(seen, 10, 64); last >= id {
			return
		}
		err = user_model.SetUserSetting(ctx, doer.ID, user_model.SettingsKeyUpgradeSeen, strconv.FormatInt(id, 10))
	}
	if err != nil {
		log.Error("upgrade: mark result %d seen for %-v: %v", id, doer, err)
	}
}
