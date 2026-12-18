// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/runatlantis/atlantis/server/events/command"
	"github.com/runatlantis/atlantis/server/events/models"
	"github.com/runatlantis/atlantis/server/logging"
	. "github.com/runatlantis/atlantis/testing"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	tally "github.com/uber-go/tally/v4"
)

func makeProjectContext(name string) command.ProjectContext {
	return command.ProjectContext{
		CommandName: command.Plan,
		ProjectName: name,
		RepoRelDir:  name,
		Workspace:   "default",
	}
}

func successRunner(_ command.ProjectContext) command.ProjectCommandOutput {
	return command.ProjectCommandOutput{PlanSuccess: &models.PlanSuccess{}}
}

func TestRunProjectCmdsParallel_AllComplete(t *testing.T) {
	cmds := []command.ProjectContext{
		makeProjectContext("p1"),
		makeProjectContext("p2"),
		makeProjectContext("p3"),
	}

	result := runProjectCmdsParallel(cmds, successRunner, 3, context.Background())

	require.Len(t, result.ProjectResults, 3)
	assert.False(t, result.HasErrors())
}

func TestRunProjectCmdsParallel_CancelledBeforeExecution(t *testing.T) {
	tracker := NewCancellationTracker()
	pull := models.PullRequest{Num: 1}
	runCtx, endRun, _ := tracker.Start(pull, command.Plan)
	defer endRun()
	tracker.Cancel(pull, ErrCancelledByCommand)

	cmds := []command.ProjectContext{
		makeProjectContext("p1"),
		makeProjectContext("p2"),
		makeProjectContext("p3"),
	}

	result := runProjectCmdsParallel(cmds, successRunner, 3, runCtx)

	require.Len(t, result.ProjectResults, 3)
	for _, r := range result.ProjectResults {
		// it was directly cancelled before execution, so all results should be cancelled
		require.Error(t, r.Error)
		assert.Contains(t, r.Error.Error(), "cancelled")
	}
}

// TestRunProjectCmdsParallel_CancelledWhileExceedingPoolSize verifies the bug fix for
// https://github.com/runatlantis/atlantis/pull/5813#issuecomment-3893031969:
// When the number of commands exceeds the pool size, commands queued behind a full pool
// must be cancelled rather than left waiting indefinitely.
//
// Block both workers until cancellation, so queued commands must observe the
// cancellation after acquiring a pool slot.
func TestRunProjectCmdsParallel_CancelledWhileExceedingPoolSize(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const poolSize = 2
		tracker := NewCancellationTracker()
		pull := models.PullRequest{Num: 1}
		runCtx, endRun, _ := tracker.Start(pull, command.Plan)
		defer endRun()
		started := make(chan string, poolSize)
		release := make(chan struct{})
		cancelAndRelease := sync.OnceFunc(func() {
			tracker.Cancel(pull, ErrCancelledByCommand)
			close(release)
		})
		defer cancelAndRelease()
		runner := func(ctx command.ProjectContext) command.ProjectCommandOutput {
			started <- ctx.ProjectName
			<-release
			return command.ProjectCommandOutput{}
		}
		cmds := []command.ProjectContext{
			makeProjectContext("p1"),
			makeProjectContext("p2"),
			makeProjectContext("p3"),
			makeProjectContext("p4"),
			makeProjectContext("p5"),
		}
		finished := make(chan command.Result, 1)
		go func() {
			finished <- runProjectCmdsParallel(cmds, runner, poolSize, runCtx)
		}()

		require.ElementsMatch(t, []string{"p1", "p2"}, []string{<-started, <-started})
		// Both workers and the submission waiting for a pool slot must be blocked.
		synctest.Wait()
		cancelAndRelease()
		result := <-finished

		require.Len(t, result.ProjectResults, len(cmds))
		var completed, cancelled []string
		for _, r := range result.ProjectResults {
			if r.Error != nil {
				assert.Contains(t, r.Error.Error(), "cancelled")
				cancelled = append(cancelled, r.ProjectName)
			} else {
				completed = append(completed, r.ProjectName)
			}
		}
		assert.ElementsMatch(t, []string{"p1", "p2"}, completed)
		assert.ElementsMatch(t, []string{"p3", "p4", "p5"}, cancelled)
	})
}

func TestRunProjectCmds_Sequential(t *testing.T) {
	order := make([]string, 0)
	var mu sync.Mutex

	orderedRunner := func(cmd command.ProjectContext) command.ProjectCommandOutput {
		mu.Lock()
		order = append(order, cmd.ProjectName)
		mu.Unlock()
		return command.ProjectCommandOutput{}
	}

	cmds := []command.ProjectContext{
		makeProjectContext("p1"),
		makeProjectContext("p2"),
		makeProjectContext("p3"),
	}

	result := runProjectCmds(cmds, orderedRunner)

	require.Len(t, result.ProjectResults, 3)
	assert.Equal(t, []string{"p1", "p2", "p3"}, order)
}

func TestRunProjectCmdsParallelInOrder_RunsGroupConcurrently(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := make(chan string, 2)
		release := make(chan struct{})
		runner := func(ctx command.ProjectContext) command.ProjectCommandOutput {
			started <- ctx.ProjectName
			<-release
			return command.ProjectCommandOutput{PlanSuccess: &models.PlanSuccess{}}
		}
		cmds := []command.ProjectContext{makeProjectContext("p1"), makeProjectContext("p2")}
		finished := make(chan command.Result, 1)
		go func() {
			finished <- RunProjectCmdsParallelInOrder(logging.NewNoopLogger(t), cmds, runner, 2)
		}()

		require.ElementsMatch(t, []string{"p1", "p2"}, []string{<-started, <-started})
		close(release)
		result := <-finished

		require.Len(t, result.ProjectResults, 2)
		assert.False(t, result.HasErrors())
	})
}

func TestRunProjectCmdsParallelInOrder_RespectsPoolSize(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const poolSize = 2
		started := make(chan string, 4)
		release := make(chan struct{})
		runner := func(ctx command.ProjectContext) command.ProjectCommandOutput {
			started <- ctx.ProjectName
			<-release
			return command.ProjectCommandOutput{}
		}
		cmds := []command.ProjectContext{
			makeProjectContext("p1"),
			makeProjectContext("p2"),
			makeProjectContext("p3"),
			makeProjectContext("p4"),
		}
		finished := make(chan command.Result, 1)
		go func() {
			finished <- RunProjectCmdsParallelInOrder(logging.NewNoopLogger(t), cmds, runner, poolSize)
		}()

		synctest.Wait()
		assert.Len(t, started, poolSize)
		close(release)
		result := <-finished

		require.Len(t, result.ProjectResults, len(cmds))
	})
}

func TestRunProjectCmdsParallelInOrder_WaitsForEarlierGroups(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := make(chan string, 3)
		release := map[string]chan struct{}{"p1": make(chan struct{}), "p2": make(chan struct{}), "p3": make(chan struct{})}
		runner := func(ctx command.ProjectContext) command.ProjectCommandOutput {
			started <- ctx.ProjectName
			<-release[ctx.ProjectName]
			return command.ProjectCommandOutput{}
		}
		cmds := []command.ProjectContext{
			{CommandName: command.Plan, ProjectName: "p1", ExecutionOrderGroup: 0},
			{CommandName: command.Plan, ProjectName: "p2", ExecutionOrderGroup: 1},
			{CommandName: command.Plan, ProjectName: "p3", ExecutionOrderGroup: 1},
		}
		finished := make(chan command.Result, 1)
		go func() {
			finished <- RunProjectCmdsParallelInOrder(logging.NewNoopLogger(t), cmds, runner, 3)
		}()

		Equals(t, "p1", <-started)
		synctest.Wait()
		assert.Empty(t, started, "group 1 must not start while group 0 runs")

		close(release["p1"])
		require.ElementsMatch(t, []string{"p2", "p3"}, []string{<-started, <-started})
		close(release["p2"])
		close(release["p3"])
		<-finished
	})
}

func TestRunProjectCmdsParallelInOrder_ReturnsResultsInCmdsOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p2Done := make(chan struct{})
		runner := func(ctx command.ProjectContext) command.ProjectCommandOutput {
			if ctx.ProjectName == "p1" {
				<-p2Done
			} else {
				close(p2Done)
			}
			return command.ProjectCommandOutput{}
		}
		cmds := []command.ProjectContext{makeProjectContext("p1"), makeProjectContext("p2")}

		result := RunProjectCmdsParallelInOrder(logging.NewNoopLogger(t), cmds, runner, 2)

		require.Len(t, result.ProjectResults, 2)
		Equals(t, "p1", result.ProjectResults[0].ProjectName)
		Equals(t, "p2", result.ProjectResults[1].ProjectName)
	})
}

func TestRunProjectCmdsParallelInOrder_AbortsAfterFailedGroup(t *testing.T) {
	cases := []struct {
		name     string
		abort    bool
		expRuns  []string
		expError string
	}{
		{name: "aborts when set", abort: true, expRuns: []string{"p1"}, expError: "skipped because an earlier execution order group failed"},
		{name: "keeps going otherwise", expRuns: []string{"p1", "p2", "p3"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var mu sync.Mutex
			var ran []string
			runner := func(ctx command.ProjectContext) command.ProjectCommandOutput {
				mu.Lock()
				ran = append(ran, ctx.ProjectName)
				mu.Unlock()
				return command.ProjectCommandOutput{Error: errors.New("plan failed")}
			}
			cmds := []command.ProjectContext{
				{CommandName: command.Plan, ProjectName: "p1", ExecutionOrderGroup: 0, AbortOnExecutionOrderFail: c.abort},
				{CommandName: command.Plan, ProjectName: "p2", ExecutionOrderGroup: 1},
				{CommandName: command.Plan, ProjectName: "p3", ExecutionOrderGroup: 2},
			}

			result := RunProjectCmdsParallelInOrder(logging.NewNoopLogger(t), cmds, runner, 2)

			Equals(t, c.expRuns, ran)
			require.Len(t, result.ProjectResults, len(cmds))
			for i, res := range result.ProjectResults {
				Equals(t, cmds[i].ProjectName, res.ProjectName)
				Assert(t, res.Error != nil, "expected an error for %s", res.ProjectName)
			}
			if c.expError != "" {
				Equals(t, c.expError, result.ProjectResults[1].Error.Error())
				Equals(t, c.expError, result.ProjectResults[2].Error.Error())
			}
		})
	}
}

func TestRunProjectCmdsParallelInOrder_RecoversFromPanic(t *testing.T) {
	runner := func(ctx command.ProjectContext) command.ProjectCommandOutput {
		if ctx.ProjectName == "p1" {
			panic("boom")
		}
		return command.ProjectCommandOutput{PlanSuccess: &models.PlanSuccess{}}
	}
	cmds := []command.ProjectContext{makeProjectContext("p1"), makeProjectContext("p2")}

	result := RunProjectCmdsParallelInOrder(logging.NewNoopLogger(t), cmds, runner, 2)

	require.Len(t, result.ProjectResults, 2)
	Equals(t, "p1", result.ProjectResults[0].ProjectName)
	Equals(t, "panic: boom", result.ProjectResults[0].Error.Error())
	assert.NoError(t, result.ProjectResults[1].Error)
}

func TestSplitByExecutionOrderGroup(t *testing.T) {
	cmds := []command.ProjectContext{
		{ProjectName: "a", ExecutionOrderGroup: 1},
		{ProjectName: "b", ExecutionOrderGroup: 0},
		{ProjectName: "c", ExecutionOrderGroup: 1},
		{ProjectName: "d", ExecutionOrderGroup: 2},
	}

	groups := splitByExecutionOrderGroup(cmds)

	require.Len(t, groups, 3)
	assert.Len(t, groups[0], 1)
	assert.Equal(t, "b", groups[0][0].ProjectName)
	assert.Len(t, groups[1], 2)
	assert.Len(t, groups[2], 1)
	assert.Equal(t, "d", groups[2][0].ProjectName)
}

func TestPrepareExecutionGroups_SingleGroupNonParallel(t *testing.T) {
	cmds := []command.ProjectContext{
		makeProjectContext("p1"),
		makeProjectContext("p2"),
	}

	groups := prepareExecutionGroups(cmds, false)

	assert.Len(t, groups, 2, "non-parallel single group should be split into individual groups")
	for _, g := range groups {
		assert.Len(t, g, 1)
	}
}

func TestPrepareExecutionGroups_SingleGroupParallel(t *testing.T) {
	cmds := []command.ProjectContext{
		makeProjectContext("p1"),
		makeProjectContext("p2"),
	}

	groups := prepareExecutionGroups(cmds, true)

	assert.Len(t, groups, 1, "parallel single group should stay as one group")
	assert.Len(t, groups[0], 2)
}

func TestPrepareExecutionGroups_MultipleGroups(t *testing.T) {
	cmds := []command.ProjectContext{
		{ProjectName: "p1", ExecutionOrderGroup: 0},
		{ProjectName: "p2", ExecutionOrderGroup: 1},
	}

	groups := prepareExecutionGroups(cmds, false)

	assert.Len(t, groups, 2, "multiple execution order groups should always be preserved")
}

func makeCtx(t *testing.T, pull models.PullRequest) *command.Context {
	t.Helper()
	return &command.Context{
		Log:   logging.NewNoopLogger(t),
		Pull:  pull,
		Scope: tally.NoopScope,
	}
}

func TestRunProjectCmdsWithCancellation_NoCancellation(t *testing.T) {
	pull := models.PullRequest{Num: 1}
	ctx := makeCtx(t, pull)

	cmds := []command.ProjectContext{
		makeProjectContext("p1"),
		makeProjectContext("p2"),
	}

	result := runProjectCmdsWithCancellation(ctx, context.Background(), cmds, 2, false, successRunner)

	require.Len(t, result.ProjectResults, 2)
	assert.False(t, result.HasErrors())
}

func TestRunProjectCmdsWithCancellation_ParallelPlanAndApplyRunConcurrently(t *testing.T) {
	for _, cmdName := range []command.Name{command.Plan, command.Apply} {
		t.Run(cmdName.String(), func(t *testing.T) {
			pull := models.PullRequest{Num: 4}
			ctx := makeCtx(t, pull)
			release := make(chan struct{})
			var releaseOnce sync.Once
			t.Cleanup(func() {
				releaseOnce.Do(func() {
					close(release)
				})
			})

			entered := make(chan string, 2)
			completed := make(chan string, 2)
			resultCh := make(chan command.Result, 1)

			cmds := []command.ProjectContext{
				makeProjectContext("p1"),
				makeProjectContext("p2"),
			}
			for i := range cmds {
				cmds[i].CommandName = cmdName
			}

			blockingRunner := func(cmd command.ProjectContext) command.ProjectCommandOutput {
				entered <- cmd.ProjectName
				<-release
				completed <- cmd.ProjectName

				if cmd.CommandName == command.Apply {
					return command.ProjectCommandOutput{ApplySuccess: "success"}
				}
				return command.ProjectCommandOutput{PlanSuccess: &models.PlanSuccess{}}
			}

			go func() {
				resultCh <- runProjectCmdsWithCancellation(ctx, context.Background(), cmds, 2, true, blockingRunner)
			}()

			enteredProjects := map[string]bool{}
			for len(enteredProjects) < 2 {
				select {
				case projectName := <-entered:
					enteredProjects[projectName] = true
				case <-time.After(2 * time.Second):
					t.Fatalf("timed out waiting for both %s projects to enter execution; entered=%v", cmdName.String(), enteredProjects)
				}
			}

			select {
			case projectName := <-completed:
				t.Fatalf("%s project %q completed before release", cmdName.String(), projectName)
			default:
			}

			releaseOnce.Do(func() {
				close(release)
			})

			var result command.Result
			select {
			case result = <-resultCh:
			case <-time.After(2 * time.Second):
				t.Fatalf("timed out waiting for %s result after release", cmdName.String())
			}

			require.Len(t, result.ProjectResults, 2)
			assert.False(t, result.HasErrors())
			for _, projectName := range []string{"p1", "p2"} {
				projectResult := findResult(result, projectName)
				require.NotNil(t, projectResult)
				require.NoError(t, projectResult.Error)
			}
		})
	}
}

func TestRunProjectCmdsWithCancellation_CancelBetweenGroups(t *testing.T) {
	tracker := NewCancellationTracker()
	pull := models.PullRequest{Num: 2}
	ctx := makeCtx(t, pull)
	runCtx, endRun, _ := tracker.Start(pull, command.Plan)
	defer endRun()

	cmds := []command.ProjectContext{
		{CommandName: command.Plan, ProjectName: "p1", RepoRelDir: "p1", Workspace: "default", ExecutionOrderGroup: 0},
		{CommandName: command.Plan, ProjectName: "p2", RepoRelDir: "p2", Workspace: "default", ExecutionOrderGroup: 1},
		{CommandName: command.Plan, ProjectName: "p3", RepoRelDir: "p3", Workspace: "default", ExecutionOrderGroup: 1},
	}

	cancellingRunner := func(cmd command.ProjectContext) command.ProjectCommandOutput {
		if cmd.ProjectName == "p1" {
			tracker.Cancel(pull, ErrCancelledByUnlock)
		}
		return command.ProjectCommandOutput{}
	}

	result := runProjectCmdsWithCancellation(ctx, runCtx, cmds, 2, true, cancellingRunner)

	require.Len(t, result.ProjectResults, 3)

	p1Result := findResult(result, "p1")
	require.NotNil(t, p1Result)
	require.NoError(t, p1Result.Error)

	p2Result := findResult(result, "p2")
	require.NotNil(t, p2Result)
	require.Error(t, p2Result.Error)
	assert.Contains(t, p2Result.Error.Error(), "cancelled")

	p3Result := findResult(result, "p3")
	require.NotNil(t, p3Result)
	require.ErrorIs(t, p3Result.Error, ErrCancelledByUnlock)
}

func TestRunProjectCmdsWithCancellation_CancelledBeforeFirstGroup(t *testing.T) {
	tracker := NewCancellationTracker()
	pull := models.PullRequest{Num: 3}
	ctx := makeCtx(t, pull)
	runCtx, endRun, _ := tracker.Start(pull, command.Plan)
	defer endRun()
	tracker.Cancel(pull, ErrCancelledByUnlock)

	ran := false
	runner := func(command.ProjectContext) command.ProjectCommandOutput {
		ran = true
		return command.ProjectCommandOutput{}
	}
	result := runProjectCmdsWithCancellation(ctx, runCtx, []command.ProjectContext{makeProjectContext("p1")}, 2, false, runner)

	assert.False(t, ran)
	require.Len(t, result.ProjectResults, 1)
	require.ErrorIs(t, result.ProjectResults[0].Error, ErrCancelledByUnlock)
}

func TestRunProjectCmdsWithCancellation_InterruptSetOnlyForPlans(t *testing.T) {
	pull := models.PullRequest{Num: 5}
	ctx := makeCtx(t, pull)
	runCtx := context.Background()

	for _, tc := range []struct {
		cmdName       command.Name
		wantInterrupt bool
	}{
		{command.Plan, true},
		{command.Apply, false},
	} {
		t.Run(tc.cmdName.String(), func(t *testing.T) {
			cmds := []command.ProjectContext{makeProjectContext("p1")}
			cmds[0].CommandName = tc.cmdName
			var got context.Context
			runner := func(cmd command.ProjectContext) command.ProjectCommandOutput {
				got = cmd.Interrupt
				return command.ProjectCommandOutput{}
			}

			runProjectCmdsWithCancellation(ctx, runCtx, cmds, 1, false, runner)

			assert.Equal(t, tc.wantInterrupt, got != nil)
			assert.Nil(t, cmds[0].Interrupt, "caller's project commands must not be modified")
		})
	}
}

func TestCreateCancelledResults(t *testing.T) {
	groups := [][]command.ProjectContext{
		{
			{CommandName: command.Plan, ProjectName: "p1", RepoRelDir: "dir1", Workspace: "ws1"},
			{CommandName: command.Plan, ProjectName: "p2", RepoRelDir: "dir2", Workspace: "ws2"},
		},
		{
			{CommandName: command.Plan, ProjectName: "p3", RepoRelDir: "dir3", Workspace: "ws3"},
		},
	}

	results := createCancelledResults(groups, ErrCancelledByCommand)

	require.Len(t, results, 3)
	for _, r := range results {
		require.ErrorIs(t, r.Error, ErrCancelledByCommand)
	}

	assert.Equal(t, "p1", results[0].ProjectName)
	assert.Equal(t, "dir1", results[0].RepoRelDir)
	assert.Equal(t, "ws1", results[0].Workspace)
	assert.Equal(t, "p3", results[2].ProjectName)
	assert.Equal(t, "dir3", results[2].RepoRelDir)
	assert.Equal(t, "ws3", results[2].Workspace)
}

func findResult(result command.Result, projectName string) *command.ProjectResult {
	for i := range result.ProjectResults {
		if result.ProjectResults[i].ProjectName == projectName {
			return &result.ProjectResults[i]
		}
	}
	return nil
}

func TestRunProjectCmdsWithCancellation_UpdatesPullStatusBetweenGroups(t *testing.T) {
	logger := logging.NewNoopLogger(t)
	ctx := &command.Context{
		Log: logger,
		PullStatus: &models.PullStatus{
			Projects: []models.ProjectStatus{
				{
					Workspace:   "default",
					RepoRelDir:  "project1",
					ProjectName: "project1",
					Status:      models.PlannedPlanStatus,
				},
			},
		},
	}

	projectCmds := []command.ProjectContext{
		{
			CommandName:         command.Apply,
			Workspace:           "default",
			RepoRelDir:          "project1",
			ProjectName:         "project1",
			ExecutionOrderGroup: 0,
		},
		{
			CommandName:         command.Apply,
			Workspace:           "default",
			RepoRelDir:          "project2",
			ProjectName:         "project2",
			ExecutionOrderGroup: 1,
			DependsOn:           []string{"project1"},
			PullStatus:          ctx.PullStatus,
		},
	}

	runnerFunc := func(projCtx command.ProjectContext) command.ProjectCommandOutput {
		// before group 1 runs, project1 from group 0 should be in PullStatus with AppliedPlanStatus
		if projCtx.ExecutionOrderGroup == 1 {
			found := false
			for _, proj := range ctx.PullStatus.Projects {
				if proj.ProjectName == "project1" {
					found = true
					Equals(t, models.AppliedPlanStatus, proj.Status)
				}
			}
			Assert(t, found, "dependant project1 should be in PullStatus before ExecutionOrderGroup 1 runs")
		}
		return command.ProjectCommandOutput{
			ApplySuccess: "success",
		}
	}

	result := runProjectCmdsWithCancellation(
		ctx,
		context.Background(),
		projectCmds,
		1,
		false,
		runnerFunc,
	)

	// Verify both projects ran
	Assert(t, len(result.ProjectResults) == 2, "expected 2 project results, got %d", len(result.ProjectResults))
}

// setParallelGlobalLimitForTest sets the server-wide limit for one test. Call
// it inside the synctest bubble that uses it.
func setParallelGlobalLimitForTest(t *testing.T, limit int) {
	SetParallelGlobalLimit(limit)
	t.Cleanup(func() { SetParallelGlobalLimit(0) })
}

func TestParallelGlobalLimit_CapsProjectsAcrossCommands(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const globalLimit = 3
		setParallelGlobalLimitForTest(t, globalLimit)
		var mu sync.Mutex
		running, maxRunning := 0, 0
		release := make(chan struct{})
		runner := func(_ command.ProjectContext) command.ProjectCommandOutput {
			mu.Lock()
			running++
			maxRunning = max(maxRunning, running)
			mu.Unlock()
			<-release
			mu.Lock()
			running--
			mu.Unlock()
			return command.ProjectCommandOutput{PlanSuccess: &models.PlanSuccess{}}
		}
		finished := make(chan command.Result, 2)
		for _, pull := range []string{"a", "b"} {
			cmds := []command.ProjectContext{
				makeProjectContext(pull + "1"),
				makeProjectContext(pull + "2"),
				makeProjectContext(pull + "3"),
			}
			go func() {
				finished <- runProjectCmdsParallel(cmds, runner, len(cmds), context.Background())
			}()
		}

		synctest.Wait()
		mu.Lock()
		assert.Equal(t, globalLimit, running, "projects running while the limit is reached")
		mu.Unlock()
		close(release)
		for range 2 {
			result := <-finished
			require.Len(t, result.ProjectResults, 3)
			assert.False(t, result.HasErrors())
		}
		assert.Equal(t, globalLimit, maxRunning)
	})
}

func TestParallelGlobalLimit_ZeroMeansNoLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		setParallelGlobalLimitForTest(t, 0)
		started := make(chan string, 4)
		release := make(chan struct{})
		runner := func(ctx command.ProjectContext) command.ProjectCommandOutput {
			started <- ctx.ProjectName
			<-release
			return command.ProjectCommandOutput{}
		}
		cmds := []command.ProjectContext{
			makeProjectContext("p1"),
			makeProjectContext("p2"),
			makeProjectContext("p3"),
			makeProjectContext("p4"),
		}
		finished := make(chan command.Result, 1)
		go func() {
			finished <- runProjectCmdsParallel(cmds, runner, len(cmds), context.Background())
		}()

		synctest.Wait()
		assert.Len(t, started, len(cmds))
		close(release)
		require.Len(t, (<-finished).ProjectResults, len(cmds))
	})
}

func TestParallelGlobalLimit_CancelledWhileWaitingForSlot(t *testing.T) {
	for _, cmdName := range []command.Name{command.Plan, command.Apply} {
		t.Run(cmdName.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				setParallelGlobalLimitForTest(t, 1)
				// Another pull request holds the only slot.
				release := make(chan struct{})
				holder := func(_ command.ProjectContext) command.ProjectCommandOutput {
					<-release
					return command.ProjectCommandOutput{}
				}
				holderDone := make(chan command.ProjectResult, 1)
				go func() { holderDone <- RunOneProjectCmd(holder, makeProjectContext("other")) }()
				synctest.Wait()

				tracker := NewCancellationTracker()
				pull := models.PullRequest{Num: 1}
				runCtx, endRun, _ := tracker.Start(pull, cmdName)
				defer endRun()
				var called []string
				runner := func(ctx command.ProjectContext) command.ProjectCommandOutput {
					called = append(called, ctx.ProjectName)
					return command.ProjectCommandOutput{}
				}
				cmds := []command.ProjectContext{makeProjectContext("p1")}
				cmds[0].CommandName = cmdName
				finished := make(chan command.Result, 1)
				go func() {
					finished <- runProjectCmdsWithCancellation(makeCtx(t, pull), runCtx, cmds, 1, false, runner)
				}()
				synctest.Wait()

				tracker.Cancel(pull, ErrCancelledByCommand)
				result := <-finished

				require.Len(t, result.ProjectResults, 1)
				assert.ErrorIs(t, result.ProjectResults[0].Error, ErrCancelledByCommand)
				assert.Equal(t, "p1", result.ProjectResults[0].ProjectName)
				assert.Empty(t, called, "a project cancelled while waiting must not run")

				close(release)
				<-holderDone
				// The cancelled project took no slot: the next project runs at once.
				res := RunOneProjectCmd(successRunner, makeProjectContext("next"))
				assert.NoError(t, res.Error)
			})
		})
	}
}

func TestParallelGlobalLimit_SupersededPlanFreesSlotsForNewCommit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		setParallelGlobalLimitForTest(t, 1)
		tracker := NewCancellationTracker()
		oldPull := models.PullRequest{Num: 1, HeadCommit: "aaaaaaa"}
		newPull := models.PullRequest{Num: 1, HeadCommit: "bbbbbbb"}
		var mu sync.Mutex
		var ran []string
		record := func(name string) {
			mu.Lock()
			ran = append(ran, name)
			mu.Unlock()
		}
		// Like terraform, an old plan runs until it is interrupted.
		oldRunner := func(ctx command.ProjectContext) command.ProjectCommandOutput {
			record(ctx.ProjectName)
			<-ctx.Interrupt.Done()
			return command.ProjectCommandOutput{Error: context.Cause(ctx.Interrupt)}
		}
		newRunner := func(ctx command.ProjectContext) command.ProjectCommandOutput {
			record(ctx.ProjectName)
			return command.ProjectCommandOutput{PlanSuccess: &models.PlanSuccess{}}
		}
		cmds := func(prefix string) []command.ProjectContext {
			return []command.ProjectContext{
				makeProjectContext(prefix + "1"),
				makeProjectContext(prefix + "2"),
				makeProjectContext(prefix + "3"),
			}
		}

		oldCtx, endOld, _ := tracker.Start(oldPull, command.Plan)
		oldFinished := make(chan command.Result, 1)
		go func() {
			defer endOld()
			oldFinished <- runProjectCmdsWithCancellation(makeCtx(t, oldPull), oldCtx, cmds("old"), 3, true, oldRunner)
		}()
		synctest.Wait()

		newCtx, endNew := startCancellableRun(logging.NewNoopLogger(t), tracker, newPull, command.Plan)
		defer endNew()
		oldResult := <-oldFinished
		newResult := runProjectCmdsWithCancellation(makeCtx(t, newPull), newCtx, cmds("new"), 3, true, newRunner)

		require.Len(t, oldResult.ProjectResults, 3)
		for _, r := range oldResult.ProjectResults {
			require.Error(t, r.Error, r.ProjectName)
			assert.Contains(t, r.Error.Error(), "cancelled because commit bbbbbbb was pushed")
		}
		require.Len(t, newResult.ProjectResults, 3)
		assert.False(t, newResult.HasErrors())
		mu.Lock()
		defer mu.Unlock()
		assert.Len(t, ran, 4, "one old plan ran until interrupted, the two queued ones never started")
	})
}
