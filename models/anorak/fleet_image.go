// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	packages_model "gitea.dev/models/packages"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
)

// FleetImage states
const (
	FleetImageBuilding = "building"
	FleetImageReady    = "ready"
	FleetImageFailed   = "failed"
)

// FleetImage is an image the fleet's builder made, by recipe hash: the same recipe in any template or commit is built
// once. Which commit and template took it is in each apply's spec. Its content is the fleet repo owner's container
// package FleetImagePackage, tagged with the recipe hash.
type FleetImage struct {
	ID             int64              `xorm:"pk autoincr"`
	OwnerID        int64              `xorm:"UNIQUE(h) NOT NULL DEFAULT 0"`
	RecipeHash     string             `xorm:"UNIQUE(h) VARCHAR(64) NOT NULL"`
	PackageOwnerID int64              `xorm:"NOT NULL DEFAULT 0"`   // whose package holds it
	CommitSHA      string             `xorm:"VARCHAR(64) NOT NULL"` // the approved commit it was first built for
	Template       string             `xorm:"VARCHAR(31) NOT NULL"` // and the template, for the Fleet page
	Bases          map[string]string  `xorm:"JSON TEXT"`            // FROM image → digest
	Digest         string             `xorm:"VARCHAR(71) NOT NULL DEFAULT ''"`
	Size           int64              `xorm:"NOT NULL DEFAULT 0"`
	State          string             `xorm:"VARCHAR(8) NOT NULL"`
	Log            string             `xorm:"TEXT"` // the end of the builder's output
	CreatedUnix    timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix    timeutil.TimeStamp `xorm:"updated"`
}

func (*FleetImage) TableName() string { return "anorak_fleet_image" }

// FleetImagePackage is the container package the fleet's images are kept in
const FleetImagePackage = packages_model.FleetImagePackage

func init() {
	db.RegisterModel(new(FleetImage))
}

// GetFleetImage is the owner's image of a recipe hash, util.ErrNotExist for none
func GetFleetImage(ctx context.Context, ownerID int64, recipeHash string) (*FleetImage, error) {
	img := &FleetImage{}
	has, err := db.GetEngine(ctx).Where("owner_id = ? AND recipe_hash = ?", ownerID, recipeHash).Get(img)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, util.ErrNotExist
	}
	return img, nil
}

func InsertFleetImage(ctx context.Context, img *FleetImage) error {
	img.OwnerID = 0
	return db.Insert(ctx, img)
}

// GetReadyFleetImageByDigest is a ready image with that manifest digest, which a slot names
func GetReadyFleetImageByDigest(ctx context.Context, ownerID int64, digest string) (*FleetImage, error) {
	img := &FleetImage{}
	has, err := db.GetEngine(ctx).Where("owner_id = ? AND digest = ? AND state = ?", ownerID, digest, FleetImageReady).Get(img)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, util.ErrNotExist
	}
	return img, nil
}

func ListFleetImages(ctx context.Context, ownerID int64) ([]*FleetImage, error) {
	var imgs []*FleetImage
	err := db.GetEngine(ctx).Where("owner_id = ?", ownerID).Asc("id").Find(&imgs)
	return imgs, err
}

func UpdateFleetImage(ctx context.Context, img *FleetImage, cols ...string) error {
	_, err := db.GetEngine(ctx).ID(img.ID).Cols(cols...).Update(img)
	return err
}

func DeleteFleetImage(ctx context.Context, id int64) error {
	_, err := db.DeleteByID[FleetImage](ctx, id)
	return err
}
