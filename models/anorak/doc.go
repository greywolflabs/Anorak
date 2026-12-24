// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"gitea.dev/models/db"
	system_model "gitea.dev/models/system"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/graceful"
	"gitea.dev/modules/log"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/storage"
	"gitea.dev/modules/timeutil"

	"github.com/google/uuid"
	"xorm.io/builder"
)

// Doc is a file in a repo's Drive or a person's own, or an
// artifact a task published, kept outside git (issue 480,
// docs/anorak/design.md "Docs and artifacts"). Its latest revision is its content; the row caches that revision's type
// and size for listing.
type Doc struct {
	ID               int64              `xorm:"pk autoincr"`
	OwnerID          int64              `xorm:"UNIQUE(doc_path) INDEX NOT NULL"` // the repo's, which a transfer moves; the person's for their own
	RepoID           int64              `xorm:"UNIQUE(doc_path) INDEX NOT NULL"` // 0 for a person's own
	Kind             docs.Kind          `xorm:"VARCHAR(8) UNIQUE(doc_path) NOT NULL"`
	TaskID           int64              `xorm:"UNIQUE(doc_path) INDEX NOT NULL DEFAULT 0"` // an artifact's task, so each task has its own paths
	Folder           string             `xorm:"VARCHAR(512) NOT NULL DEFAULT ''"`
	Name             string             `xorm:"VARCHAR(255) NOT NULL"`
	Title            string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"` // an artifact's, as its task named it; docs have none
	LowerPath        string             `xorm:"VARCHAR(512) UNIQUE(doc_path) NOT NULL"`
	MediaType        string             `xorm:"VARCHAR(255) NOT NULL"`
	Size             int64              `xorm:"NOT NULL DEFAULT 0"`
	LatestRevisionID int64              `xorm:"NOT NULL DEFAULT 0"`
	Revisions        int                `xorm:"NOT NULL DEFAULT 0"` // the latest revision's number
	CreatorID        int64              `xorm:"NOT NULL"`
	CreatedUnix      timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix      timeutil.TimeStamp `xorm:"updated"`

	// a doc in Deleted files (kind bin) keeps its folder and name, with "/<id>" as its lower path, which no doc has
	DeletedUnix   timeutil.TimeStamp `xorm:"INDEX NOT NULL DEFAULT 0"`
	DeleterID     int64              `xorm:"NOT NULL DEFAULT 0"`
	DeleterTaskID int64              `xorm:"NOT NULL DEFAULT 0"`
	DeleteGroup   int64              `xorm:"NOT NULL DEFAULT 0"`               // shared by the docs of one delete: its first doc's ID
	DeletedFolder string             `xorm:"VARCHAR(512) NOT NULL DEFAULT ''"` // the folder deleted with it, "" for a file deleted alone

	// a file of a Drive on a share: the share's version of it,
	// set while the file is on the share (its latest revision's bytes may also be kept here)
	ShareToken     string `xorm:"TEXT"`
	Outside        int    `xorm:"NOT NULL DEFAULT 0"` // DocOutside*: what happened to it on the share since anyone opened it
	DeletedOnShare bool   `xorm:"NOT NULL DEFAULT false"`
	ShareSpelled   string `xorm:"TEXT"` // the share's spelling of its path when not the Drive's, such as a macOS name in NFD
}

// What a share's file went through since anyone opened it or Anorak wrote it.
const (
	DocOutsideNone    = 0
	DocOutsideAdded   = 1
	DocOutsideChanged = 2
)

// OnShare reports whether the doc's latest bytes are on its Drive's share.
func (d *Doc) OnShare() bool { return d.ShareToken != "" }

// SharePath is the doc's path as its Drive's share spells it.
func (d *Doc) SharePath() string {
	if d.ShareSpelled != "" {
		return d.ShareSpelled
	}
	return d.Path().String()
}

func (*Doc) TableName() string { return "anorak_doc" }

// BinPath is the lower path of a doc in Deleted files.
func (d *Doc) BinPath() string { return "/" + strconv.FormatInt(d.ID, 10) }

// Path is the doc's folder and name.
func (d *Doc) Path() docs.Path { return docs.Path{Folder: d.Folder, Name: d.Name} }

// Scope is the Drive the doc is in.
func (d *Doc) Scope() DocScope { return DocScope{OwnerID: d.OwnerID, RepoID: d.RepoID} }

// DocScope is whose Drive a doc is in: a repo's, or with RepoID 0 a person's own. Every query of docs by Drive goes
// through Cond, so a person's own docs, which all have repo_id 0, match only their owner's.
type DocScope struct {
	OwnerID int64 // the person whose own Drive it is; for a repo's, its owner, which no query keys by
	RepoID  int64
}

// RepoDocScope is the scope of a repo's Drive.
func RepoDocScope(repoID int64) DocScope { return DocScope{RepoID: repoID} }

// PersonDocScope is the scope of a person's own Drive.
func PersonDocScope(userID int64) DocScope { return DocScope{OwnerID: userID} }

// Personal reports whether it is a person's own Drive.
func (s DocScope) Personal() bool { return s.RepoID == 0 }

// Cond picks the scope's rows of a table with owner_id and repo_id, prefixed by table when given. A personal scope
// without a person matches nothing.
func (s DocScope) Cond(table string) builder.Cond {
	col := func(c string) string {
		if table == "" {
			return c
		}
		return table + "." + c
	}
	switch {
	case !s.Personal():
		return builder.Eq{col("repo_id"): s.RepoID}
	case s.OwnerID > 0:
		return builder.Eq{col("repo_id"): 0, col("owner_id"): s.OwnerID}
	}
	return builder.Expr("1 = 0")
}

// LockKey is the lock every write of the scope's docs and texts holds: a repo's agent lock, which its tasks' writes
// also hold, or the person's own.
func (s DocScope) LockKey() string {
	if s.Personal() {
		return "anorak_docs_user_" + strconv.FormatInt(s.OwnerID, 10)
	}
	return AgentRepoLockKey(s.RepoID)
}

// DocRevision is one write of a doc's content: its blob, who wrote it and when.
type DocRevision struct {
	ID          int64              `xorm:"pk autoincr"`
	OwnerID     int64              `xorm:"INDEX NOT NULL"`
	RepoID      int64              `xorm:"INDEX NOT NULL"`
	DocID       int64              `xorm:"INDEX NOT NULL"`
	Number      int                `xorm:"NOT NULL"`
	DoerID      int64              `xorm:"NOT NULL"`           // the person, or the credential owner of the task that wrote it
	TaskID      int64              `xorm:"NOT NULL DEFAULT 0"` // the task that wrote it, 0 for a person
	Size        int64              `xorm:"NOT NULL"`
	SHA256      string             `xorm:"sha256 VARCHAR(64) NOT NULL"`
	MediaType   string             `xorm:"VARCHAR(255) NOT NULL"`
	StoragePath string             `xorm:"VARCHAR(255) UNIQUE NOT NULL"`
	Content     string             `xorm:"VARCHAR(8) NOT NULL DEFAULT 'stored'"` // DocContent*
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (*DocRevision) TableName() string { return "anorak_doc_revision" }

// Where a revision's bytes are.
const (
	DocContentStored  = "stored"   // the blob at StoragePath in storage.AnorakDocs
	DocContentOnShare = "on_share" // none kept: the share's version at the time; StoragePath only names it
)

// Stored reports whether the revision keeps its bytes in storage.AnorakDocs.
func (r *DocRevision) Stored() bool { return r.Content != DocContentOnShare }

// ShareRevisionPath names an on_share revision, which nothing ever opens: storage_path stays unique and not null.
func ShareRevisionPath(docID int64, number int) string {
	return "share/" + strconv.FormatInt(docID, 10) + "/" + strconv.Itoa(number)
}

func init() {
	db.RegisterModel(new(Doc))
	db.RegisterModel(new(DocRevision))
}

// BlobDir is where the scope's blobs are kept in storage.AnorakDocs, under which a deleted repo's or person's are swept.
func (s DocScope) BlobDir() string {
	if s.Personal() {
		return "user/" + strconv.FormatInt(s.OwnerID, 10)
	}
	return "repo/" + strconv.FormatInt(s.RepoID, 10)
}

// NewDocBlobPath names a new blob of the scope: every revision has its own, so removing one never touches another.
func NewDocBlobPath(scope DocScope) string {
	return scope.BlobDir() + "/" + uuid.NewString()
}

// DocBlobScope is the scope a blob path names, if it names one.
func DocBlobScope(path string) (DocScope, bool) {
	kind, rest, _ := strings.Cut(path, "/")
	id, name, _ := strings.Cut(rest, "/")
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n <= 0 || uuid.Validate(name) != nil {
		return DocScope{}, false
	}
	switch kind {
	case "repo":
		return RepoDocScope(n), true
	case "user":
		return PersonDocScope(n), true
	}
	return DocScope{}, false
}

// GetDoc returns the scope's doc, nil when it has none with that ID.
func GetDoc(ctx context.Context, scope DocScope, id int64) (*Doc, error) {
	d, has, err := db.Get[Doc](ctx, scope.Cond("").And(builder.Eq{"id": id}))
	if err != nil || !has {
		return nil, err
	}
	return d, nil
}

// GetDocsByIDs maps the scope's docs by ID, leaving out IDs it has none with.
func GetDocsByIDs(ctx context.Context, scope DocScope, ids []int64) (map[int64]*Doc, error) {
	found := make(map[int64]*Doc, len(ids))
	if len(ids) == 0 {
		return found, nil
	}
	return found, db.GetEngine(ctx).Where(scope.Cond("")).In("id", ids).Find(&found)
}

// GetDocByPath returns the scope's doc at a path, nil when there is none; artifacts are looked up in their task's paths.
func GetDocByPath(ctx context.Context, scope DocScope, kind docs.Kind, taskID int64, lowerPath string) (*Doc, error) {
	d, has, err := db.Get[Doc](ctx, scope.Cond("").And(builder.Eq{"kind": kind, "task_id": taskID, "lower_path": lowerPath}))
	if err != nil || !has {
		return nil, err
	}
	return d, nil
}

// ListDocsOptions picks the docs of one kind in a Drive. TaskID 0 lists every task's artifacts.
type ListDocsOptions struct {
	Scope  DocScope
	Kind   docs.Kind
	TaskID int64
	Folder optional.Option[string] // only the docs right in this folder
}

// ListDocs lists docs by path.
func ListDocs(ctx context.Context, opts ListDocsOptions) ([]*Doc, error) {
	cond := builder.Eq{"kind": opts.Kind}
	if opts.TaskID != 0 {
		cond["task_id"] = opts.TaskID
	}
	if opts.Folder.Has() {
		cond["folder"] = opts.Folder.Value()
	}
	list := make([]*Doc, 0, 16)
	return list, db.GetEngine(ctx).Where(opts.Scope.Cond("").And(cond)).Asc("lower_path", "task_id").Find(&list)
}

var likeEscaper = strings.NewReplacer("!", "!!", "%", "!%", "_", "!_", "[", "![") // "[" for MSSQL

// ListDocsAround lists the docs of one kind and task at a lowercase path, in a folder of that path, or under it as a
// folder, the docs a new or moved path can clash with. LIKE and a case-insensitive collation may match more, so it
// filters again here.
func ListDocsAround(ctx context.Context, scope DocScope, kind docs.Kind, taskID int64, lowerPath string) ([]*Doc, error) {
	at := []string{lowerPath}
	for i := range len(lowerPath) {
		if lowerPath[i] == '/' {
			at = append(at, lowerPath[:i])
		}
	}
	cond := scope.Cond("").And(builder.Eq{"kind": kind, "task_id": taskID}, builder.Or(
		builder.In("lower_path", at),
		builder.Expr("lower_path LIKE ? ESCAPE '!'", likeEscaper.Replace(lowerPath+"/")+"%"),
	))
	var found []*Doc
	if err := db.GetEngine(ctx).Where(cond).Find(&found); err != nil {
		return nil, err
	}
	list := found[:0]
	for _, d := range found {
		if slices.Contains(at, d.LowerPath) || strings.HasPrefix(d.LowerPath, lowerPath+"/") {
			list = append(list, d)
		}
	}
	return list, nil
}

// ListDocsInFolder lists the docs of one kind and task right in a lowercase folder, "" for the top, not in its
// subfolders. LIKE and a case-insensitive collation may match more, so it filters again here.
func ListDocsInFolder(ctx context.Context, scope DocScope, kind docs.Kind, taskID int64, lowerFolder string) ([]*Doc, error) {
	prefix := ""
	if lowerFolder != "" {
		prefix = lowerFolder + "/"
	}
	cond := scope.Cond("").And(builder.Eq{"kind": kind, "task_id": taskID},
		builder.Expr("lower_path LIKE ? ESCAPE '!'", likeEscaper.Replace(prefix)+"%"),
		builder.Expr("lower_path NOT LIKE ? ESCAPE '!'", likeEscaper.Replace(prefix)+"%/%"))
	var found []*Doc
	if err := db.GetEngine(ctx).Where(cond).Asc("lower_path").Find(&found); err != nil {
		return nil, err
	}
	list := found[:0]
	for _, d := range found {
		if rest, ok := strings.CutPrefix(d.LowerPath, prefix); ok && rest != "" && !strings.Contains(rest, "/") {
			list = append(list, d)
		}
	}
	return list, nil
}

// ListDocRevisions lists a doc's kept revisions, newest first.
func ListDocRevisions(ctx context.Context, docID int64) ([]*DocRevision, error) {
	list := make([]*DocRevision, 0, 4)
	return list, db.GetEngine(ctx).Where(builder.Eq{"doc_id": docID}).Desc("number").Find(&list)
}

// GetDocRevisionsByIDs maps revisions by ID, for listing docs with their latest revision's writer.
func GetDocRevisionsByIDs(ctx context.Context, ids []int64) (map[int64]*DocRevision, error) {
	revisions := make(map[int64]*DocRevision, len(ids))
	if len(ids) == 0 {
		return revisions, nil
	}
	return revisions, db.GetEngine(ctx).In("id", ids).Find(&revisions)
}

// GetDocRevision returns one of a doc's revisions, nil when it isn't kept.
func GetDocRevision(ctx context.Context, docID, id int64) (*DocRevision, error) {
	r, has, err := db.Get[DocRevision](ctx, builder.Eq{"doc_id": docID, "id": id})
	if err != nil || !has {
		return nil, err
	}
	return r, nil
}

// DocRevisionAt reports whether a revision keeps the blob at path.
func DocRevisionAt(ctx context.Context, path string) (bool, error) {
	return db.GetEngine(ctx).Where(builder.Eq{"storage_path": path}).Exist(new(DocRevision))
}

// SumDocRevisionSizes is what the kept revisions of one kind of doc in a Drive take up, the quota counts: a share's
// versions kept nowhere here don't. A Drive's docs count the ones in its Deleted files too, until they go.
func SumDocRevisionSizes(ctx context.Context, scope DocScope, kind docs.Kind) (int64, error) {
	kinds := []docs.Kind{kind}
	if kind == docs.KindDoc {
		kinds = append(kinds, docs.KindBin)
	}
	return db.GetEngine(ctx).Table("anorak_doc_revision").
		Join("INNER", "anorak_doc", "anorak_doc.id = anorak_doc_revision.doc_id").
		Where(scope.Cond("anorak_doc").And(builder.In("anorak_doc.kind", kinds), builder.Neq{"anorak_doc_revision.content": DocContentOnShare})).
		SumInt(new(struct{ Size int64 }), "anorak_doc_revision.size")
}

// ListBinDocs lists a Drive's Deleted files, newest delete first, a delete's docs by path.
func ListBinDocs(ctx context.Context, scope DocScope) ([]*Doc, error) {
	var list []*Doc
	return list, db.GetEngine(ctx).Where(scope.Cond("").And(builder.Eq{"kind": docs.KindBin})).
		Desc("deleted_unix", "delete_group").Asc("folder", "name", "id").Find(&list)
}

// CountBinDocs counts a Drive's Deleted files.
func CountBinDocs(ctx context.Context, scope DocScope) (int64, error) {
	return db.GetEngine(ctx).Where(scope.Cond("").And(builder.Eq{"kind": docs.KindBin})).Count(new(Doc))
}

// ListBinGroup lists the docs of one delete still in a Drive's Deleted files.
func ListBinGroup(ctx context.Context, scope DocScope, group int64) ([]*Doc, error) {
	var list []*Doc
	return list, db.GetEngine(ctx).Where(scope.Cond("").And(builder.Eq{"kind": docs.KindBin, "delete_group": group})).Asc("id").Find(&list)
}

// ListExpiredBinDocs lists docs of any Drive that went to Deleted files before a time.
func ListExpiredBinDocs(ctx context.Context, before timeutil.TimeStamp, limit int) ([]*Doc, error) {
	var list []*Doc
	return list, db.GetEngine(ctx).Where(builder.Gt{"deleted_unix": 0}.And(builder.Lt{"deleted_unix": before}, builder.Eq{"kind": docs.KindBin})).
		Asc("deleted_unix", "id").Limit(limit).Find(&list)
}

// DeleteDocRevisions deletes revisions' rows, answering their blobs to remove once that commits; an on_share revision
// has none.
func DeleteDocRevisions(ctx context.Context, revisions []*DocRevision) ([]string, error) {
	if len(revisions) == 0 {
		return nil, nil
	}
	ids := make([]int64, len(revisions))
	paths := make([]string, 0, len(revisions))
	for i, r := range revisions {
		ids[i] = r.ID
		if r.Stored() {
			paths = append(paths, r.StoragePath)
		}
	}
	if err := deleteDocTexts(ctx, builder.In("revision_id", ids)); err != nil {
		return nil, err
	}
	_, err := db.GetEngine(ctx).In("id", ids).Delete(new(DocRevision))
	return paths, err
}

// DeleteDocRows deletes a doc and its revisions, answering the blobs to remove once that commits.
func DeleteDocRows(ctx context.Context, doc *Doc) ([]string, error) {
	return db.WithTx2(ctx, func(ctx context.Context) ([]string, error) {
		revisions, err := ListDocRevisions(ctx, doc.ID)
		if err != nil {
			return nil, err
		}
		if _, err := db.GetEngine(ctx).ID(doc.ID).Delete(new(Doc)); err != nil {
			return nil, err
		}
		if err := markDocSearchDeleted(ctx, builder.Eq{"doc_id": doc.ID}); err != nil {
			return nil, err
		}
		return DeleteDocRevisions(ctx, revisions)
	})
}

// DeleteDocRowsByTask deletes a task's artifacts and their revisions, answering them and the blobs to remove once that
// commits.
func DeleteDocRowsByTask(ctx context.Context, repoID, taskID int64) ([]*Doc, []string, error) {
	var list []*Doc
	paths, err := db.WithTx2(ctx, func(ctx context.Context) (paths []string, err error) {
		if list, err = ListDocs(ctx, ListDocsOptions{Scope: RepoDocScope(repoID), Kind: docs.KindArtifact, TaskID: taskID}); err != nil {
			return nil, err
		}
		for _, d := range list {
			gone, err := DeleteDocRows(ctx, d)
			if err != nil {
				return nil, err
			}
			paths = append(paths, gone...)
		}
		return paths, nil
	})
	return list, paths, err
}

// ListTaskArtifactRevisions lists the kept revisions of a task's artifacts, oldest first, with their artifacts by ID.
func ListTaskArtifactRevisions(ctx context.Context, repoID, taskID int64) ([]*DocRevision, map[int64]*Doc, error) {
	list, err := ListDocs(ctx, ListDocsOptions{Scope: RepoDocScope(repoID), Kind: docs.KindArtifact, TaskID: taskID})
	if err != nil || len(list) == 0 {
		return nil, nil, err
	}
	byID := make(map[int64]*Doc, len(list))
	for _, d := range list {
		byID[d.ID] = d
	}
	revisions := make([]*DocRevision, 0, len(list))
	return revisions, byID, db.GetEngine(ctx).In("doc_id", slices.Collect(maps.Keys(byID))).Asc("id").Find(&revisions)
}

// ArtifactTask is a task with artifacts, and when the newest of them changed.
type ArtifactTask struct {
	TaskID  int64
	Updated timeutil.TimeStamp
}

// ListArtifactTasks lists the repo's tasks with artifacts, the newest change first, leaving out pipeline node tasks
// unless nodeTasks.
func ListArtifactTasks(ctx context.Context, repoID int64, nodeTasks bool) ([]*ArtifactTask, error) {
	cond := builder.Eq{"anorak_doc.repo_id": repoID, "anorak_doc.kind": docs.KindArtifact, "anorak_agent_task.repo_id": repoID}
	if !nodeTasks {
		cond["anorak_agent_task.node_run_id"] = 0
	}
	var list []*ArtifactTask
	if err := db.GetEngine(ctx).Table("anorak_doc").Join("INNER", "anorak_agent_task", "anorak_agent_task.id = anorak_doc.task_id").
		Where(cond).GroupBy("anorak_doc.task_id").Select("anorak_doc.task_id AS task_id, MAX(anorak_doc.updated_unix) AS updated").
		Find(&list); err != nil {
		return nil, err
	}
	slices.SortFunc(list, func(a, b *ArtifactTask) int {
		return cmp.Or(cmp.Compare(b.Updated, a.Updated), cmp.Compare(b.TaskID, a.TaskID))
	})
	return list, nil
}

// ListTasksArtifacts lists the artifacts of the repo's tasks, the newest change first.
func ListTasksArtifacts(ctx context.Context, repoID int64, taskIDs []int64) ([]*Doc, error) {
	list := make([]*Doc, 0, len(taskIDs))
	if len(taskIDs) == 0 {
		return list, nil
	}
	return list, db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID, "kind": docs.KindArtifact}).In("task_id", taskIDs).
		Desc("updated_unix", "id").Find(&list)
}

// DeleteDocRowsByRepo removes a deleted repo's docs, artifacts and outside source links, in its transaction;
// RemoveDocBlobs removes their blobs once it commits.
func DeleteDocRowsByRepo(ctx context.Context, repoID int64) error {
	if err := deleteDocSourceReposByRepo(ctx, repoID); err != nil {
		return err
	}
	if _, err := db.GetEngine(ctx).Where("repo_id = ?", repoID).Delete(&DriveChange{}); err != nil {
		return err
	}
	if _, err := db.GetEngine(ctx).Where("repo_id = ?", repoID).Delete(&DriveLimit{}); err != nil {
		return err
	}
	if err := deleteDriveCopiesOf(ctx, RepoDocScope(repoID)); err != nil {
		return err
	}
	if err := deleteDriveShareChangesOf(ctx, RepoDocScope(repoID)); err != nil {
		return err
	}
	if _, err := db.GetEngine(ctx).Where(RepoDocScope(repoID).Cond("")).Delete(new(DriveStorage)); err != nil { // never anything on the share
		return err
	}
	return deleteDocRows(ctx, RepoDocScope(repoID))
}

// DeleteDocRowsByOwner removes a deleted person's own Drive and outside sources, in their deletion's transaction under
// the scope's lock; RemoveDocBlobs removes its blobs once that commits, and the sources' index entries go after.
func DeleteDocRowsByOwner(ctx context.Context, userID int64) error {
	if err := markDocSourcesDeletedByOwner(ctx, userID); err != nil {
		return err
	}
	if _, err := db.GetEngine(ctx).Where("user_id = ?", userID).Delete(&DriveLimit{}); err != nil {
		return err
	}
	if err := deleteDriveCopiesOf(ctx, PersonDocScope(userID)); err != nil {
		return err
	}
	if err := deleteDriveShareChangesOf(ctx, PersonDocScope(userID)); err != nil {
		return err
	}
	if _, err := db.GetEngine(ctx).Where(PersonDocScope(userID).Cond("")).Delete(new(DriveStorage)); err != nil {
		return err
	}
	return deleteDocRows(ctx, PersonDocScope(userID))
}

// deleteDocRows deletes a Drive's rows and texts and marks its search rows deleted, which the search worker drops once
// the index holds nothing of them.
func deleteDocRows(ctx context.Context, scope DocScope) error {
	texts := builder.Cond(builder.Eq{"repo_id": scope.RepoID})
	if scope.Personal() { // text rows carry no owner
		texts = builder.In("revision_id", builder.Select("id").From("anorak_doc_revision").Where(scope.Cond("")))
	}
	if err := deleteDocTexts(ctx, texts); err != nil {
		return err
	}
	if err := markDocSearchDeleted(ctx, scope.Cond("")); err != nil {
		return err
	}
	if _, err := db.GetEngine(ctx).Where(scope.Cond("")).Delete(new(DocRevision)); err != nil {
		return err
	}
	_, err := db.GetEngine(ctx).Where(scope.Cond("")).Delete(new(Doc))
	return err
}

// RemoveDocBlobs removes every blob under a deleted repo's or person's prefix, also those a crash left without a row. A
// failure is an admin notice.
func RemoveDocBlobs(ctx context.Context, scope DocScope) {
	var paths []string
	if err := storage.AnorakDocs.IterateObjects(scope.BlobDir(), func(path string, _ storage.Object) error {
		paths = append(paths, path)
		return nil
	}); err != nil {
		desc := fmt.Sprintf("List the Drive files under %s of a deleted repository or account: %v", scope.BlobDir(), err)
		if err := system_model.CreateNotice(graceful.GetManager().ShutdownContext(), system_model.NoticeRepository, desc); err != nil {
			log.Error("CreateRepositoryNotice: %v", err)
		}
	}
	for _, path := range paths {
		system_model.RemoveStorageWithNotice(ctx, storage.AnorakDocs, "Delete doc or artifact file", path)
	}
	if DocsRemoved != nil {
		DocsRemoved()
	}
}

// MoveDocRowsToOwner gives a transferred repo's docs and artifacts its new owner, in the transfer's transaction.
func MoveDocRowsToOwner(ctx context.Context, repoID, ownerID int64) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		for _, table := range []any{new(Doc), new(DocRevision), new(DriveStorage)} {
			if _, err := db.GetEngine(ctx).Table(table).Where("repo_id = ?", repoID).Update(map[string]any{"owner_id": ownerID}); err != nil {
				return err
			}
		}
		return nil
	})
}
