// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"slices"
	"strings"

	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/pipeline"

	"xorm.io/builder"
)

// PipelineFile returns the pipeline file the trigger runs when its line is just that one file, empty for an older stage line.
func (t *Trigger) PipelineFile() string { return pipelineFile(t.Stages) }

// HasStageLine reports whether the trigger's stored line names more than one file, which no longer runs.
func (t *Trigger) HasStageLine() bool { return len(slices.Concat(t.Stages...)) > 1 }

// PipelineFile returns the pipeline file a new run runs when its line is just that one file; a stored run keeps PipelinePath.
func (r *Run) PipelineFile() string { return pipelineFile(r.Stages) }

func pipelineFile(stages [][]string) string {
	if len(stages) == 1 && len(stages[0]) == 1 && pipeline.IsPipelinePath(stages[0][0]) {
		return stages[0][0]
	}
	return ""
}

// BackfillRunPipelinePaths fills PipelinePath for runs inserted before it existed, from their stages. Back then only
// files in pipelines/ were pipeline files, and later runs got theirs at insert.
func BackfillRunPipelinePaths(ctx context.Context) error {
	for after := int64(0); ; {
		var runs []*Run
		if err := db.GetEngine(ctx).Where(builder.Gt{"id": after}.And(builder.Eq{"pipeline_path": ""}).And(builder.Like{"stages", "pipelines/"})).
			OrderBy("id").Limit(500).Find(&runs); err != nil {
			return err
		}
		if len(runs) == 0 {
			return nil
		}
		for _, r := range runs {
			after = r.ID
			if r.PipelinePath = r.PipelineFile(); !strings.HasPrefix(r.PipelinePath, "pipelines/") {
				continue
			}
			if _, err := db.GetEngine(ctx).ID(r.ID).Cols("pipeline_path").NoAutoTime().Update(r); err != nil {
				return err
			}
		}
	}
}

// TriggersOfCIRepo returns the triggers, in any repo, that run files of the CI repo.
func TriggersOfCIRepo(ctx context.Context, ciRepoID int64) ([]*Trigger, error) {
	var triggers []*Trigger
	return triggers, db.GetEngine(ctx).Where("ci_repo_id = ?", ciRepoID).OrderBy("id").Find(&triggers)
}

// RepoIDsWithPipelineRuns returns the repos whose non-debug runs ran any of the CI repo's files, kept after their triggers are gone.
func RepoIDsWithPipelineRuns(ctx context.Context, ciRepoID int64, files []string) ([]int64, error) {
	var ids []int64
	if len(files) == 0 {
		return ids, nil
	}
	return ids, db.GetEngine(ctx).Table("branci_run").Distinct("repo_id").
		Where(builder.Eq{"ci_repo_id": ciRepoID, "debug": false}.And(builder.In("pipeline_path", files))).Find(&ids) // as LastPipelineRuns, so debug runs take no place under the cap
}

// LastPipelineRuns returns each file's newest run, debug runs left out, among the given repos' runs.
func LastPipelineRuns(ctx context.Context, ciRepoID int64, files []string, repoIDs []int64) (map[string]*Run, error) {
	last := map[string]*Run{}
	if len(files) == 0 || len(repoIDs) == 0 {
		return last, nil
	}
	var ids []int64
	if err := db.GetEngine(ctx).Table("branci_run").Select("max(id)").
		Where(builder.Eq{"ci_repo_id": ciRepoID, "debug": false}.And(builder.In("pipeline_path", files)).And(builder.In("repo_id", repoIDs))).
		GroupBy("pipeline_path").Find(&ids); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return last, nil
	}
	var runs []*Run
	if err := db.GetEngine(ctx).In("id", ids).Find(&runs); err != nil {
		return nil, err
	}
	for _, r := range runs {
		last[r.PipelinePath] = r
	}
	return last, nil
}

// ListFirstStageRunFiles returns the first stage's files of the runs, in one query.
func ListFirstStageRunFiles(ctx context.Context, runIDs []int64) ([]*RunFile, error) {
	var files []*RunFile
	return files, db.GetEngine(ctx).In("run_id", runIDs).And("stage = 0").Find(&files)
}
