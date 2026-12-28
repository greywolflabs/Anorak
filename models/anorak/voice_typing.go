// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
)

// VoiceTyping is the instance's voice typing setting: one row,
// none until an admin saves it, which reads as off.
type VoiceTyping struct {
	ID          int64  `xorm:"pk"`
	Enabled     bool   `xorm:"NOT NULL DEFAULT false"`
	URL         string `xorm:"VARCHAR(512) NOT NULL DEFAULT ''"`
	KeyEnc      string `xorm:"TEXT"` // encrypted with the server's secret key, as model server keys are
	KeyLastFour string `xorm:"VARCHAR(4) NOT NULL DEFAULT ''"`
	KeyFor      string `xorm:"VARCHAR(512) NOT NULL DEFAULT ''"` // the address the key was saved for, app.ini's when it set it
	Language    string `xorm:"VARCHAR(8) NOT NULL DEFAULT ''"`   // empty detects it
	Words       string `xorm:"TEXT"`                             // comma-separated, sent as a hint
	Model       string `xorm:"VARCHAR(128) NOT NULL DEFAULT ''"`
	// Kind and FoundModel are what the last call found at FoundAt, the address then in use (app.ini's when it sets
	// one): which kind of server answered and, for an OpenAI-style one with no Model set, the model it was asked for.
	Kind        string             `xorm:"VARCHAR(16) NOT NULL DEFAULT ''"`
	FoundModel  string             `xorm:"VARCHAR(128) NOT NULL DEFAULT ''"`
	FoundAt     string             `xorm:"VARCHAR(512) NOT NULL DEFAULT ''"`
	UpdatedUnix timeutil.TimeStamp `xorm:"updated"`
}

func (*VoiceTyping) TableName() string { return "anorak_voice_typing" }

func init() {
	db.RegisterModel(new(VoiceTyping))
}

const voiceTypingID = 1

// GetVoiceTyping reads the saved setting, off when none is saved.
func GetVoiceTyping(ctx context.Context) (*VoiceTyping, error) {
	row, has, err := db.GetByID[VoiceTyping](ctx, voiceTypingID)
	if err != nil || has {
		return row, err
	}
	return &VoiceTyping{ID: voiceTypingID}, nil
}

// SaveVoiceTyping saves the setting whole.
func SaveVoiceTyping(ctx context.Context, v *VoiceTyping) error {
	v.ID = voiceTypingID
	return db.WithTx(ctx, func(ctx context.Context) error {
		has, err := db.GetEngine(ctx).ID(voiceTypingID).Exist(new(VoiceTyping))
		if err != nil {
			return err
		}
		if !has {
			return db.Insert(ctx, v)
		}
		_, err = db.GetEngine(ctx).ID(voiceTypingID).AllCols().Update(v)
		return err
	})
}

// SetVoiceTypingFound saves what a call to the address found.
func SetVoiceTypingFound(ctx context.Context, address, kind, model string) error {
	found := &VoiceTyping{ID: voiceTypingID, Kind: kind, FoundModel: model, FoundAt: address}
	n, err := db.GetEngine(ctx).ID(voiceTypingID).Cols("kind", "found_model", "found_at").Update(found)
	if err != nil || n > 0 {
		return err
	}
	if err = db.Insert(ctx, found); err != nil {
		if has, _ := db.GetEngine(ctx).ID(voiceTypingID).Exist(new(VoiceTyping)); has {
			return nil // a save made the row meanwhile, and its address wins
		}
	}
	return err
}
