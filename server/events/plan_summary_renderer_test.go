// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

// ABOUTME: Tests for the multi-project plan summary comment.
// ABOUTME: Covers the per-project changes table, totals line, apply/unlock hints and when no summary is rendered.
package events_test

import (
	"errors"
	"testing"

	"github.com/runatlantis/atlantis/server/events"
	"github.com/runatlantis/atlantis/server/events/command"
	"github.com/runatlantis/atlantis/server/events/models"
	"github.com/runatlantis/atlantis/server/i18n"
	"github.com/runatlantis/atlantis/server/logging"
	. "github.com/runatlantis/atlantis/testing"
)

func summaryPlanned(dir, output, jobURL string) command.ProjectResult {
	return command.ProjectResult{
		RepoRelDir: dir,
		Workspace:  "qa",
		ProjectCommandOutput: command.ProjectCommandOutput{
			PlanSuccess: &models.PlanSuccess{TerraformOutput: output},
			JobURL:      jobURL,
		},
	}
}

func summaryFailed(dir, jobURL string) command.ProjectResult {
	return command.ProjectResult{
		RepoRelDir:           dir,
		Workspace:            "qa",
		ProjectCommandOutput: command.ProjectCommandOutput{Error: errors.New("plan failed"), JobURL: jobURL},
	}
}

func summaryContext(t *testing.T, host models.VCSHostType) *command.Context {
	return &command.Context{
		Log:  logging.NewNoopLogger(t),
		Pull: models.PullRequest{BaseRepo: models.Repo{VCSHost: models.VCSHost{Type: host}}},
	}
}

const (
	summaryChanges   = "Plan: 0 to add, 1 to change, 0 to destroy."
	summaryNoChanges = "No changes. Your infrastructure matches the configuration."
)

func TestRenderPlanSummary(t *testing.T) {
	cases := []struct {
		description string
		results     []command.ProjectResult
		exp         string
	}{
		{
			"changes, no changes and failure with job links",
			[]command.ProjectResult{
				summaryPlanned("terraform/aws-finance", summaryChanges, "https://atlantis.example.com/jobs/1"),
				summaryPlanned("terraform/aws-eagle", "Plan: 0 to add, 2 to change, 5 to destroy.", "https://atlantis.example.com/jobs/2"),
				summaryPlanned("terraform/aws-bi", summaryNoChanges, "https://atlantis.example.com/jobs/3"),
				summaryFailed("terraform/aws-ds", "https://atlantis.example.com/jobs/4"),
			},
			`### Plan Summary

4 projects, 2 with changes, 1 with no changes, 1 failed

| # | Project | Workspace | Add | Change | Destroy | Plan |
|---|---|---|---|---|---|---|
| 1 | $terraform/aws-finance$ | $qa$ | :white_circle: 0 | :yellow_circle: 1 | :white_circle: 0 | [changes](https://atlantis.example.com/jobs/1) |
| 2 | $terraform/aws-eagle$ | $qa$ | :white_circle: 0 | :yellow_circle: 2 | :red_circle: 5 | [changes](https://atlantis.example.com/jobs/2) |
| 3 | $terraform/aws-bi$ | $qa$ | :white_circle: 0 | :white_circle: 0 | :white_circle: 0 | [no changes](https://atlantis.example.com/jobs/3) |
| 4 | $terraform/aws-ds$ | $qa$ | - | - | - | [**failed**](https://atlantis.example.com/jobs/4) |

* :fast_forward: To **apply** all unapplied plans from this Pull Request, comment:
  $$$shell
  atlantis apply
  $$$
* :put_litter_in_its_place: To **delete** all plans and locks from this Pull Request, comment:
  $$$shell
  atlantis unlock
  $$$`,
		},
		{
			"no job urls, project name, import and forget columns",
			[]command.ProjectResult{
				func() command.ProjectResult {
					r := summaryPlanned("terraform/a", "Plan: 2 to import, 1 to add, 0 to change, 0 to destroy.", "")
					r.ProjectName = "proj-a"
					return r
				}(),
				summaryPlanned("terraform/b", "Plan: 0 to add, 0 to change, 0 to destroy, 3 to forget.", ""),
				summaryFailed("terraform/c", ""),
			},
			`### Plan Summary

3 projects, 2 with changes, 0 with no changes, 1 failed

| # | Project | Workspace | Add | Change | Destroy | Import | Forget | Plan |
|---|---|---|---|---|---|---|---|---|
| 1 | $proj-a$ ($terraform/a$) | $qa$ | :green_circle: 1 | :white_circle: 0 | :white_circle: 0 | **2** | 0 | changes |
| 2 | $terraform/b$ | $qa$ | :white_circle: 0 | :white_circle: 0 | :white_circle: 0 | 0 | **3** | changes |
| 3 | $terraform/c$ | $qa$ | - | - | - | - | - | **failed** |

* :fast_forward: To **apply** all unapplied plans from this Pull Request, comment:
  $$$shell
  atlantis apply
  $$$
* :put_litter_in_its_place: To **delete** all plans and locks from this Pull Request, comment:
  $$$shell
  atlantis unlock
  $$$`,
		},
	}

	r := events.NewMarkdownRenderer(false, false, false, false, false, false, "", "atlantis", false, false)
	for _, c := range cases {
		t.Run(c.description, func(t *testing.T) {
			s := r.RenderPlanSummary(summaryContext(t, models.Github), command.Result{ProjectResults: c.results}, &events.CommentCommand{Name: command.Plan})
			Equals(t, normalize(c.exp), normalize(s))
		})
	}
}

func TestRenderPlanSummary_Hints(t *testing.T) {
	results := []command.ProjectResult{
		summaryPlanned("a", summaryChanges, ""),
		summaryPlanned("b", summaryChanges, ""),
	}
	table := `### Plan Summary

2 projects, 2 with changes, 0 with no changes, 0 failed

| # | Project | Workspace | Add | Change | Destroy | Plan |
|---|---|---|---|---|---|---|
| 1 | $a$ | $qa$ | :white_circle: 0 | :yellow_circle: 1 | :white_circle: 0 | changes |
| 2 | $b$ | $qa$ | :white_circle: 0 | :yellow_circle: 1 | :white_circle: 0 | changes |`

	t.Run("plans deleted hides hints", func(t *testing.T) {
		r := events.NewMarkdownRenderer(false, false, false, false, false, false, "", "atlantis", false, false)
		s := r.RenderPlanSummary(summaryContext(t, models.Github), command.Result{ProjectResults: results, PlansDeleted: true}, &events.CommentCommand{Name: command.Plan})
		Equals(t, normalize(table), normalize(s))
	})

	t.Run("disable apply all hides hints", func(t *testing.T) {
		r := events.NewMarkdownRenderer(false, true, false, false, false, false, "", "atlantis", false, false)
		s := r.RenderPlanSummary(summaryContext(t, models.Github), command.Result{ProjectResults: results}, &events.CommentCommand{Name: command.Plan})
		Equals(t, normalize(table), normalize(s))
	})

	t.Run("gitlab uses merge request wording", func(t *testing.T) {
		r := events.NewMarkdownRenderer(true, false, false, false, false, false, "", "atlantis", false, false)
		s := r.RenderPlanSummary(summaryContext(t, models.Gitlab), command.Result{ProjectResults: results}, &events.CommentCommand{Name: command.Plan})
		Equals(t, normalize(table+`

* :fast_forward: To **apply** all unapplied plans from this Merge Request, comment:
  $$$shell
  atlantis apply
  $$$
* :put_litter_in_its_place: To **delete** all plans and locks from this Merge Request, comment:
  $$$shell
  atlantis unlock
  $$$`), normalize(s))
	})
}

func TestRenderPlanSummary_Spanish(t *testing.T) {
	r := events.NewMarkdownRenderer(false, true, false, false, false, false, "", "atlantis", false, false, i18n.TranslatorConfig{LanguageCode: "es"})
	results := []command.ProjectResult{
		summaryPlanned("a", summaryChanges, "https://atlantis.example.com/jobs/1"),
		summaryPlanned("b", summaryNoChanges, ""),
		summaryFailed("c", ""),
	}
	s := r.RenderPlanSummary(summaryContext(t, models.Github), command.Result{ProjectResults: results}, &events.CommentCommand{Name: command.Plan})
	Equals(t, normalize(`### Resumen del plan

3 proyectos, 1 con cambios, 1 sin cambios, 1 fallidos

| # | Proyecto | Espacio de trabajo | Añadir | Cambiar | Destruir | Plan |
|---|---|---|---|---|---|---|
| 1 | $a$ | $qa$ | :white_circle: 0 | :yellow_circle: 1 | :white_circle: 0 | [cambios](https://atlantis.example.com/jobs/1) |
| 2 | $b$ | $qa$ | :white_circle: 0 | :white_circle: 0 | :white_circle: 0 | sin cambios |
| 3 | $c$ | $qa$ | - | - | - | **fallido** |`), normalize(s))
}

func TestRenderPlanSummary_NotRendered(t *testing.T) {
	two := []command.ProjectResult{summaryPlanned("a", summaryChanges, ""), summaryPlanned("b", summaryChanges, "")}
	cases := []struct {
		description string
		res         command.Result
		cmd         events.PullCommand
	}{
		{"single project", command.Result{ProjectResults: two[:1]}, &events.CommentCommand{Name: command.Plan}},
		{"no projects", command.Result{}, events.AutoplanCommand{}},
		{"apply command", command.Result{ProjectResults: two}, &events.CommentCommand{Name: command.Apply}},
		{"command error", command.Result{Error: errors.New("boom")}, &events.CommentCommand{Name: command.Plan}},
		{"command failure", command.Result{Failure: "nope"}, events.AutoplanCommand{}},
	}
	r := events.NewMarkdownRenderer(false, false, false, false, false, false, "", "atlantis", false, false)
	for _, c := range cases {
		t.Run(c.description, func(t *testing.T) {
			Equals(t, "", r.RenderPlanSummary(summaryContext(t, models.Github), c.res, c.cmd))
		})
	}
}

func TestRenderPlanSummary_Autoplan(t *testing.T) {
	r := events.NewMarkdownRenderer(false, false, false, false, false, false, "", "atlantis", false, false)
	two := []command.ProjectResult{summaryPlanned("a", summaryChanges, ""), summaryPlanned("b", summaryChanges, "")}
	s := r.RenderPlanSummary(summaryContext(t, models.Github), command.Result{ProjectResults: two}, events.AutoplanCommand{})
	Assert(t, len(s) > 0 && normalize(s)[:len("### Plan Summary")] == "### Plan Summary", "expected summary, got:\n%s", s)
}
