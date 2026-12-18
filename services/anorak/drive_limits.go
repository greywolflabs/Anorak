// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"math"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	system_model "gitea.dev/models/system"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/setting/config"
	"gitea.dev/modules/util"
)

// DriveSizeError is a limit typed in a form that isn't one: Field is "file", "space" or "personal".
type DriveSizeError struct {
	Field, Value string
}

func (e *DriveSizeError) Error() string {
	return "not a Drive limit: " + strconv.Quote(e.Value)
}

func (e *DriveSizeError) Unwrap() error { return util.ErrInvalidArgument }

// parseDriveSize reads a limit typed in a form: "" for none (the next level's), -1 for no limit (space only), else a
// size such as 2 GiB.
func parseDriveSize(field, s string) (int64, error) {
	s = strings.TrimSpace(s)
	switch {
	case s == "":
		return 0, nil
	case s == "-1" && field != "file":
		return -1, nil
	}
	n, err := util.ParseByteSize(s)
	if err != nil || n == 0 || n >= math.MaxInt64 { // stageDocBlob reads one byte past the limit
		return 0, &DriveSizeError{Field: field, Value: s}
	}
	return int64(n), nil
}

// formatDriveSize writes a limit as parseDriveSize reads it back exactly: whole GiB, MiB or KiB, else bytes.
func formatDriveSize(n int64) string {
	switch n {
	case 0:
		return ""
	case -1:
		return "-1"
	}
	for _, u := range []struct {
		size int64
		name string
	}{{1024 * 1024 * 1024, "GiB"}, {1024 * 1024, "MiB"}, {1024, "KiB"}} {
		if n%u.size == 0 {
			return strconv.FormatInt(n/u.size, 10) + " " + u.name
		}
	}
	return strconv.FormatInt(n, 10)
}

// DriveLimitFields is a limits form: what is saved ("" for nothing) and what applies without it. Err names the field a
// refused save marked, whose typed values the form then shows.
type DriveLimitFields struct {
	File, Space                 string
	FileFallback, SpaceFallback string
	Err                         string
}

// Typed shows what a refused save had typed, marking the field that wasn't a size.
func (f *DriveLimitFields) Typed(file, space string, bad *DriveSizeError) {
	f.File, f.Space, f.Err = file, space, bad.Field
}

// DriveOverrideFields is the form of a Drive's override, for site admins.
func DriveOverrideFields(ctx context.Context, d Drive) (DriveLimitFields, error) {
	site := siteDriveLimits(ctx, d, docs.KindDoc)
	repoID, userID := driveLimitIDs(d)
	o, err := anorak_model.GetDriveLimit(ctx, repoID, userID)
	if err != nil {
		return DriveLimitFields{}, err
	}
	return DriveLimitFields{
		File: formatDriveSize(o.MaxFileSize), Space: formatDriveSize(o.MaxDriveSize),
		FileFallback: formatDriveSize(site.File), SpaceFallback: formatDriveSize(site.Space),
	}, nil
}

// SetDriveOverride saves a site admin's override of a Drive's limits from its form; empty fields take the site's.
func SetDriveOverride(ctx context.Context, d Drive, file, space string, doer *user_model.User) error {
	f, err := parseDriveSize("file", file)
	if err != nil {
		return err
	}
	s, err := parseDriveSize("space", space)
	if err != nil {
		return err
	}
	repoID, userID := driveLimitIDs(d)
	return anorak_model.SetDriveLimit(ctx, repoID, userID, f, s, doer.ID)
}

func driveLimitIDs(d Drive) (repoID, userID int64) {
	if d.Person != nil {
		return 0, d.Person.ID
	}
	return d.Repo.ID, 0
}

// RepoDriveOverrideFields and PersonDriveOverrideFields are DriveOverrideFields of a repo's or a person's Drive.
func RepoDriveOverrideFields(ctx context.Context, repo *repo_model.Repository) (DriveLimitFields, error) {
	return DriveOverrideFields(ctx, RepoDrive(repo))
}

func PersonDriveOverrideFields(ctx context.Context, u *user_model.User) (DriveLimitFields, error) {
	return DriveOverrideFields(ctx, PersonalDrive(u))
}

// SiteDriveFields is Site Administration's Drive form: the repos' limits, and personal Drives' space.
type SiteDriveFields struct {
	DriveLimitFields
	Personal, PersonalFallback string
	PersonalOn                 bool // [anorak.docs] MAX_PERSONAL_SIZE = 0 turns personal Drives off, which only app.ini does
}

func SiteDriveLimitFields(ctx context.Context) SiteDriveFields {
	cfg := setting.Config().AnorakDrive
	saved := func(opt *config.Option[int64]) string {
		if v, _, has := opt.ValueRevision(ctx); has {
			return formatDriveSize(v)
		}
		return ""
	}
	return SiteDriveFields{
		DriveLimitFields: DriveLimitFields{
			File: saved(cfg.MaxFileSize), Space: saved(cfg.MaxDocsSize),
			FileFallback: formatDriveSize(setting.AnorakDocs.MaxFileSize), SpaceFallback: formatDriveSize(setting.AnorakDocs.MaxDocsSize),
		},
		Personal: saved(cfg.MaxPersonalSize), PersonalFallback: formatDriveSize(setting.AnorakDocs.MaxPersonalSize),
		PersonalOn: setting.AnorakDocs.MaxPersonalSize != 0,
	}
}

// SetSiteDriveLimits saves Site Administration's Drive limits; an empty field takes [anorak.docs]'s. The personal
// field is left alone while personal Drives are off, as the form doesn't show it then.
func SetSiteDriveLimits(ctx context.Context, file, space, personal string) error {
	cfg := setting.Config().AnorakDrive
	values := map[string]string{}
	for _, f := range []struct {
		key, field, value string
	}{
		{cfg.MaxFileSize.DynKey(), "file", file},
		{cfg.MaxDocsSize.DynKey(), "space", space},
		{cfg.MaxPersonalSize.DynKey(), "personal", personal},
	} {
		if f.key == cfg.MaxPersonalSize.DynKey() && setting.AnorakDocs.MaxPersonalSize == 0 {
			continue
		}
		n, err := parseDriveSize(f.field, f.value)
		if err != nil {
			return err
		}
		values[f.key] = strconv.FormatInt(n, 10) // 0 takes app.ini's (WithEmptyAsDefault)
	}
	if err := system_model.SetSettings(ctx, values); err != nil {
		return err
	}
	config.GetDynGetter().InvalidateCache()
	return nil
}

// IsDriveLimitKey reports whether the setting is one of the Drive limits, which only their own form saves.
func IsDriveLimitKey(key string) bool {
	cfg := setting.Config().AnorakDrive
	return key == cfg.MaxFileSize.DynKey() || key == cfg.MaxDocsSize.DynKey() || key == cfg.MaxPersonalSize.DynKey()
}
