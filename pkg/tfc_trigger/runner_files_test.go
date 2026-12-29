package tfc_trigger_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/zapier/tfbuddy/pkg/runner"
	"github.com/zapier/tfbuddy/pkg/runstream"
	"github.com/zapier/tfbuddy/pkg/tfc_trigger"
	"github.com/zapier/tfbuddy/pkg/vcs"
)

// refused is what the runner package returns for a refusal.
type refused struct{ err error }

func (r refused) Error() string   { return r.err.Error() }
func (r refused) Unwrap() []error { return []error{r.err, runner.ErrRefused} }

const movedSHA = "fedcba9876543210fedcba9876543210fedcba98"

func runnerFilesRefusal() error {
	return refused{&runner.RunnerFilesError{SHA: runnerSHA, Files: []string{".gitlab/tfr.yml"}, Unapproved: []string{"/.gitlab/"}}}
}

func TestRunnerMode_RunnerFilesRefusePushPlanWithOneNote(t *testing.T) {
	rt := newRunnerTestWorkspaces(t, "service-tfbuddy", "service-other")
	rt.noTFC()
	rt.fake.filesErr = runnerFilesRefusal()
	want := runstream.MergeRequestNotice{VcsProvider: "gitlab", Project: "zapier/tfbuddy", MergeRequest: 101, Kind: "runner-files@" + runnerSHA}
	rt.suite.MockStreamClient.EXPECT().ClaimMergeRequestNotice(want).Return(runstream.MergeRequestNoticeLease{Notice: want, Revision: 1}, true, nil)
	var note string
	rt.suite.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), 101, "zapier/tfbuddy", gomock.Any()).
		DoAndReturn(func(_ context.Context, _ int, _, body string) error {
			note = body
			return nil
		})
	rt.suite.MockStreamClient.EXPECT().ConfirmMergeRequestNotice(want).Return(nil)

	result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.MergeRequestEventTrigger}).
		TriggerTFCEvents(context.Background())
	require.NoError(t, err)
	require.Len(t, result.Errored, 2)
	assert.Empty(t, rt.fake.started, "no plan pipeline before the code owners approve")
	assert.Equal(t, []string{"zapier/tfbuddy!101@" + runnerSHA}, rt.fake.filesChecks, "checked once per trigger, at the trigger's commit")
	assert.Contains(t, note, ":no_entry: TFBuddy did not start runner pipelines for "+runnerSHA)
	assert.Contains(t, note, ".gitlab/tfr.yml")
	assert.Contains(t, note, "these code owner rules are not approved: /.gitlab/")
	assert.NotContains(t, note, "Get it approved at its head", "a code owner refusal already says what to do")

	tfr, tfc := rt.runnerStatuses()
	assert.Empty(t, tfc)
	require.Len(t, tfr, 2)
	for _, s := range tfr {
		assert.Equal(t, vcs.CommitStateFailed, s.State)
		assert.Equal(t, "plan", s.Action)
		assert.Contains(t, s.Description, "refusing to run runner plan for workspace "+s.Workspace)
	}
}

func TestRunnerMode_GuardedRepoRefusalOnPushSaysWhatToDo(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{name: "not approved",
			err:  refused{fmt.Errorf("merge request !101 is %w at 01234567, and runner plans in zapier/tfbuddy wait for its approval", runner.ErrNotApproved)},
			want: "and runner plans in zapier/tfbuddy wait for its approval. Get it approved at its head, then comment `tfc plan` again."},
		{name: "into another branch",
			err:  refused{&runner.TargetBranchError{IID: 101, Target: "release", Default: "main", PlanNeedsApproval: true}},
			want: "not the default branch main. Runner plans in this repository wait for an approved merge request into the default branch. Retarget the merge request to `main`, get it approved there, then comment `tfc plan` again."},
		{name: "not approved while GitLab was still syncing approvals",
			err: refused{&runner.ApprovalSyncError{Status: "approvals_syncing", Waited: 30 * time.Second,
				Err: fmt.Errorf("merge request !101 is %w at 01234567, and runner plans in zapier/tfbuddy wait for its approval", runner.ErrNotApproved)}},
			want: "and runner plans in zapier/tfbuddy wait for its approval. GitLab was still syncing approvals after a push (`approvals_syncing`) when TFBuddy stopped waiting after 30s. " +
				"If this merge request was approved before the push, comment `tfc plan` again: GitLab keeps approvals when a push doesn't change the diff. Otherwise get it approved at its head, then comment `tfc plan` again."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rt := newRunnerTest(t)
			rt.noTFC()
			rt.fake.filesErr = tt.err
			want := runstream.MergeRequestNotice{VcsProvider: "gitlab", Project: "zapier/tfbuddy", MergeRequest: 101, Kind: "runner-files@" + runnerSHA}
			rt.suite.MockStreamClient.EXPECT().ClaimMergeRequestNotice(want).Return(runstream.MergeRequestNoticeLease{Notice: want, Revision: 1}, true, nil)
			var note string
			rt.suite.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), 101, "zapier/tfbuddy", gomock.Any()).
				DoAndReturn(func(_ context.Context, _ int, _, body string) error {
					note = body
					return nil
				})
			rt.suite.MockStreamClient.EXPECT().ConfirmMergeRequestNotice(want).Return(nil)

			_, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.MergeRequestEventTrigger}).
				TriggerTFCEvents(context.Background())
			require.NoError(t, err)
			assert.Contains(t, note, ":no_entry: TFBuddy did not start runner pipelines for "+runnerSHA)
			assert.True(t, strings.HasSuffix(note, tt.want), note)
			assert.Empty(t, rt.fake.started)
		})
	}
}

func TestRunnerMode_RunnerFilesRefuseApplyBeforeLock(t *testing.T) {
	rt := newRunnerTest(t)
	rt.noTFC()
	rt.fake.filesErr = runnerFilesRefusal()

	result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.ApplyAction, TriggerSource: tfc_trigger.CommentTrigger}).
		TriggerTFCEvents(context.Background())
	require.NoError(t, err)
	require.Len(t, result.Errored, 1)
	assert.Contains(t, result.Errored[0].Error, "refusing to run runner apply for workspace service-tfbuddy: this merge request changes files that decide what runner pipelines run (.gitlab/tfr.yml)")
	assert.Contains(t, result.Errored[0].Error, "After the code owners approve, comment `tfc plan`.")
	assert.Empty(t, rt.fake.started)
	assert.Empty(t, rt.fake.locks.holder("zapier-test", "service-tfbuddy"), "refused before the lock")

	tfr, _ := rt.runnerStatuses()
	require.Len(t, tfr, 1)
	assert.Equal(t, "apply", tfr[0].Action)
	assert.Equal(t, vcs.CommitStateFailed, tfr[0].State)
}

func TestRunnerMode_HeadMovedOnPushIsStatusOnly(t *testing.T) {
	rt := newRunnerTest(t)
	rt.noTFC()
	rt.fake.filesErr = refused{&runner.HeadMovedError{Want: runnerSHA, Head: movedSHA}}

	result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.MergeRequestEventTrigger}).
		TriggerTFCEvents(context.Background())
	require.NoError(t, err)
	require.Len(t, result.Errored, 1)
	assert.Empty(t, rt.fake.started)
	tfr, _ := rt.runnerStatuses()
	require.Len(t, tfr, 1)
	assert.Equal(t, vcs.CommitStateFailed, tfr[0].State)
	assert.Contains(t, tfr[0].Description, "the merge request's head is fedcba98, not 01234567")
	assert.Contains(t, result.Errored[0].Error, "The new head gets its own plan")
}

func TestRunnerMode_RunnerFilesReadFailureFailsClosed(t *testing.T) {
	rt := newRunnerTest(t)
	rt.noTFC()
	rt.fake.filesErr = errors.New("could not read merge request !101: 502 Bad Gateway")

	result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.CommentTrigger}).
		TriggerTFCEvents(context.Background())
	require.NoError(t, err)
	require.Len(t, result.Errored, 1)
	assert.Contains(t, result.Errored[0].Error, "refusing to run runner plan for workspace service-tfbuddy: could not read merge request !101: 502 Bad Gateway. Comment `tfc plan` again.")
	assert.Empty(t, rt.fake.started)
}

func TestRunnerMode_RunnerFilesDoNotTouchTFCWorkspaces(t *testing.T) {
	for _, filesErr := range []error{
		runnerFilesRefusal(),
		refused{&runner.TargetBranchError{IID: 101, Target: "feature", Default: "main"}},
	} {
		t.Run(filesErr.Error(), func(t *testing.T) {
			rt := newRunnerTest(t)
			rt.fake.detection = runner.Detection{Backend: "remote", File: "terraform.tf"}
			rt.fake.filesErr = filesErr
			expectTFCPlan(rt)

			result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.CommentTrigger}).
				TriggerTFCEvents(context.Background())
			require.NoError(t, err)
			assert.Empty(t, result.Errored, "a Terraform Cloud workspace runs as before")
			assert.Empty(t, rt.fake.filesChecks, "runner files are not checked for a Terraform Cloud workspace")
			assert.Empty(t, rt.fake.started)
		})
	}
}

const nonDefaultPlanHint = "Runner pipelines run only for merge requests into the default branch, which TFBuddy checks changes to runner files against. " +
	"Retarget the merge request to `main`, or merge `feature` first and then retarget it, then comment `tfc plan` again."

// A merge request into a branch other than the default one gets no runner
// pipeline in any repository, plans included.
func TestRunnerMode_NonDefaultTargetRefusesPlanAndApply(t *testing.T) {
	notDefault := refused{&runner.TargetBranchError{IID: 101, Target: "feature", Default: "main"}}

	t.Run("plan on push", func(t *testing.T) {
		rt := newRunnerTest(t)
		rt.noTFC()
		rt.fake.filesErr = notDefault
		want := runstream.MergeRequestNotice{VcsProvider: "gitlab", Project: "zapier/tfbuddy", MergeRequest: 101, Kind: "runner-files@" + runnerSHA}
		rt.suite.MockStreamClient.EXPECT().ClaimMergeRequestNotice(want).Return(runstream.MergeRequestNoticeLease{Notice: want, Revision: 1}, true, nil)
		var note string
		rt.suite.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), 101, "zapier/tfbuddy", gomock.Any()).
			DoAndReturn(func(_ context.Context, _ int, _, body string) error {
				note = body
				return nil
			})
		rt.suite.MockStreamClient.EXPECT().ConfirmMergeRequestNotice(want).Return(nil)

		result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.MergeRequestEventTrigger}).
			TriggerTFCEvents(context.Background())
		require.NoError(t, err)
		require.Len(t, result.Errored, 1)
		assert.Empty(t, rt.fake.started, "no plan pipeline")
		assert.Equal(t, ":no_entry: TFBuddy did not start runner pipelines for "+runnerSHA+
			": merge request !101 targets branch feature, not the default branch main. "+nonDefaultPlanHint, note)
		tfr, tfc := rt.runnerStatuses()
		assert.Empty(t, tfc)
		require.Len(t, tfr, 1)
		assert.Equal(t, vcs.CommitStateFailed, tfr[0].State)
		assert.Equal(t, "plan", tfr[0].Action)
	})

	t.Run("plan comment", func(t *testing.T) {
		rt := newRunnerTest(t)
		rt.noTFC()
		rt.fake.filesErr = notDefault

		result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.CommentTrigger}).
			TriggerTFCEvents(context.Background())
		require.NoError(t, err)
		require.Len(t, result.Errored, 1)
		assert.True(t, strings.HasSuffix(result.Errored[0].Error, "refusing to run runner plan for workspace service-tfbuddy: "+
			"merge request !101 targets branch feature, not the default branch main. "+nonDefaultPlanHint), result.Errored[0].Error)
		assert.Empty(t, rt.fake.started)
	})

	t.Run("apply comment", func(t *testing.T) {
		rt := newRunnerTest(t)
		rt.noTFC()
		rt.fake.filesErr = notDefault

		result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.ApplyAction, TriggerSource: tfc_trigger.CommentTrigger}).
			TriggerTFCEvents(context.Background())
		require.NoError(t, err)
		require.Len(t, result.Errored, 1)
		assert.True(t, strings.HasSuffix(result.Errored[0].Error, "refusing to run runner apply for workspace service-tfbuddy: "+
			"merge request !101 targets branch feature, not the default branch main. "+
			"Runner mode applies only merge requests into the default branch, whose approval rules it relies on. "+
			"Retarget the merge request to `main`, get it approved there, then comment `tfc apply` again."), result.Errored[0].Error)
		assert.Empty(t, rt.fake.started)
		assert.Empty(t, rt.fake.locks.holder("zapier-test", "service-tfbuddy"), "refused before the lock")
		tfr, _ := rt.runnerStatuses()
		require.Len(t, tfr, 1)
		assert.Equal(t, "apply", tfr[0].Action)
		assert.Equal(t, vcs.CommitStateFailed, tfr[0].State)
	})
}

func TestRunnerMode_RefusedPipelineExplainsWhy(t *testing.T) {
	tests := []struct {
		name    string
		action  tfc_trigger.TriggerAction
		source  tfc_trigger.TriggerSource
		err     error
		want    string
		wantNot string
	}{
		{
			name:   "apply not approved at its head",
			action: tfc_trigger.ApplyAction, source: tfc_trigger.CommentTrigger,
			err:  refused{fmt.Errorf("merge request !101 is %w at 01234567", runner.ErrNotApproved)},
			want: ":no_entry: refusing to run runner apply for workspace service-tfbuddy: merge request !101 is not approved at 01234567. Get it approved at its head, then comment `tfc apply` again.",
		},
		{
			name:   "apply of a merge request into another branch",
			action: tfc_trigger.ApplyAction, source: tfc_trigger.CommentTrigger,
			err:  refused{&runner.TargetBranchError{IID: 101, Target: "release", Default: "main"}},
			want: ":no_entry: refusing to run runner apply for workspace service-tfbuddy: merge request !101 targets branch release, not the default branch main. Runner mode applies only merge requests into the default branch, whose approval rules it relies on. Retarget the merge request to `main`, get it approved there, then comment `tfc apply` again.",
		},
		{
			name:   "apply after a push",
			action: tfc_trigger.ApplyAction, source: tfc_trigger.CommentTrigger,
			err:  refused{&runner.HeadMovedError{Want: runnerSHA, Head: movedSHA}},
			want: ":no_entry: refusing to run runner apply for workspace service-tfbuddy: the merge request's head is fedcba98, not 01234567. TFBuddy applies only the commit `tfc apply` was run on.",
		},
		{
			name:   "plan pipeline on another commit",
			action: tfc_trigger.PlanAction, source: tfc_trigger.MergeRequestEventTrigger,
			err:  refused{&runner.PipelineCommitError{Pipeline: 456, Want: runnerSHA, Got: movedSHA}},
			want: ":no_entry: refusing to run runner plan for workspace service-tfbuddy: GitLab created pipeline 456 on fedcba98, not 01234567, so TFBuddy canceled it. Comment `tfc plan` again.",
		},
		{
			name:   "plan not approved in a repository whose plans wait for approval",
			action: tfc_trigger.PlanAction, source: tfc_trigger.CommentTrigger,
			err:  refused{fmt.Errorf("merge request !101 is %w at 01234567, and runner plans in example/terraform wait for its approval", runner.ErrNotApproved)},
			want: ":no_entry: refusing to run runner plan for workspace service-tfbuddy: merge request !101 is not approved at 01234567, and runner plans in example/terraform wait for its approval. Get it approved at its head, then comment `tfc plan` again.",
		},
		{
			name:   "plan not approved while GitLab was still syncing approvals",
			action: tfc_trigger.PlanAction, source: tfc_trigger.CommentTrigger,
			err: refused{&runner.ApprovalSyncError{Status: "checking", Waited: 30 * time.Second,
				Err: fmt.Errorf("merge request !101 is %w at 01234567, and runner plans in example/terraform wait for its approval", runner.ErrNotApproved)}},
			want: ":no_entry: refusing to run runner plan for workspace service-tfbuddy: merge request !101 is not approved at 01234567, and runner plans in example/terraform wait for its approval. " +
				"GitLab was still syncing approvals after a push (`checking`) when TFBuddy stopped waiting after 30s. " +
				"If this merge request was approved before the push, comment `tfc plan` again: GitLab keeps approvals when a push doesn't change the diff. Otherwise get it approved at its head, then comment `tfc plan` again.",
		},
		{
			name:   "plan of a merge request into another branch in a repository whose plans wait for approval",
			action: tfc_trigger.PlanAction, source: tfc_trigger.CommentTrigger,
			err:  refused{&runner.TargetBranchError{IID: 101, Target: "release", Default: "main", PlanNeedsApproval: true}},
			want: ":no_entry: refusing to run runner plan for workspace service-tfbuddy: merge request !101 targets branch release, not the default branch main. Runner plans in this repository wait for an approved merge request into the default branch. Retarget the merge request to `main`, get it approved there, then comment `tfc plan` again.",
		},
		{
			name:   "plan of a merge request into another branch",
			action: tfc_trigger.PlanAction, source: tfc_trigger.CommentTrigger,
			err:  refused{&runner.TargetBranchError{IID: 101, Target: "feature", Default: "main"}},
			want: ":no_entry: refusing to run runner plan for workspace service-tfbuddy: merge request !101 targets branch feature, not the default branch main. " + nonDefaultPlanHint,
		},
		{
			name:   "a failure is not a refusal",
			action: tfc_trigger.PlanAction, source: tfc_trigger.MergeRequestEventTrigger,
			err:     errors.New("400 Reference not found"),
			want:    ":no_entry: could not create the runner pipeline. 400 Reference not found",
			wantNot: "refusing",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rt := newRunnerTest(t)
			rt.noTFC()
			rt.expectStart(tt.action.String())
			rt.fake.startErr = tt.err
			var reply string
			rt.suite.MockGitClient.EXPECT().AddMergeRequestDiscussionReply(gomock.Any(), 101, "zapier/tfbuddy", "201", gomock.Any()).
				DoAndReturn(func(_ context.Context, _ int, _, _, body string) (vcs.MRNote, error) {
					reply = body
					return nil, nil
				})

			result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tt.action, TriggerSource: tt.source}).
				TriggerTFCEvents(context.Background())
			require.NoError(t, err)
			require.Len(t, result.Errored, 1)
			assert.Contains(t, reply, tt.want)
			if tt.wantNot != "" {
				assert.NotContains(t, reply, tt.wantNot)
			}
			tfr, tfc := rt.runnerStatuses()
			assert.Empty(t, tfc)
			require.NotEmpty(t, tfr)
			assert.Equal(t, vcs.CommitStateFailed, tfr[len(tfr)-1].State)
		})
	}
}

// A branch behind the default branch on a runner file gets one note that says
// to rebase, and no pipeline, plan or apply.
func TestRunnerMode_BranchBehindOnRunnerFilesSaysRebase(t *testing.T) {
	behind := refused{&runner.RunnerFilesError{SHA: runnerSHA, Behind: []string{".gitlab/tfr.yml"}, Default: "main", BehindUncovered: []string{".gitlab/tfr.yml"}}}

	rt := newRunnerTest(t)
	rt.noTFC()
	rt.fake.filesErr = behind
	want := runstream.MergeRequestNotice{VcsProvider: "gitlab", Project: "zapier/tfbuddy", MergeRequest: 101, Kind: "runner-files@" + runnerSHA}
	rt.suite.MockStreamClient.EXPECT().ClaimMergeRequestNotice(want).Return(runstream.MergeRequestNoticeLease{Notice: want, Revision: 1}, true, nil)
	var note string
	rt.suite.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), 101, "zapier/tfbuddy", gomock.Any()).
		DoAndReturn(func(_ context.Context, _ int, _, body string) error {
			note = body
			return nil
		})
	rt.suite.MockStreamClient.EXPECT().ConfirmMergeRequestNotice(want).Return(nil)

	_, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.MergeRequestEventTrigger}).
		TriggerTFCEvents(context.Background())
	require.NoError(t, err)
	assert.Equal(t, ":no_entry: TFBuddy did not start runner pipelines for "+runnerSHA+": "+behind.Error(), note, "the refusal says what to do; no hint is added")
	assert.True(t, strings.HasSuffix(note, "Rebase onto `main`, then comment `tfc plan`"), note)
	assert.Empty(t, rt.fake.started)

	rt = newRunnerTest(t)
	rt.noTFC()
	rt.fake.filesErr = behind
	result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.ApplyAction, TriggerSource: tfc_trigger.CommentTrigger}).
		TriggerTFCEvents(context.Background())
	require.NoError(t, err)
	require.Len(t, result.Errored, 1)
	assert.Contains(t, result.Errored[0].Error, "refusing to run runner apply for workspace service-tfbuddy: the branch of this merge request is behind `main`")
	assert.Empty(t, rt.fake.started)
	assert.Empty(t, rt.fake.locks.holder("zapier-test", "service-tfbuddy"), "refused before the lock")
}
