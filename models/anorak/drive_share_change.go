// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// What a DriveShareChange did on the share.
const (
	ShareChangeMove       = "move"        // a file renamed or moved: from_path to to_path
	ShareChangeMoveFolder = "move_folder" // a folder renamed or moved, with everything in it
	ShareChangeRemove     = "remove"      // a file removed, to Deleted files
	ShareChangeRemoveGone = "remove_gone" // a file removed for good: a move to another Drive copied it there
	ShareChangeRestore    = "restore"     // a file of Deleted files written back to to_path
	ShareChangeWrite      = "write"       // a file uploaded or edited at to_path from the staged blob at blob_path
)

// shareChangeKeep is how long a recorded change stays, so a listing that read the share while it ran skips its paths;
// listings stop at two minutes.
const shareChangeKeep = 10 * 60

// DriveShareChange is one change Anorak makes to a Drive's share, written before the share is called and marked done
// in the transaction that records it, so a change whose record failed is recorded later with the same doc.
type DriveShareChange struct {
	ID          int64              `xorm:"pk autoincr"`
	StorageID   int64              `xorm:"INDEX(pending) NOT NULL"`
	Done        bool               `xorm:"INDEX(pending) NOT NULL DEFAULT false"`
	Recorded    bool               `xorm:"NOT NULL DEFAULT false"` // done and recorded, not dropped
	Batch       int64              `xorm:"NOT NULL DEFAULT 0"`     // the first change's ID of the same write: one delete group
	Op          string             `xorm:"VARCHAR(16) NOT NULL"`
	DocID       int64              `xorm:"NOT NULL DEFAULT 0"`
	FromPath    string             `xorm:"VARCHAR(1024) NOT NULL DEFAULT ''"` // as the share spells it
	ToPath      string             `xorm:"VARCHAR(1024) NOT NULL DEFAULT ''"`
	Folder      string             `xorm:"VARCHAR(1024) NOT NULL DEFAULT ''"` // a remove's folder deleted with it
	Token       string             `xorm:"TEXT"`                              // the file's or folder's version before a move or remove, after a restore's or write's write
	BlobPath    string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`  // a write's staged blob, kept while it is pending
	SHA256      string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	Size        int64              `xorm:"NOT NULL DEFAULT 0"`
	MediaType   string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	DropRevID   int64              `xorm:"NOT NULL DEFAULT 0"` // the mount's empty placeholder revision a write drops
	Tries       int                `xorm:"NOT NULL DEFAULT 0"` // records that failed later
	FailedUnix  timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"` // the first of them
	DoerID      int64              `xorm:"NOT NULL DEFAULT 0"`
	TaskID      int64              `xorm:"NOT NULL DEFAULT 0"`
	DoneUnix    timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (*DriveShareChange) TableName() string { return "anorak_drive_share_change" }

func init() {
	db.RegisterModel(new(DriveShareChange))
}

// InsertDriveShareChange adds a change before the share is called, in batch (0 starts one at this change), and drops
// the storage row's changes recorded long ago.
func InsertDriveShareChange(ctx context.Context, c *DriveShareChange) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		if _, err := db.GetEngine(ctx).Where(builder.Eq{"storage_id": c.StorageID, "done": true}.And(builder.Lt{"done_unix": timeutil.TimeStampNow() - shareChangeKeep})).
			Delete(new(DriveShareChange)); err != nil {
			return err
		}
		if err := db.Insert(ctx, c); err != nil {
			return err
		}
		if c.Batch != 0 {
			return nil
		}
		c.Batch = c.ID
		_, err := db.GetEngine(ctx).ID(c.ID).Cols("batch").Update(c)
		return err
	})
}

// SetDriveShareChangeToken saves the version a change left on the share.
func SetDriveShareChangeToken(ctx context.Context, id int64, token string) error {
	_, err := db.GetEngine(ctx).ID(id).Cols("token").Update(&DriveShareChange{Token: token})
	return err
}

// DoneDriveShareChanges marks changes done, in the transaction that records them, or dropped when not recorded.
func DoneDriveShareChanges(ctx context.Context, ids []int64, recorded bool) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := db.GetEngine(ctx).In("id", ids).Cols("done", "recorded", "done_unix").Update(&DriveShareChange{Done: true, Recorded: recorded, DoneUnix: timeutil.TimeStampNow()})
	return err
}

// FailedDriveShareChanges counts one more failed record of changes still pending.
func FailedDriveShareChanges(ctx context.Context, ids []int64) error {
	if _, err := db.GetEngine(ctx).In("id", ids).And("failed_unix = 0").Cols("failed_unix").Update(&DriveShareChange{FailedUnix: timeutil.TimeStampNow()}); err != nil {
		return err
	}
	_, err := db.GetEngine(ctx).In("id", ids).Incr("tries").Update(new(DriveShareChange))
	return err
}

// RecordedDriveShareDocs is the docs of a write's changes it recorded itself.
func RecordedDriveShareDocs(ctx context.Context, storageID, batch int64) ([]int64, error) {
	var ids []int64
	return ids, db.GetEngine(ctx).Table("anorak_drive_share_change").Where(builder.Eq{"storage_id": storageID, "batch": batch, "recorded": true}).Cols("doc_id").Find(&ids)
}

// SkipDriveShareChange marks a change the share refused done, not recorded and naming no path: a listing doesn't skip
// what is there, and its write still knows the change was one of it.
func SkipDriveShareChange(ctx context.Context, id int64) error {
	_, err := db.GetEngine(ctx).ID(id).Cols("done", "recorded", "done_unix", "from_path", "to_path").
		Update(&DriveShareChange{Done: true, DoneUnix: timeutil.TimeStampNow()})
	return err
}

// DeleteDriveShareChange forgets a change the share refused before changing anything.
func DeleteDriveShareChange(ctx context.Context, id int64) error {
	_, err := db.GetEngine(ctx).ID(id).Delete(new(DriveShareChange))
	return err
}

// RestoredDriveShareBatch is the restore the doc was recently put back by, when that was recorded: the docs it put back
// and those of the same restore it didn't, for a retry of it.
func RestoredDriveShareBatch(ctx context.Context, storageID, docID int64) (back, left []int64, err error) {
	c := &DriveShareChange{}
	has, err := db.GetEngine(ctx).Where(builder.Eq{"storage_id": storageID, "doc_id": docID, "op": ShareChangeRestore, "recorded": true}).Desc("id").Get(c)
	if err != nil || !has {
		return nil, nil, err
	}
	var list []*DriveShareChange
	if err := db.GetEngine(ctx).Where(builder.Eq{"storage_id": storageID, "batch": c.Batch, "op": ShareChangeRestore}).Asc("id").Find(&list); err != nil {
		return nil, nil, err
	}
	for _, x := range list {
		if x.Recorded {
			back = append(back, x.DocID)
		} else {
			left = append(left, x.DocID)
		}
	}
	return back, left, nil
}

// ListPendingDriveShareChanges lists a storage row's changes not recorded yet, oldest first.
func ListPendingDriveShareChanges(ctx context.Context, storageID int64) ([]*DriveShareChange, error) {
	var list []*DriveShareChange
	return list, db.GetEngine(ctx).Where(builder.Eq{"storage_id": storageID, "done": false}).Asc("id").Find(&list)
}

// DriveShareChangeMark is where a listing of the share starts in its changes: the newest change's ID, and the IDs not
// recorded yet then.
func DriveShareChangeMark(ctx context.Context, storageID int64) (last int64, pending []int64, err error) {
	if _, err = db.GetEngine(ctx).Table("anorak_drive_share_change").Where("storage_id = ?", storageID).Select("COALESCE(MAX(id), 0)").Get(&last); err != nil {
		return 0, nil, err
	}
	err = db.GetEngine(ctx).Table("anorak_drive_share_change").Where(builder.Eq{"storage_id": storageID, "done": false}.And(builder.Lte{"id": last})).Cols("id").Find(&pending)
	return last, pending, err
}

// ListDriveShareChangesSince lists a storage row's changes made since a listing's mark: newer than last, or not
// recorded yet then.
func ListDriveShareChangesSince(ctx context.Context, storageID, last int64, pending []int64) ([]*DriveShareChange, error) {
	cond := builder.Cond(builder.Gt{"id": last})
	if len(pending) > 0 {
		cond = cond.Or(builder.In("id", pending))
	}
	var list []*DriveShareChange
	return list, db.GetEngine(ctx).Where(builder.Eq{"storage_id": storageID}.And(cond)).Find(&list)
}

// DriveShareChangeHoldsBlob reports whether a pending write still needs the staged blob at path.
func DriveShareChangeHoldsBlob(ctx context.Context, path string) (bool, error) {
	return db.GetEngine(ctx).Where(builder.Eq{"blob_path": path, "done": false}).Exist(new(DriveShareChange))
}

// deleteDriveShareChangesOf removes the changes of a Drive's storage rows, with the Drive.
func deleteDriveShareChangesOf(ctx context.Context, scope DocScope) error {
	_, err := db.GetEngine(ctx).Where(builder.In("storage_id", builder.Select("id").From("anorak_drive_storage").Where(scope.Cond("")))).Delete(new(DriveShareChange))
	return err
}
