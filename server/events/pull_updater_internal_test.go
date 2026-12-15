// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

// ABOUTME: Tests which PR comments the pull updater posts for a command result.
// ABOUTME: A multi-project plan gets its summary as a separate, last comment.
package events

import (
	"errors"
	"strings"
	"testing"

	"github.com/runatlantis/atlantis/server/events/command"
	"github.com/runatlantis/atlantis/server/events/models"
	"github.com/runatlantis/atlantis/server/events/vcs"
	"github.com/runatlantis/atlantis/server/logging"
	. "github.com/runatlantis/atlantis/testing"
)

type commentRecordingVCSClient struct {
	*vcs.NotConfiguredVCSClient
	comments []string
	err      error
}

func (c *commentRecordingVCSClient) CreateComment(_ logging.SimpleLogging, _ models.Repo, _ int, comment string, _ string) error {
	c.comments = append(c.comments, comment)
	return c.err
}

func plannedResult(dir string, terraformOutput string) command.ProjectResult {
	return command.ProjectResult{
		RepoRelDir: dir,
		Workspace:  "default",
		ProjectCommandOutput: command.ProjectCommandOutput{
			PlanSuccess: &models.PlanSuccess{TerraformOutput: terraformOutput},
		},
	}
}

func newTestPullUpdater(client vcs.Client, hideUnchangedPlanComments bool) *PullUpdater {
	return &PullUpdater{
		VCSClient:        client,
		MarkdownRenderer: NewMarkdownRenderer(false, false, false, false, false, false, "", "atlantis", hideUnchangedPlanComments, false),
	}
}

func newTestPullContext(t *testing.T) *command.Context {
	return &command.Context{
		Log:  logging.NewNoopLogger(t),
		Pull: models.PullRequest{BaseRepo: models.Repo{VCSHost: models.VCSHost{Type: models.Github}}},
	}
}

func TestUpdatePull_PlanSummaryComment(t *testing.T) {
	planned := func(dir string) command.ProjectResult {
		return plannedResult(dir, "Plan: 1 to add, 0 to change, 0 to destroy.")
	}
	cases := []struct {
		description string
		cmd         PullCommand
		results     []command.ProjectResult
		expComments int
	}{
		{"multi-project autoplan", AutoplanCommand{}, []command.ProjectResult{planned("a"), planned("b")}, 2},
		{"multi-project plan", &CommentCommand{Name: command.Plan}, []command.ProjectResult{planned("a"), planned("b")}, 2},
		{"single-project plan", &CommentCommand{Name: command.Plan}, []command.ProjectResult{planned("a")}, 1},
		{"multi-project apply", &CommentCommand{Name: command.Apply}, []command.ProjectResult{
			{RepoRelDir: "a", Workspace: "default", ProjectCommandOutput: command.ProjectCommandOutput{ApplySuccess: "ok"}},
			{RepoRelDir: "b", Workspace: "default", ProjectCommandOutput: command.ProjectCommandOutput{ApplySuccess: "ok"}},
		}, 1},
	}
	for _, c := range cases {
		t.Run(c.description, func(t *testing.T) {
			client := &commentRecordingVCSClient{NotConfiguredVCSClient: &vcs.NotConfiguredVCSClient{Host: models.Github}}
			updater := newTestPullUpdater(client, false)

			updater.updatePull(newTestPullContext(t), c.cmd, command.Result{ProjectResults: c.results})

			Equals(t, c.expComments, len(client.comments))
			if c.expComments == 2 {
				Assert(t, !strings.Contains(client.comments[0], "Plan Summary"), "plan output should not hold the summary:\n%s", client.comments[0])
				Assert(t, strings.HasPrefix(client.comments[1], "### Plan Summary"), "last comment should be the summary:\n%s", client.comments[1])
			}
		})
	}
}

func TestUpdatePull_HideUnchangedPlanComments(t *testing.T) {
	changed := plannedResult("a", "Plan: 1 to add, 0 to change, 0 to destroy.")
	unchanged := func(dir string) command.ProjectResult {
		return plannedResult(dir, "No changes. Infrastructure is up-to-date.")
	}
	cases := []struct {
		description string
		cmd         PullCommand
		results     []command.ProjectResult
		expComments int
	}{
		{"all plans unchanged posts only the summary", &CommentCommand{Name: command.Plan}, []command.ProjectResult{unchanged("a"), unchanged("b")}, 1},
		{"some plans changed posts output and summary", &CommentCommand{Name: command.Plan}, []command.ProjectResult{changed, unchanged("b")}, 2},
		{"verbose keeps the output comment for its log", &CommentCommand{Name: command.Plan, Verbose: true}, []command.ProjectResult{unchanged("a"), unchanged("b")}, 2},
	}
	for _, c := range cases {
		t.Run(c.description, func(t *testing.T) {
			client := &commentRecordingVCSClient{NotConfiguredVCSClient: &vcs.NotConfiguredVCSClient{Host: models.Github}}
			updater := newTestPullUpdater(client, true)

			updater.updatePull(newTestPullContext(t), c.cmd, command.Result{ProjectResults: c.results})

			Equals(t, c.expComments, len(client.comments))
			last := client.comments[len(client.comments)-1]
			Assert(t, strings.HasPrefix(last, "### Plan Summary"), "last comment should be the summary:\n%s", last)
		})
	}
}

func TestUpdatePull_NoPlanSummaryWhenPlanOutputCommentFails(t *testing.T) {
	client := &commentRecordingVCSClient{
		NotConfiguredVCSClient: &vcs.NotConfiguredVCSClient{Host: models.Github},
		err:                    errors.New("comment rejected"),
	}
	updater := newTestPullUpdater(client, false)
	results := []command.ProjectResult{
		plannedResult("a", "Plan: 1 to add, 0 to change, 0 to destroy."),
		plannedResult("b", "Plan: 1 to add, 0 to change, 0 to destroy."),
	}

	updater.updatePull(newTestPullContext(t), &CommentCommand{Name: command.Plan}, command.Result{ProjectResults: results})

	Equals(t, 1, len(client.comments))
	Assert(t, !strings.Contains(client.comments[0], "Plan Summary"), "summary should not be posted:\n%s", client.comments[0])
}
