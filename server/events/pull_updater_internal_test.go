// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

// ABOUTME: Tests which PR comments the pull updater posts for a command result.
// ABOUTME: A multi-project plan gets its summary as a separate, last comment.
package events

import (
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
}

func (c *commentRecordingVCSClient) CreateComment(_ logging.SimpleLogging, _ models.Repo, _ int, comment string, _ string) error {
	c.comments = append(c.comments, comment)
	return nil
}

func TestUpdatePull_PlanSummaryComment(t *testing.T) {
	planned := func(dir string) command.ProjectResult {
		return command.ProjectResult{
			RepoRelDir: dir,
			Workspace:  "default",
			ProjectCommandOutput: command.ProjectCommandOutput{
				PlanSuccess: &models.PlanSuccess{TerraformOutput: "Plan: 1 to add, 0 to change, 0 to destroy."},
			},
		}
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
			updater := &PullUpdater{
				VCSClient:        client,
				MarkdownRenderer: NewMarkdownRenderer(false, false, false, false, false, false, "", "atlantis", false, false),
			}
			ctx := &command.Context{
				Log:  logging.NewNoopLogger(t),
				Pull: models.PullRequest{BaseRepo: models.Repo{VCSHost: models.VCSHost{Type: models.Github}}},
			}

			updater.updatePull(ctx, c.cmd, command.Result{ProjectResults: c.results})

			Equals(t, c.expComments, len(client.comments))
			if c.expComments == 2 {
				Assert(t, !strings.Contains(client.comments[0], "Plan Summary"), "plan output should not hold the summary:\n%s", client.comments[0])
				Assert(t, strings.HasPrefix(client.comments[1], "### Plan Summary"), "last comment should be the summary:\n%s", client.comments[1])
			}
		})
	}
}
