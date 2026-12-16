package runner

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	otherSHA     = "fedcba9876543210fedcba9876543210fedcba98"
	pinnedBranch = "tfr/apply/42-0123456789ab-a1b2c3d4"
)

func applyRequest() PipelineRequest {
	req := validRequest()
	req.Action = ActionApply
	return req
}

func newApplyTest(gl *fakeGitLab) (*Client, *fakeApplyAPI) {
	apply := &fakeApplyAPI{gl: gl}
	return newTestClientWithApply(gl, apply, ActionApply), apply
}

func TestApplyApprovedHeadRunsOnPinnedBranch(t *testing.T) {
	gl := &fakeGitLab{}
	c, apply := newApplyTest(gl)

	run, err := c.StartPipeline(context.Background(), applyRequest())
	require.NoError(t, err)
	assert.Equal(t, "tfr-123-789", run.ID)
	assert.Equal(t, []string{
		"GetMergeRequest",
		"GetDefaultBranch",
		"MergeRequestApproved",
		"CreateBranch " + pinnedBranch,
		"GetMergeRequest",
		"apply.CreatePipeline " + pinnedBranch,
	}, gl.calls, "target, approval and head are read right before the pipeline, which runs on a branch pinned to the commit")
	assert.Equal(t, []string{pinnedBranch + "@" + testSHA}, gl.branches)
	require.Len(t, apply.created, 1)
	assert.Equal(t, pinnedBranch, apply.created[0].ref)
	assert.Empty(t, gl.deleted, "the branch stays until the apply finishes")
	assert.Empty(t, gl.canceled)
}

func TestApplyRefusedWhenPushedAfterApproval(t *testing.T) {
	gl := &fakeGitLab{mrs: []MergeRequest{{State: "opened", SHA: otherSHA, ProjectID: 123, SourceProjectID: 123}}}
	c, apply := newApplyTest(gl)

	_, err := c.StartPipeline(context.Background(), applyRequest())
	require.ErrorIs(t, err, ErrRefused)
	var moved *HeadMovedError
	require.ErrorAs(t, err, &moved)
	assert.Equal(t, otherSHA, moved.Head)
	assert.Contains(t, err.Error(), "the merge request's head is fedcba98, not 01234567")
	assert.Empty(t, gl.branches)
	assert.Empty(t, apply.created)
}

func TestApplyRefusedWhenPushedDuringTheCheck(t *testing.T) {
	gl := &fakeGitLab{mrs: []MergeRequest{
		{State: "opened", SHA: testSHA, ProjectID: 123, SourceProjectID: 123, TargetBranch: "main"},
		{State: "opened", SHA: otherSHA, ProjectID: 123, SourceProjectID: 123, TargetBranch: "main"},
	}}
	c, apply := newApplyTest(gl)

	_, err := c.StartPipeline(context.Background(), applyRequest())
	require.ErrorIs(t, err, ErrRefused)
	require.ErrorAs(t, err, new(*HeadMovedError))
	assert.Empty(t, apply.created)
	assert.Equal(t, []string{"example/terraform " + pinnedBranch}, gl.deleted, "the pinned branch is removed again")
}

func TestApplyRefusedWhenNotApproved(t *testing.T) {
	gl := &fakeGitLab{notApproved: true}
	c, apply := newApplyTest(gl)

	_, err := c.StartPipeline(context.Background(), applyRequest())
	require.ErrorIs(t, err, ErrRefused)
	require.ErrorIs(t, err, ErrNotApproved)
	assert.EqualError(t, err, "merge request !42 is not approved at 01234567")
	assert.Empty(t, gl.branches)
	assert.Empty(t, apply.created)
}

func TestApplyRefusedForClosedOrForkedMergeRequest(t *testing.T) {
	for name, mr := range map[string]MergeRequest{
		"merged": {State: "merged", SHA: testSHA, ProjectID: 123, SourceProjectID: 123},
		"fork":   {State: "opened", SHA: testSHA, ProjectID: 123, SourceProjectID: 999},
	} {
		t.Run(name, func(t *testing.T) {
			gl := &fakeGitLab{mrs: []MergeRequest{mr}}
			c, apply := newApplyTest(gl)
			_, err := c.StartPipeline(context.Background(), applyRequest())
			require.ErrorIs(t, err, ErrRefused)
			assert.Empty(t, gl.branches)
			assert.Empty(t, apply.created)
		})
	}
}

func TestApplyTargetBranch(t *testing.T) {
	tests := []struct {
		name          string
		defaultBranch string
		target        string
		wantErr       string
	}{
		{name: "into the default branch", defaultBranch: "main", target: "main"},
		{name: "into a default branch with another name", defaultBranch: "trunk", target: "trunk"},
		{name: "into another branch", defaultBranch: "main", target: "release",
			wantErr: "merge request !42 targets branch release, not the default branch main"},
		{name: "into main when the default branch is not main", defaultBranch: "trunk", target: "main",
			wantErr: "merge request !42 targets branch main, not the default branch trunk"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gl := &fakeGitLab{defaultBranch: tt.defaultBranch,
				mrs: []MergeRequest{{State: "opened", SHA: testSHA, ProjectID: 123, SourceProjectID: 123, TargetBranch: tt.target}}}
			c, apply := newApplyTest(gl)

			_, err := c.StartPipeline(context.Background(), applyRequest())
			if tt.wantErr == "" {
				require.NoError(t, err)
				require.Len(t, apply.created, 1)
				return
			}
			require.ErrorIs(t, err, ErrRefused)
			var target *TargetBranchError
			require.ErrorAs(t, err, &target)
			assert.Equal(t, tt.defaultBranch, target.Default)
			assert.EqualError(t, err, tt.wantErr)
			assert.Equal(t, []string{"GetMergeRequest", "GetDefaultBranch"}, gl.calls, "refused before the approvals are read")
			assert.Empty(t, gl.branches)
			assert.Empty(t, apply.created)
		})
	}
}

func TestApplyRefusedWhenRetargetedDuringTheCheck(t *testing.T) {
	gl := &fakeGitLab{mrs: []MergeRequest{
		{State: "opened", SHA: testSHA, ProjectID: 123, SourceProjectID: 123, TargetBranch: "main"},
		{State: "opened", SHA: testSHA, ProjectID: 123, SourceProjectID: 123, TargetBranch: "release"},
	}}
	c, apply := newApplyTest(gl)

	_, err := c.StartPipeline(context.Background(), applyRequest())
	require.ErrorIs(t, err, ErrRefused)
	require.ErrorAs(t, err, new(*TargetBranchError))
	assert.Empty(t, apply.created)
	assert.Equal(t, []string{"example/terraform " + pinnedBranch}, gl.deleted, "the pinned branch is removed again")
}

func TestApplyRefusedWithoutDefaultBranch(t *testing.T) {
	gl := &fakeGitLab{noDefault: true}
	c, apply := newApplyTest(gl)

	_, err := c.StartPipeline(context.Background(), applyRequest())
	require.ErrorIs(t, err, ErrRefused)
	assert.EqualError(t, err, "example/terraform has no default branch")
	assert.Empty(t, apply.created)
}

func TestApplyDefaultBranchReadFailureIsNotARefusal(t *testing.T) {
	gl := &fakeGitLab{defaultErr: errors.New("502 Bad Gateway")}
	c, apply := newApplyTest(gl)

	_, err := c.StartPipeline(context.Background(), applyRequest())
	require.ErrorContains(t, err, "could not read the default branch of example/terraform: 502 Bad Gateway")
	assert.NotErrorIs(t, err, ErrRefused)
	assert.Empty(t, apply.created)
}

func TestPlanOfMergeRequestIntoAnotherBranchStillRuns(t *testing.T) {
	gl := &fakeGitLab{mrs: []MergeRequest{{State: "opened", SHA: testSHA, ProjectID: 123, SourceProjectID: 123, TargetBranch: "release"}}}
	_, err := newTestClient(gl, ActionPlan).StartPipeline(context.Background(), validRequest())
	require.NoError(t, err)
	assert.NotContains(t, gl.calls, "GetDefaultBranch", "plans don't depend on the target branch")
	require.Len(t, gl.created, 1)
}

func TestApplyPipelineOnAnotherCommitIsCanceled(t *testing.T) {
	gl := &fakeGitLab{}
	c, apply := newApplyTest(gl)
	apply.sha = otherSHA

	_, err := c.StartPipeline(context.Background(), applyRequest())
	require.ErrorIs(t, err, ErrRefused)
	var perr *PipelineCommitError
	require.ErrorAs(t, err, &perr)
	assert.Equal(t, 789, perr.Pipeline)
	assert.EqualError(t, err, "GitLab created pipeline 789 on fedcba98, not 01234567, so TFBuddy canceled it")
	assert.Equal(t, []int{789}, gl.canceled)
	assert.Equal(t, []string{"example/terraform " + pinnedBranch}, gl.deleted)
}

func TestApplyPipelineWithoutCommitIsCanceled(t *testing.T) {
	gl := &fakeGitLab{}
	c, apply := newApplyTest(gl)
	apply.sha = " "

	_, err := c.StartPipeline(context.Background(), applyRequest())
	require.ErrorAs(t, err, new(*PipelineCommitError))
	assert.Equal(t, []int{789}, gl.canceled)
}

func TestApplyPipelineCancelFailureSaysSo(t *testing.T) {
	gl := &fakeGitLab{cancelErr: errors.New("403 Forbidden")}
	c, apply := newApplyTest(gl)
	apply.sha = otherSHA

	_, err := c.StartPipeline(context.Background(), applyRequest())
	require.ErrorIs(t, err, ErrRefused)
	assert.ErrorContains(t, err, "TFBuddy could not cancel it (403 Forbidden): cancel it by hand")
}

func TestApplyBranchOnAnotherCommitIsRefused(t *testing.T) {
	gl := &fakeGitLab{branchAt: otherSHA}
	c, apply := newApplyTest(gl)

	_, err := c.StartPipeline(context.Background(), applyRequest())
	require.ErrorContains(t, err, "GitLab created branch "+pinnedBranch+" at fedcba98, not 01234567")
	assert.Empty(t, apply.created)
	assert.Equal(t, []string{"example/terraform " + pinnedBranch}, gl.deleted)
}

func TestApplyBranchCreateFailureCreatesNoPipeline(t *testing.T) {
	gl := &fakeGitLab{createBranchErr: errors.New("400 Branch already exists")}
	c, apply := newApplyTest(gl)

	_, err := c.StartPipeline(context.Background(), applyRequest())
	require.ErrorContains(t, err, "Branch already exists")
	assert.Empty(t, apply.created)
}

func TestApplyReadFailureIsNotARefusal(t *testing.T) {
	gl := &fakeGitLab{approvedErr: errors.New("502 Bad Gateway")}
	c, apply := newApplyTest(gl)

	_, err := c.StartPipeline(context.Background(), applyRequest())
	require.ErrorContains(t, err, "could not read the approvals of merge request !42")
	assert.NotErrorIs(t, err, ErrRefused)
	assert.Empty(t, apply.created)
}

func TestPlanRunsOnSourceBranchAtItsCommit(t *testing.T) {
	gl := &fakeGitLab{}
	_, err := newTestClient(gl, ActionPlan).StartPipeline(context.Background(), validRequest())
	require.NoError(t, err)
	assert.Equal(t, []string{"GetBranchCommit runner-migration", "CreatePipeline runner-migration"}, gl.calls)
	assert.Empty(t, gl.branches, "a plan creates no branch")
}

func TestPlanRefusedWhenBranchMoved(t *testing.T) {
	gl := &fakeGitLab{branchTip: otherSHA}
	_, err := newTestClient(gl, ActionPlan).StartPipeline(context.Background(), validRequest())
	require.ErrorIs(t, err, ErrRefused)
	assert.EqualError(t, err, "branch runner-migration is at fedcba98, not 01234567")
	assert.Empty(t, gl.created)
}

func TestPlanPipelineOnAnotherCommitIsCanceled(t *testing.T) {
	gl := &fakeGitLab{pipelineSHA: otherSHA}
	_, err := newTestClient(gl, ActionPlan).StartPipeline(context.Background(), validRequest())
	require.ErrorIs(t, err, ErrRefused)
	require.ErrorAs(t, err, new(*PipelineCommitError))
	assert.Equal(t, []int{456}, gl.canceled)
	assert.Empty(t, gl.deleted, "a plan's branch is the merge request's own")
}

func TestPinnedBranch(t *testing.T) {
	assert.True(t, IsPinnedBranch(pinnedBranch))
	assert.Equal(t, pinnedBranch, pinnedBranchName(42, testSHA, "a1b2c3d4"))
	assert.Equal(t, pinnedBranch, pinnedBranchName(42, "0123456789ABCDEF0123456789ABCDEF01234567", "a1b2c3d4"))
	for _, ref := range []string{"runner-migration", "tfr/apply/42-0123456789ab", "tfr/apply/x-0123456789ab-a1b2c3d4", "main", "tfr/apply/42-0123456789ab-a1b2c3d4/x"} {
		assert.False(t, IsPinnedBranch(ref), ref)
	}
	assert.Regexp(t, `^[0-9a-f]{8}$`, randomNonce())
	assert.NotEqual(t, randomNonce(), randomNonce())
}

func TestReleaseRef(t *testing.T) {
	tests := []struct {
		name       string
		pipeline   Pipeline
		jobs       []Job
		getErr     error
		deleteErr  error
		wantDelete bool
		wantErr    string
	}{
		{name: "finished apply", pipeline: Pipeline{Ref: pinnedBranch, Status: "success"},
			jobs: []Job{{ID: 1, Name: "tfr:apply", Status: "success"}}, wantDelete: true},
		{name: "job done, pipeline catching up", pipeline: Pipeline{Ref: pinnedBranch, Status: "running"},
			jobs: []Job{{ID: 1, Name: "tfr:apply", Status: "failed"}}, wantDelete: true},
		{name: "still running", pipeline: Pipeline{Ref: pinnedBranch, Status: "running"},
			jobs: []Job{{ID: 1, Name: "tfr:apply", Status: "running"}}, wantErr: "is still running"},
		{name: "pipeline failed while the job waits for its resource group", pipeline: Pipeline{Ref: pinnedBranch, Status: "failed"},
			jobs: []Job{{ID: 1, Name: "tfr:apply", Status: "waiting_for_resource"}}, wantErr: "is still waiting_for_resource"},
		{name: "no job yet", pipeline: Pipeline{Ref: pinnedBranch, Status: "created"}, wantErr: "has no tfr:apply job yet"},
		{name: "pipeline finished without the job", pipeline: Pipeline{Ref: pinnedBranch, Status: "failed"}, wantDelete: true},
		{name: "not a pinned branch", pipeline: Pipeline{Ref: "runner-migration", Status: "success"}},
		{name: "pipeline gone", getErr: ErrNotFound},
		{name: "branch already gone", pipeline: Pipeline{Ref: pinnedBranch, Status: "canceled"}, deleteErr: ErrNotFound, wantDelete: true},
		{name: "delete fails", pipeline: Pipeline{Ref: pinnedBranch, Status: "success"}, deleteErr: errors.New("500"), wantDelete: true, wantErr: "could not delete branch"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := tt.pipeline
			gl := &fakeGitLab{pipeline: &p, getErr: tt.getErr, jobs: tt.jobs, deleteErr: tt.deleteErr}
			err := newTestClient(gl, ActionApply).ReleaseRef(context.Background(), runID)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}
			if tt.wantDelete {
				assert.Equal(t, []string{"123 " + pinnedBranch}, gl.deleted)
			} else {
				assert.Empty(t, gl.deleted)
			}
		})
	}
}
