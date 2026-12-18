// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"path"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const tplDocsBin templates.TplName = "repo/docs/bin"

// DocsBinFile is a file in the Drive's Deleted files.
type DocsBinFile struct {
	*anorak_model.Doc
	DaysLeft  int
	Taken     bool   // its path has a file now, so Restore asks for another
	RestoreAs string // the path Restore offers then
	RawLink   string
}

// DocsBinGroup is one delete: a file alone, or a folder with the files of it still in Deleted files.
type DocsBinGroup struct {
	ID        int64
	Folder    string // the folder deleted, "" for a file alone
	By        *user_model.User
	OnShare   bool                    // deleted on the share, outside Anorak
	Task      *anorak_model.AgentTask // the agent task that deleted it, when the viewer may see it
	TaskLink  string
	Deleted   time.Time
	DaysLeft  int
	Taken     bool
	RestoreAs string
	Files     []*DocsBinFile
}

// docsBinDaysLeft is how many days a file deleted then still waits, at least 0.
func docsBinDaysLeft(doc *anorak_model.Doc) int {
	return max(0, int(math.Ceil(time.Until(anorak_service.BinExpires(doc)).Hours()/24)))
}

// DocsBin is the Drive's Deleted files: newest delete first, a folder's delete as one group.
func DocsBin(ctx *context.Context) {
	docsData(ctx, "")
	ctx.Data["DocsBinOn"] = true
	d := docsDrive(ctx)
	list, err := anorak_service.ListBin(ctx, d)
	if err != nil {
		ctx.ServerError("ListBin", err)
		return
	}
	userIDs, taskIDs := make([]int64, 0, len(list)), make([]int64, 0, len(list))
	for _, doc := range list {
		userIDs = append(userIDs, doc.DeleterID)
		if doc.DeleterTaskID != 0 {
			taskIDs = append(taskIDs, doc.DeleterTaskID)
		}
	}
	users, err := user_model.GetUsersMapByIDs(ctx, userIDs)
	if err != nil {
		ctx.ServerError("GetUsersMapByIDs", err)
		return
	}
	tasks := map[int64]*anorak_model.AgentTask{}
	if d.Repo != nil && anorak_service.CanReadAgents(ctx, ctx.Repo.Permission) {
		if tasks, err = anorak_model.GetAgentTasksByIDs(ctx, d.Repo.ID, taskIDs); err != nil {
			ctx.ServerError("GetAgentTasksByIDs", err)
			return
		}
	}
	var groups []*DocsBinGroup
	byID := map[int64]*DocsBinGroup{}
	var size int64
	for _, doc := range list {
		taken, err := anorak_service.BinPathTaken(ctx, d, doc)
		if err != nil {
			ctx.ServerError("BinPathTaken", err)
			return
		}
		f := &DocsBinFile{Doc: doc, DaysLeft: docsBinDaysLeft(doc), Taken: taken, RestoreAs: docsRestoredName(doc.Path().String(), true), RawLink: fmt.Sprintf("%s/-/bin/%d", docsBase(ctx), doc.ID)}
		size += doc.Size
		g := byID[doc.DeleteGroup]
		if g == nil {
			g = &DocsBinGroup{
				ID: doc.DeleteGroup, Folder: doc.DeletedFolder, By: users[doc.DeleterID], OnShare: doc.DeletedOnShare, Deleted: doc.DeletedUnix.AsTime(), DaysLeft: f.DaysLeft,
				RestoreAs: docsRestoredName(doc.DeletedFolder, false),
			}
			if t := tasks[doc.DeleterTaskID]; t != nil && !anorak_service.NodeTaskHidden(ctx.Repo.Permission, t) {
				g.Task, g.TaskLink = t, fmt.Sprintf("%s/agents/%d", ctx.Repo.RepoLink, t.Index)
			}
			byID[doc.DeleteGroup] = g
			groups = append(groups, g)
		}
		g.Taken = g.Taken || taken
		g.Files = append(g.Files, f)
	}
	ctx.Data["DocsBinGroups"] = groups
	ctx.Data["DocsBinFiles"] = len(list)
	ctx.Data["DocsBinSize"] = size
	ctx.Data["DocsBinDays"] = setting.AnorakDocs.BinDays
	if !docsUsedData(ctx) {
		return
	}
	ctx.HTML(http.StatusOK, tplDocsBin)
}

// docsRestoredName is the path Restore offers when p is taken: "name (restored).ext" for a file, "name (restored)" for
// a folder.
func docsRestoredName(p string, file bool) string {
	ext := ""
	if file {
		ext = path.Ext(p)
	}
	return strings.TrimSuffix(p, ext) + " (restored)" + ext
}

// docsUsedData sets the room the Drive uses, and how much of it Deleted files take.
func docsUsedData(ctx *context.Context) bool {
	scope := docsDrive(ctx).Scope()
	used, err := anorak_model.SumDocRevisionSizes(ctx, scope, docs.KindDoc)
	if err != nil {
		ctx.ServerError("SumDocRevisionSizes", err)
		return false
	}
	binned, err := anorak_model.SumDocRevisionSizes(ctx, scope, docs.KindBin)
	if err != nil {
		ctx.ServerError("SumDocRevisionSizes", err)
		return false
	}
	ctx.Data["DocsUsed"], ctx.Data["DocsBinUsed"] = used, binned
	return true
}

// docsBinFormDoc is the file in Deleted files the form's id names.
func docsBinFormDoc(ctx *context.Context) *anorak_model.Doc {
	doc, err := anorak_service.GetBinDoc(ctx, docsDrive(ctx), ctx.FormInt64("id"))
	if errors.Is(err, anorak_service.ErrDocNotExist) {
		ctx.JSONErrorNotFound()
		return nil
	} else if err != nil {
		ctx.ServerError("GetBinDoc", err)
		return nil
	}
	return doc
}

// DocsBinRaw downloads a file in Deleted files.
func DocsBinRaw(ctx *context.Context) {
	doc, err := anorak_service.GetBinDoc(ctx, docsDrive(ctx), ctx.PathParamInt64("id"))
	if errors.Is(err, anorak_service.ErrDocNotExist) {
		ctx.NotFound(nil)
		return
	} else if err != nil {
		ctx.ServerError("GetBinDoc", err)
		return
	}
	docsServe(ctx, doc, true)
}

// DocsBinRestore puts a file in Deleted files back, with ?group= every file of its delete, where it was or at ?to=,
// then goes back to Deleted files (?back=bin) or to where it came back to.
func DocsBinRestore(ctx *context.Context) {
	doc := docsBinFormDoc(ctx)
	if doc == nil {
		return
	}
	group, to := ctx.FormBool("group"), strings.Trim(ctx.FormString("to"), "/")
	restored, err := anorak_service.RestoreFromBin(ctx, docsDrive(ctx), docsWriter(ctx), doc.ID, to, group)
	if err != nil {
		docsJSONError(ctx, err)
		return
	}
	name, back := restored[0].Path().String(), restored[0].Folder
	if group && doc.DeletedFolder != "" {
		name = util.IfZero(to, doc.DeletedFolder)
		if p, err := docs.NormalizePath(name); err == nil {
			name, back = p.String(), p.Folder
		}
	}
	ctx.Flash.Success(ctx.Locale.TrString("repo.docs.bin_restored", name))
	if ctx.FormString("back") == "bin" {
		ctx.JSONRedirect(docsBase(ctx) + "/-/bin")
		return
	}
	ctx.JSONRedirect(docsLink(ctx, back))
}

// DocsBinDelete deletes a file in Deleted files for good.
func DocsBinDelete(ctx *context.Context) {
	doc := docsBinFormDoc(ctx)
	if doc == nil {
		return
	}
	if err := anorak_service.PurgeFromBin(ctx, docsDrive(ctx), docsWriter(ctx), doc.ID); err != nil {
		docsJSONError(ctx, err)
		return
	}
	ctx.Flash.Success(ctx.Locale.TrString("repo.docs.bin_purged", doc.Name))
	ctx.JSONRedirect(docsBase(ctx) + "/-/bin")
}

// DocsBinEmpty deletes everything in Deleted files for good.
func DocsBinEmpty(ctx *context.Context) {
	n, err := anorak_service.EmptyBin(ctx, docsDrive(ctx), docsWriter(ctx))
	if err != nil {
		docsJSONError(ctx, err)
		return
	}
	ctx.Flash.Success(ctx.Locale.TrN(n, "repo.docs.bin_emptied_1", "repo.docs.bin_emptied_n", n))
	ctx.JSONRedirect(docsBase(ctx) + "/-/bin")
}

// docsJustDeleted is the delete the Files list offers to undo, from ?deleted=, while it is still in Deleted files.
func docsJustDeleted(ctx *context.Context) {
	id := ctx.FormInt64("deleted")
	if id == 0 || !canWriteDocs(ctx) {
		return
	}
	doc, err := anorak_service.GetBinDoc(ctx, docsDrive(ctx), id)
	if err != nil || doc.DeleteGroup != doc.ID {
		return
	}
	ctx.Data["DocsJustDeleted"] = doc
	ctx.Data["DocsJustDeletedName"] = util.IfZero(doc.DeletedFolder, path.Base(doc.Path().String()))
	ctx.Data["DocsBinDays"] = setting.AnorakDocs.BinDays
}
