// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

// ABOUTME: Renders the multi-project plan summary that is posted as a separate PR comment after the plan output.
// ABOUTME: It lists each project's add/change/destroy counts with a link to its Atlantis job page.
package events

import (
	"github.com/runatlantis/atlantis/server/events/command"
	"github.com/runatlantis/atlantis/server/events/models"
)

type planSummaryRow struct {
	Workspace   string
	RepoRelDir  string
	ProjectName string
	JobURL      string
	Failed      bool
	NoChanges   bool
	Stats       models.PlanSuccessStats
}

type planSummaryData struct {
	Results []planSummaryRow
	commonData
	NumPlansWithChanges   int
	NumPlansWithNoChanges int
	NumPlanFailures       int
	ShowImport            bool
	ShowForget            bool
}

// RenderPlanSummary renders the summary comment for a plan that ran on more
// than one project. It returns an empty string for any other result.
func (m *MarkdownRenderer) RenderPlanSummary(ctx *command.Context, res command.Result, cmd PullCommand) string {
	if cmd.CommandName() != command.Plan || res.Error != nil || res.Failure != "" || len(res.ProjectResults) < 2 {
		return ""
	}

	data := planSummaryData{commonData: m.newCommonData(ctx, res, cmd)}
	for _, result := range res.ProjectResults {
		row := planSummaryRow{
			Workspace:   result.Workspace,
			RepoRelDir:  result.RepoRelDir,
			ProjectName: result.ProjectName,
			JobURL:      result.JobURL,
		}
		// A project counts as planned whenever it has a PlanSuccess, the same
		// rule renderProjectResults uses for the totals line.
		switch {
		case result.PlanSuccess == nil:
			row.Failed = true
			data.NumPlanFailures++
		case result.PlanSuccess.NoChanges():
			row.NoChanges = true
			data.NumPlansWithNoChanges++
		default:
			data.NumPlansWithChanges++
		}
		if result.PlanSuccess != nil {
			row.Stats = result.PlanSuccess.Stats()
		}
		data.ShowImport = data.ShowImport || row.Stats.Import > 0
		data.ShowForget = data.ShowForget || row.Stats.Forget > 0
		data.Results = append(data.Results, row)
	}
	return m.renderTemplateTrimSpace(m.markdownTemplates.Lookup("multiProjectPlanFooter"), data)
}

// hidesAllPlanOutput reports whether hiding unchanged plans leaves the plan
// output comment without any project section. A verbose command still has its
// log to show there.
func (m *MarkdownRenderer) hidesAllPlanOutput(res command.Result, cmd PullCommand) bool {
	if !m.hideUnchangedPlanComments || cmd.IsVerbose() {
		return false
	}
	for _, result := range res.ProjectResults {
		if result.PlanSuccess == nil || !result.PlanSuccess.NoChanges() {
			return false
		}
	}
	return true
}
