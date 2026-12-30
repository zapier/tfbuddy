package runner

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/go-tfe"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zapier/tfbuddy/pkg/runstream"
	"github.com/zapier/tfbuddy/pkg/tfc_api"
)

type fakeGitLab struct {
	files     map[string][]byte // repo path -> content
	listErr   error
	readErr   error
	readErrs  map[string]error // repo path -> error
	reads     []string
	created   []createdPipeline
	createErr error
	pipeline  *Pipeline
	getErr    error
	jobs      []Job
	jobsErr   error
	artifacts map[int][]byte
	artErr    error

	// calls records the merge request, branch and pipeline calls in order.
	calls []string
	// mrs are returned in turn; the last one repeats. Empty means an open
	// merge request at testSHA.
	mrs           []MergeRequest
	mrReads       int
	mrErr         error
	defaultBranch string // "" means "main"
	noDefault     bool   // the project has no default branch
	defaultErr    error
	notApproved   bool
	// approvals are returned in turn and override notApproved; the last
	// one repeats.
	approvals     []bool
	approvalReads int
	approvedErr   error
	// blockApprovalsFrom makes approval reads from this one (1-based) on
	// block until their context is done. 0 never blocks.
	blockApprovalsFrom int
	// latency delays each merge request and approval read, like a network
	// round trip; a done context ends the read early.
	latency time.Duration
	rules   []ApprovalRule
	// rulesFn, when set, returns the rules in place of rules.
	rulesFn         func() []ApprovalRule
	rulesErr        error
	mrFiles         []string
	mrFilesErr      error
	branchTip       string // "" means testSHA
	branchErr       error
	branchAt        string // overrides the commit CreateBranch reports
	createBranchErr error
	branches        []string
	deleted         []string
	deleteErr       error
	canceled        []int
	cancelErr       error
	pipelineSHA     string // overrides the commit CreatePipeline reports
}

type createdPipeline struct {
	project, ref string
	vars         []Variable
}

type fakeApplyAPI struct {
	created []createdPipeline
	sha     string // "" means testSHA
	gl      *fakeGitLab
}

func (f *fakeApplyAPI) CreatePipeline(_ context.Context, project, ref string, vars []Variable) (*Pipeline, error) {
	f.created = append(f.created, createdPipeline{project: project, ref: ref, vars: vars})
	if f.gl != nil {
		f.gl.calls = append(f.gl.calls, "apply.CreatePipeline "+ref)
	}
	sha := testSHA
	if f.sha != "" {
		sha = f.sha
	}
	return &Pipeline{ID: 789, ProjectID: 123, Status: "created", Ref: ref, SHA: sha,
		WebURL: "https://gitlab.com/example/terraform/-/pipelines/789"}, nil
}

func (f *fakeGitLab) CancelPipeline(_ context.Context, _, pipelineID int) error {
	f.calls = append(f.calls, fmt.Sprintf("CancelPipeline %d", pipelineID))
	f.canceled = append(f.canceled, pipelineID)
	return f.cancelErr
}

// roundTrip waits f.latency, and fails like an HTTP client once ctx is done.
func (f *fakeGitLab) roundTrip(ctx context.Context) error {
	if f.latency > 0 {
		t := time.NewTimer(f.latency)
		defer t.Stop()
		select {
		case <-ctx.Done():
		case <-t.C:
		}
	}
	return ctx.Err()
}

func (f *fakeGitLab) GetMergeRequest(ctx context.Context, _ string, _ int) (*MergeRequest, error) {
	f.calls = append(f.calls, "GetMergeRequest")
	if err := f.roundTrip(ctx); err != nil {
		return nil, err
	}
	if f.mrErr != nil {
		return nil, f.mrErr
	}
	mr := MergeRequest{State: "opened", SHA: testSHA, ProjectID: 123, SourceProjectID: 123, TargetBranch: "main"}
	if len(f.mrs) > 0 {
		mr = f.mrs[min(f.mrReads, len(f.mrs)-1)]
	}
	f.mrReads++
	return &mr, nil
}

func (f *fakeGitLab) GetDefaultBranch(context.Context, string) (string, error) {
	f.calls = append(f.calls, "GetDefaultBranch")
	switch {
	case f.defaultErr != nil:
		return "", f.defaultErr
	case f.noDefault:
		return "", nil
	case f.defaultBranch != "":
		return f.defaultBranch, nil
	}
	return "main", nil
}

func (f *fakeGitLab) MergeRequestApproved(ctx context.Context, _ string, _ int) (bool, error) {
	f.calls = append(f.calls, "MergeRequestApproved")
	if f.blockApprovalsFrom > 0 && f.approvalReads+1 >= f.blockApprovalsFrom {
		f.approvalReads++
		<-ctx.Done()
		return false, ctx.Err()
	}
	if err := f.roundTrip(ctx); err != nil {
		f.approvalReads++
		return false, err
	}
	approved := !f.notApproved
	if len(f.approvals) > 0 {
		approved = f.approvals[min(f.approvalReads, len(f.approvals)-1)]
	}
	f.approvalReads++
	return approved, f.approvedErr
}

func (f *fakeGitLab) ListApprovalRules(context.Context, string, int) ([]ApprovalRule, error) {
	f.calls = append(f.calls, "ListApprovalRules")
	if f.rulesFn != nil {
		return f.rulesFn(), f.rulesErr
	}
	return f.rules, f.rulesErr
}

func (f *fakeGitLab) ListMergeRequestFiles(context.Context, string, int) ([]string, error) {
	f.calls = append(f.calls, "ListMergeRequestFiles")
	return f.mrFiles, f.mrFilesErr
}

func (f *fakeGitLab) GetBranchCommit(_ context.Context, _, branch string) (string, error) {
	f.calls = append(f.calls, "GetBranchCommit "+branch)
	if f.branchErr != nil {
		return "", f.branchErr
	}
	if f.branchTip != "" {
		return f.branchTip, nil
	}
	return testSHA, nil
}

func (f *fakeGitLab) CreateBranch(_ context.Context, _, branch, sha string) (string, error) {
	f.calls = append(f.calls, "CreateBranch "+branch)
	f.branches = append(f.branches, branch+"@"+sha)
	if f.createBranchErr != nil {
		return "", f.createBranchErr
	}
	if f.branchAt != "" {
		return f.branchAt, nil
	}
	return sha, nil
}

func (f *fakeGitLab) DeleteBranch(_ context.Context, project, branch string) error {
	f.calls = append(f.calls, "DeleteBranch "+branch)
	f.deleted = append(f.deleted, project+" "+branch)
	return f.deleteErr
}

func (f *fakeGitLab) ListDirectoryFiles(_ context.Context, _, dir, _ string) ([]string, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	var names []string
	for p := range f.files {
		if path.Dir(p) == dir {
			names = append(names, path.Base(p))
		}
	}
	return names, nil
}

func (f *fakeGitLab) GetFile(_ context.Context, _, file, _ string, _ int64) ([]byte, error) {
	f.reads = append(f.reads, file)
	if f.readErr != nil {
		return nil, f.readErr
	}
	if err := f.readErrs[file]; err != nil {
		return nil, err
	}
	return f.files[file], nil
}

func (f *fakeGitLab) CreatePipeline(_ context.Context, project, ref string, vars []Variable) (*Pipeline, error) {
	f.calls = append(f.calls, "CreatePipeline "+ref)
	f.created = append(f.created, createdPipeline{project: project, ref: ref, vars: vars})
	if f.createErr != nil {
		return nil, f.createErr
	}
	sha := testSHA
	if f.pipelineSHA != "" {
		sha = f.pipelineSHA
	}
	return &Pipeline{ID: 456, ProjectID: 123, Status: "created", Ref: ref, SHA: sha,
		WebURL: "https://gitlab.com/example/terraform/-/pipelines/456"}, nil
}

func (f *fakeGitLab) GetPipeline(_ context.Context, projectID, pipelineID int) (*Pipeline, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	p := *f.pipeline
	p.ID, p.ProjectID = pipelineID, projectID
	return &p, nil
}

func (f *fakeGitLab) ListPipelineJobs(context.Context, int, int) ([]Job, error) {
	return f.jobs, f.jobsErr
}

func (f *fakeGitLab) GetJobArtifact(_ context.Context, _, jobID int, file string, _ int64) ([]byte, error) {
	if f.artErr != nil {
		return nil, f.artErr
	}
	if file != SummaryArtifactPath {
		return nil, fmt.Errorf("unexpected artifact %s", file)
	}
	b, ok := f.artifacts[jobID]
	if !ok {
		return nil, ErrNotFound
	}
	return b, nil
}

type fakeMeta map[string]runstream.RunMetadata

func (m fakeMeta) GetRunMeta(id string) (runstream.RunMetadata, error) {
	rmd, ok := m[id]
	if !ok {
		return nil, errors.New("no metadata")
	}
	return rmd, nil
}

const runID = "tfr-123-456"

var now = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func newTestClient(gl *fakeGitLab, action string) *Client {
	return newTestClientWithApply(gl, &fakeApplyAPI{}, action)
}

func newTestClientWithApply(gl *fakeGitLab, apply PipelineCreator, action string) *Client {
	meta := fakeMeta{runID: &runstream.TFRunMetadata{
		RunID:        runID,
		Organization: "zapier",
		Workspace:    exampleWS,
		Action:       action,
		CommitSHA:    testSHA,
	}}
	c := NewClient(gl, apply, meta, Settings{Enabled: true, PipelineTimeout: 30 * time.Minute, GuardedPaths: DefaultGuardedPaths})
	c.now = func() time.Time { return now }
	c.nonce = func() string { return "a1b2c3d4" }
	return c
}

func pipelineWith(status string, age time.Duration) *Pipeline {
	return &Pipeline{Status: status, CreatedAt: now.Add(-age), WebURL: "https://gitlab.com/example/terraform/-/pipelines/456"}
}

func TestStartPipeline(t *testing.T) {
	gl := &fakeGitLab{}
	c := newTestClient(gl, ActionPlan)

	run, err := c.StartPipeline(context.Background(), validRequest())
	require.NoError(t, err)
	assert.Equal(t, runID, run.ID)
	assert.Equal(t, tfe.RunPlanQueued, run.Status, "not pending: that would mark the apply failed")
	assert.Equal(t, exampleWS, run.Workspace.Name)
	assert.Equal(t, "zapier", run.Workspace.Organization.Name)
	assert.True(t, run.ConfigurationVersion.Speculative)
	assert.Equal(t, runID, run.Plan.ID)
	assert.Equal(t, "https://gitlab.com/example/terraform/-/pipelines/456", run.Plan.LogReadURL)

	require.Len(t, gl.created, 1)
	assert.Equal(t, "example/terraform", gl.created[0].project)
	assert.Equal(t, "runner-migration", gl.created[0].ref)
	assert.Equal(t, validRequest().Variables(), gl.created[0].vars)
}

func TestStartPipelineRefusesBadRequestWithoutCallingGitLab(t *testing.T) {
	gl := &fakeGitLab{}
	req := validRequest()
	req.Dir = "../elsewhere"
	_, err := newTestClient(gl, ActionPlan).StartPipeline(context.Background(), req)
	require.Error(t, err)
	assert.Empty(t, gl.created)
}

func TestStartPipelineError(t *testing.T) {
	gl := &fakeGitLab{createErr: errors.New("400 Reference not found")}
	_, err := newTestClient(gl, ActionPlan).StartPipeline(context.Background(), validRequest())
	require.ErrorContains(t, err, "Reference not found")
	assert.Len(t, gl.created, 1, "a failed create is not retried")
}

func TestStartPipelinePlanUsesTFBuddyIdentity(t *testing.T) {
	gl := &fakeGitLab{}
	apply := &fakeApplyAPI{}
	_, err := newTestClientWithApply(gl, apply, ActionPlan).StartPipeline(context.Background(), validRequest())
	require.NoError(t, err)
	assert.Len(t, gl.created, 1)
	assert.Empty(t, apply.created, "the apply identity never creates a plan pipeline")
}

func TestStartPipelineApplyUsesApplyIdentity(t *testing.T) {
	gl := &fakeGitLab{}
	apply := &fakeApplyAPI{}
	req := validRequest()
	req.Action = ActionApply

	run, err := newTestClientWithApply(gl, apply, ActionApply).StartPipeline(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, "tfr-123-789", run.ID)
	assert.Equal(t, tfe.RunApplyQueued, run.Status)
	assert.Empty(t, gl.created, "TFBuddy's own token never creates an apply pipeline")
	require.Len(t, apply.created, 1)
	assert.Equal(t, req.Variables(), apply.created[0].vars)
	assert.Equal(t, "tfr/apply/42-0123456789ab-a1b2c3d4", apply.created[0].ref, "an apply runs on a branch pinned to the commit")
}

func TestStartPipelineAutoModeApplyCarriesTheClass(t *testing.T) {
	gl := &fakeGitLab{}
	apply := &fakeApplyAPI{}
	req := validRequest()
	req.Action = ActionApply
	req.AutoMode = true
	req.Class = "tags"

	_, err := newTestClientWithApply(gl, apply, ActionApply).StartPipeline(context.Background(), req)
	require.NoError(t, err)
	require.Len(t, apply.created, 1)
	assert.Contains(t, apply.created[0].vars, Variable{Key: "TFR_CLASS", Value: "tags"},
		"the apply pipeline gets the class through the same apply path as `tfc apply`")
}

func TestStartPipelineRefusesAnAutoModePipelineWithoutAClass(t *testing.T) {
	for _, action := range []string{ActionPlan, ActionApply} {
		t.Run(action, func(t *testing.T) {
			gl := &fakeGitLab{}
			apply := &fakeApplyAPI{}
			req := validRequest()
			req.Action = action
			req.AutoMode = true

			_, err := newTestClientWithApply(gl, apply, action).StartPipeline(context.Background(), req)
			require.ErrorContains(t, err, "needs a change class")
			assert.Empty(t, gl.created)
			assert.Empty(t, apply.created)
			assert.Empty(t, gl.calls, "nothing is read or created for a refused request")
		})
	}
}

func TestCheckApprovedHead(t *testing.T) {
	ok := &fakeGitLab{}
	require.NoError(t, newTestClient(ok, ActionApply).CheckApprovedHead(context.Background(), "example/terraform", 42, testSHA))

	for name, gl := range map[string]*fakeGitLab{
		"not approved":   {notApproved: true},
		"head moved":     {mrs: []MergeRequest{{State: "opened", SHA: strings.Repeat("f", 40), ProjectID: 123, SourceProjectID: 123, TargetBranch: "main"}}},
		"other target":   {mrs: []MergeRequest{{State: "opened", SHA: testSHA, ProjectID: 123, SourceProjectID: 123, TargetBranch: "release"}}},
		"merged already": {mrs: []MergeRequest{{State: "merged", SHA: testSHA, ProjectID: 123, SourceProjectID: 123, TargetBranch: "main"}}},
		"from a fork":    {mrs: []MergeRequest{{State: "opened", SHA: testSHA, ProjectID: 123, SourceProjectID: 9, TargetBranch: "main"}}},
	} {
		t.Run(name, func(t *testing.T) {
			err := newTestClient(gl, ActionApply).CheckApprovedHead(context.Background(), "example/terraform", 42, testSHA)
			require.ErrorIs(t, err, ErrRefused)
		})
	}

	readErr := &fakeGitLab{approvedErr: errors.New("502 Bad Gateway")}
	err := newTestClient(readErr, ActionApply).CheckApprovedHead(context.Background(), "example/terraform", 42, testSHA)
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrRefused, "a read GitLab did not answer is not a refusal")
}

func TestStartPipelineApplyWithoutApplyIdentityIsRefused(t *testing.T) {
	gl := &fakeGitLab{}
	c := newTestClientWithApply(gl, nil, ActionApply)
	req := validRequest()
	req.Action = ActionApply

	require.ErrorIs(t, c.CanApply(), ErrNoApplyIdentity)
	_, err := c.StartPipeline(context.Background(), req)
	require.ErrorIs(t, err, ErrNoApplyIdentity)
	assert.Empty(t, gl.created, "never falls back to TFBuddy's own token")

	_, err = c.StartPipeline(context.Background(), validRequest())
	require.NoError(t, err, "plans still work")
	assert.Len(t, gl.created, 1)
}

func planSummary(t *testing.T) []byte {
	return summaryJSON(t, nil)
}

func erroredSummary(t *testing.T, sha string, errs ...string) []byte {
	return summaryJSON(t, func(m map[string]any) {
		for _, f := range []string{"add", "change", "destroy", "import", "resources"} {
			delete(m, f)
		}
		m["sha"] = sha
		m["status"] = StatusErrored
		m["errors"] = errs
	})
}

func TestGetRunStatuses(t *testing.T) {
	tests := []struct {
		name       string
		action     string
		pipeline   *Pipeline
		jobs       []Job
		artifacts  map[int][]byte
		artErr     error
		wantStatus tfe.RunStatus
		wantMsg    string
	}{
		{name: "created, no job yet", action: ActionPlan, pipeline: pipelineWith("created", time.Minute), wantStatus: tfe.RunPlanQueued},
		{name: "created apply, no job yet", action: ActionApply, pipeline: pipelineWith("created", time.Minute), wantStatus: tfe.RunApplyQueued},
		{name: "pending job", action: ActionPlan, pipeline: pipelineWith("pending", time.Minute), jobs: []Job{{ID: 7, Name: "tfr:plan", Status: "pending"}}, wantStatus: tfe.RunPlanQueued},
		{name: "waiting for resource group", action: ActionApply, pipeline: pipelineWith("waiting_for_resource", time.Minute), jobs: []Job{{ID: 7, Name: "tfr:apply", Status: "waiting_for_resource"}}, wantStatus: tfe.RunApplyQueued},
		{name: "running plan", action: ActionPlan, pipeline: pipelineWith("running", time.Minute), jobs: []Job{{ID: 7, Name: "tfr:plan", Status: "running"}}, wantStatus: tfe.RunPlanning},
		{name: "running apply", action: ActionApply, pipeline: pipelineWith("running", time.Minute), jobs: []Job{{ID: 7, Name: "tfr:apply", Status: "running"}}, wantStatus: tfe.RunApplying},
		{name: "canceled before the job", action: ActionPlan, pipeline: pipelineWith("canceled", time.Minute), wantStatus: tfe.RunCanceled, wantMsg: "canceled"},
		{name: "canceled job", action: ActionPlan, pipeline: pipelineWith("canceled", time.Minute), jobs: []Job{{ID: 7, Name: "tfr:plan", Status: "canceled"}}, wantStatus: tfe.RunCanceled, wantMsg: "tfr:plan job was canceled"},
		{name: "skipped pipeline", action: ActionPlan, pipeline: pipelineWith("skipped", time.Minute), wantStatus: tfe.RunErrored, wantMsg: "skipped"},
		{name: "skipped job", action: ActionPlan, pipeline: pipelineWith("skipped", time.Minute), jobs: []Job{{ID: 7, Name: "tfr:plan", Status: "skipped"}}, wantStatus: tfe.RunErrored, wantMsg: "was skipped"},
		{name: "unknown pipeline status", action: ActionPlan, pipeline: pipelineWith("exploded", time.Minute), wantStatus: tfe.RunErrored, wantMsg: "does not know"},
		{name: "unknown job status", action: ActionPlan, pipeline: pipelineWith("running", time.Minute), jobs: []Job{{ID: 7, Name: "tfr:plan", Status: "exploded"}}, wantStatus: tfe.RunErrored, wantMsg: "does not know"},
		{
			name: "failed job", action: ActionPlan, pipeline: pipelineWith("failed", time.Minute),
			jobs: []Job{{ID: 7, Name: "tfr:plan", Status: "failed"}}, wantStatus: tfe.RunErrored, wantMsg: "The tfr:plan job failed",
		},
		{
			name: "failed job lists the errors of its summary", action: ActionPlan, pipeline: pipelineWith("failed", time.Minute),
			jobs:       []Job{{ID: 7, Name: "tfr:plan", Status: "failed"}},
			artifacts:  map[int][]byte{7: erroredSummary(t, testSHA, "Error: creating S3 bucket: `BucketAlreadyExists`")},
			wantStatus: tfe.RunErrored, wantMsg: "The tfr:plan job failed:\n\n```text\nError: creating S3 bucket: 'BucketAlreadyExists'\n```",
		},
		{
			name: "failed job ignores a summary that reports success", action: ActionPlan, pipeline: pipelineWith("failed", time.Minute),
			jobs: []Job{{ID: 7, Name: "tfr:plan", Status: "failed"}}, artifacts: map[int][]byte{7: nil},
			wantStatus: tfe.RunErrored, wantMsg: "The tfr:plan job failed. Its log is in the pipeline.",
		},
		{
			name: "failed job ignores a summary for another commit", action: ActionPlan, pipeline: pipelineWith("failed", time.Minute),
			jobs:       []Job{{ID: 7, Name: "tfr:plan", Status: "failed"}},
			artifacts:  map[int][]byte{7: erroredSummary(t, strings.Repeat("f", 40), "Error: x")},
			wantStatus: tfe.RunErrored, wantMsg: "The tfr:plan job failed. Its log is in the pipeline.",
		},
		{
			name: "failed job whose summary can't be read", action: ActionPlan, pipeline: pipelineWith("failed", time.Minute),
			jobs: []Job{{ID: 7, Name: "tfr:plan", Status: "failed"}}, artErr: errors.New("502"),
			wantStatus: tfe.RunErrored, wantMsg: "The tfr:plan job failed. Its log is in the pipeline.",
		},
		{
			name: "successful job whose summary reports errors", action: ActionPlan, pipeline: pipelineWith("success", time.Minute),
			jobs: []Job{{ID: 7, Name: "tfr:plan", Status: "success"}}, artifacts: map[int][]byte{7: erroredSummary(t, testSHA, "Error: x")},
			wantStatus: tfe.RunErrored, wantMsg: "The tfr:plan job succeeded, but its tfr-summary.json reports errors:\n\n```text\nError: x\n```",
		},
		{
			name: "failed pipeline without the job", action: ActionPlan, pipeline: pipelineWith("failed", time.Minute),
			wantStatus: tfe.RunErrored, wantMsg: "finished (failed) without a tfr:plan job",
		},
		{
			name: "job failed while TFBuddy's pending status holds the pipeline", action: ActionPlan, pipeline: pipelineWith("running", time.Minute),
			jobs: []Job{{ID: 7, Name: "tfr:plan", Status: "failed"}}, wantStatus: tfe.RunErrored, wantMsg: "The tfr:plan job failed",
		},
		{
			name: "job succeeded while TFBuddy's pending status holds the pipeline", action: ActionPlan, pipeline: pipelineWith("running", time.Minute),
			jobs: []Job{{ID: 7, Name: "tfr:plan", Status: "success"}}, artifacts: map[int][]byte{7: nil},
			wantStatus: tfe.RunPlannedAndFinished,
		},
		{
			name: "job succeeded while TFBuddy's failed status fails the pipeline", action: ActionPlan, pipeline: pipelineWith("failed", time.Minute),
			jobs: []Job{{ID: 7, Name: "tfr:plan", Status: "success"}}, artifacts: map[int][]byte{7: nil},
			wantStatus: tfe.RunPlannedAndFinished,
		},
		{
			name: "timed out while running", action: ActionApply, pipeline: pipelineWith("running", 31*time.Minute),
			wantStatus: tfe.RunErrored, wantMsg: "did not finish within 30m0s. TFBuddy did not cancel it",
		},
		{
			name: "success with summary", action: ActionPlan, pipeline: pipelineWith("success", 40*time.Minute),
			jobs: []Job{{ID: 7, Name: "tfr:plan", Status: "success"}}, artifacts: map[int][]byte{7: nil},
			wantStatus: tfe.RunPlannedAndFinished,
		},
		{
			name: "success without the job", action: ActionPlan, pipeline: pipelineWith("success", time.Minute),
			jobs: []Job{{ID: 7, Name: "fmt", Status: "success"}}, wantStatus: tfe.RunErrored, wantMsg: "without a tfr:plan job",
		},
		{
			name: "job still waiting for its resource group in a failed pipeline", action: ActionApply, pipeline: pipelineWith("failed", time.Minute),
			jobs: []Job{{ID: 7, Name: "tfr:apply", Status: "waiting_for_resource"}}, wantStatus: tfe.RunApplyQueued,
		},
		{
			name: "job still waiting past the timeout in a finished pipeline", action: ActionApply, pipeline: pipelineWith("failed", 31*time.Minute),
			jobs: []Job{{ID: 7, Name: "tfr:apply", Status: "pending"}}, wantStatus: tfe.RunErrored, wantMsg: "did not finish within 30m0s",
		},
		{
			name: "pipeline finished without running a manual job", action: ActionPlan, pipeline: pipelineWith("success", time.Minute),
			jobs: []Job{{ID: 7, Name: "tfr:plan", Status: "manual"}}, wantStatus: tfe.RunErrored, wantMsg: `status "manual", and the pipeline finished (success)`,
		},
		{
			name: "job not created yet past the timeout", action: ActionPlan, pipeline: pipelineWith("created", 31*time.Minute),
			wantStatus: tfe.RunErrored, wantMsg: "did not finish within 30m0s",
		},
		{
			name: "missing artifact fails closed", action: ActionPlan, pipeline: pipelineWith("success", time.Minute),
			jobs: []Job{{ID: 7, Name: "tfr:plan", Status: "success"}}, artifacts: map[int][]byte{},
			wantStatus: tfe.RunErrored, wantMsg: "has no tfr-summary.json artifact",
		},
		{
			name: "bad summary fails closed", action: ActionPlan, pipeline: pipelineWith("success", time.Minute),
			jobs: []Job{{ID: 7, Name: "tfr:plan", Status: "success"}}, artifacts: map[int][]byte{7: []byte(`{"workspace":"x"}`)},
			wantStatus: tfe.RunErrored, wantMsg: "was refused: unexpected tfr-summary.json: missing field(s)",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			arts := tt.artifacts
			if b, ok := arts[7]; ok && b == nil {
				arts = map[int][]byte{7: planSummary(t)}
			}
			gl := &fakeGitLab{pipeline: tt.pipeline, jobs: tt.jobs, artifacts: arts, artErr: tt.artErr}
			run, err := newTestClient(gl, tt.action).GetRun(context.Background(), runID)
			require.NoError(t, err)
			assert.Equal(t, tt.wantStatus, run.Status)
			assert.Contains(t, run.Message, tt.wantMsg)
			assert.Equal(t, exampleWS, run.Workspace.Name)
			assert.Equal(t, "zapier", run.Workspace.Organization.Name)
			assert.Equal(t, runID, run.ID)
		})
	}
}

func TestGetRunPlanCounts(t *testing.T) {
	gl := &fakeGitLab{
		pipeline:  pipelineWith("success", time.Minute),
		jobs:      []Job{{ID: 3, Name: "tfr:plan", Status: "failed"}, {ID: 7, Name: "tfr:plan", Status: "success"}},
		artifacts: map[int][]byte{7: planSummary(t)},
	}
	run, err := newTestClient(gl, ActionPlan).GetRun(context.Background(), runID)
	require.NoError(t, err)
	assert.Equal(t, tfe.RunPlannedAndFinished, run.Status, "the latest attempt of the job counts")
	assert.True(t, run.HasChanges)
	assert.Equal(t, 2, run.Plan.ResourceAdditions)
	assert.Equal(t, 1, run.Plan.ResourceChanges)
	assert.Equal(t, 1, run.Plan.ResourceDestructions)
	assert.Equal(t, 1, run.Plan.ResourceImports)

	raw, err := newTestClient(gl, ActionPlan).GetSummary(context.Background(), runID)
	require.NoError(t, err)
	assert.Equal(t, planSummary(t), raw)
}

// A plan that only forgets asks for an apply, which drops the objects from the
// state; it reads as changes, never as a destroy.
func TestGetRunForgetOnlyPlanHasChanges(t *testing.T) {
	forget := summaryJSON(t, func(m map[string]any) {
		m["add"], m["change"], m["destroy"], m["import"], m["forget"] = 0, 0, 0, 0, 1
		m["resources"] = []map[string]any{{"address": "vault_generic_secret.s", "action": "forget"}}
	})
	gl := &fakeGitLab{
		pipeline:  pipelineWith("success", time.Minute),
		jobs:      []Job{{ID: 7, Name: "tfr:plan", Status: "success"}},
		artifacts: map[int][]byte{7: forget},
	}
	run, err := newTestClient(gl, ActionPlan).GetRun(context.Background(), runID)
	require.NoError(t, err)
	assert.Equal(t, tfe.RunPlannedAndFinished, run.Status)
	assert.True(t, run.HasChanges)
	assert.True(t, run.Plan.HasChanges)
	assert.Equal(t, 0, run.Plan.ResourceDestructions)
}

func TestGetRunApply(t *testing.T) {
	applied := summaryJSON(t, func(m map[string]any) { m["action"] = "apply"; m["status"] = "applied" })
	gl := &fakeGitLab{
		pipeline:  pipelineWith("success", time.Minute),
		jobs:      []Job{{ID: 9, Name: "tfr:apply", Status: "success"}},
		artifacts: map[int][]byte{9: applied},
	}
	run, err := newTestClient(gl, ActionApply).GetRun(context.Background(), runID)
	require.NoError(t, err)
	assert.Equal(t, tfe.RunApplied, run.Status)
	assert.Equal(t, 2, run.Apply.ResourceAdditions)
	assert.Equal(t, 1, run.Apply.ResourceImports)
	assert.True(t, run.AutoApply)

	gl.artifacts[9] = planSummary(t)
	run, err = newTestClient(gl, ActionApply).GetRun(context.Background(), runID)
	require.NoError(t, err)
	assert.Equal(t, tfe.RunErrored, run.Status)
}

func TestGetRunTransientErrors(t *testing.T) {
	c := newTestClient(&fakeGitLab{getErr: errors.New("502")}, ActionPlan)
	_, err := c.GetRun(context.Background(), runID)
	assert.Error(t, err, "GitLab being unreadable is retried by the poller, not reported as a failure")

	c = newTestClient(&fakeGitLab{pipeline: pipelineWith("success", time.Minute), jobsErr: errors.New("502")}, ActionPlan)
	_, err = c.GetRun(context.Background(), runID)
	assert.Error(t, err)

	c = newTestClient(&fakeGitLab{pipeline: pipelineWith("running", time.Minute)}, ActionPlan)
	_, err = c.GetRun(context.Background(), "tfr-999-1")
	assert.ErrorContains(t, err, "metadata")

	_, err = c.GetRun(context.Background(), "run-abc")
	assert.Error(t, err)

	_, err = c.GetSummary(context.Background(), runID)
	assert.ErrorContains(t, err, "has no summary")
}

func TestDetectBackendThroughAPI(t *testing.T) {
	dir := "services/example/staging/us-east-1"
	gl := &fakeGitLab{files: map[string][]byte{
		dir + "/terraform.tf":         []byte(s3Backend),
		dir + "/main.tf":              []byte(resources),
		dir + "/cell.auto.tfvars":     []byte(`vpc_id = "x"`),
		dir + "/README.md":            []byte("docs"),
		"services/exampleWS/other.tf": []byte(cloudBlock),
		dir + "/files/policy.json":    []byte("{}"),
	}}
	d, err := newTestClient(gl, ActionPlan).DetectBackend(context.Background(), "example/terraform", dir, testSHA)
	require.NoError(t, err)
	assert.True(t, d.Runner())
	assert.ElementsMatch(t, []string{dir + "/terraform.tf", dir + "/main.tf"}, gl.reads, "only the root's own .tf files are read")

	gl = &fakeGitLab{listErr: errors.New("500")}
	_, err = newTestClient(gl, ActionPlan).DetectBackend(context.Background(), "p", dir, testSHA)
	assert.ErrorContains(t, err, "could not list")

	gl = &fakeGitLab{files: map[string][]byte{dir + "/terraform.tf": []byte(s3Backend)}, readErr: errors.New("500")}
	_, err = newTestClient(gl, ActionPlan).DetectBackend(context.Background(), "p", dir, testSHA)
	assert.ErrorContains(t, err, "could not read")

	many := map[string][]byte{}
	for i := 0; i <= maxTerraformFiles; i++ {
		many[fmt.Sprintf("%s/f%03d.tf", dir, i)] = []byte("")
	}
	_, err = newTestClient(&fakeGitLab{files: many}, ActionPlan).DetectBackend(context.Background(), "p", dir, testSHA)
	assert.ErrorContains(t, err, "more than")

	big := map[string][]byte{dir + "/main.tf": []byte(strings.Repeat("#", maxTerraformFileBytes+1))}
	_, err = newTestClient(&fakeGitLab{files: big}, ActionPlan).DetectBackend(context.Background(), "p", dir, testSHA)
	assert.ErrorContains(t, err, "larger than")

	_, err = newTestClient(&fakeGitLab{files: map[string][]byte{dir + "/README.md": []byte("docs")}}, ActionPlan).DetectBackend(context.Background(), "p", dir, testSHA)
	assert.ErrorContains(t, err, "has no Terraform files", "a root without Terraform files never falls back to TFC")

	gl = &fakeGitLab{listErr: fmt.Errorf("%s not found: %w", dir, ErrNotFound)}
	_, err = newTestClient(gl, ActionPlan).DetectBackend(context.Background(), "p", dir, testSHA)
	assert.ErrorIs(t, err, ErrNotFound, "a missing or unreadable root is an error, not an empty one")

	gl = &fakeGitLab{files: map[string][]byte{
		dir + "/terraform.tf":         []byte(s3Backend),
		dir + "/.backend_override.tf": []byte(cloudBlock),
	}}
	d, err = newTestClient(gl, ActionPlan).DetectBackend(context.Background(), "p", dir, testSHA)
	require.NoError(t, err)
	assert.True(t, d.Runner())
	assert.Equal(t, []string{dir + "/terraform.tf"}, gl.reads)
}

func TestDetectBackendThroughAPIStopsAtTFCBackend(t *testing.T) {
	dir := "workspaces/production/global-us-east-1"
	files := map[string][]byte{dir + "/terraform.tf": []byte(remoteBackend)}
	for i := 0; i < 300; i++ {
		files[fmt.Sprintf("%s/svc%03d.tf", dir, i)] = []byte(resources)
	}
	gl := &fakeGitLab{files: files}
	d, err := newTestClient(gl, ActionPlan).DetectBackend(context.Background(), "p", dir, testSHA)
	require.NoError(t, err, "a root past the file cap still reaches Terraform Cloud")
	assert.Equal(t, "remote", d.Backend)
	assert.Equal(t, []string{dir + "/terraform.tf"}, gl.reads, "one read for a Terraform Cloud root")

	gl = &fakeGitLab{
		files: map[string][]byte{
			dir + "/a.tf":    []byte(resources),
			dir + "/big.tf":  []byte(strings.Repeat("#", maxTerraformFileBytes+1)),
			dir + "/zzz.tf":  []byte(cloudBlock),
			dir + "/main.tf": []byte(resources),
		},
		readErrs: map[string]error{dir + "/a.tf": errors.New("500")},
	}
	d, err = newTestClient(gl, ActionPlan).DetectBackend(context.Background(), "p", dir, testSHA)
	require.NoError(t, err, "files that can't be read don't block a Terraform Cloud root")
	assert.Equal(t, BackendCloud, d.Backend)

	gl = &fakeGitLab{
		files: map[string][]byte{
			dir + "/terraform.tf": []byte(s3Backend),
			dir + "/a.tf":         []byte(resources),
		},
		readErrs: map[string]error{dir + "/a.tf": errors.New("500")},
	}
	_, err = newTestClient(gl, ActionPlan).DetectBackend(context.Background(), "p", dir, testSHA)
	assert.ErrorContains(t, err, "could not read", "an S3 root still needs every file")

	gl = &fakeGitLab{
		files:    map[string][]byte{dir + "/terraform.tf": []byte(remoteBackend), dir + "/main.tf": []byte(resources)},
		readErrs: map[string]error{dir + "/terraform.tf": errors.New("500")},
	}
	_, err = newTestClient(gl, ActionPlan).DetectBackend(context.Background(), "p", dir, testSHA)
	assert.ErrorContains(t, err, "could not read", "an unreadable terraform block leaves the backend unknown")
}

func TestGetRunPipelineGoneIsTerminal(t *testing.T) {
	run, err := newTestClient(&fakeGitLab{getErr: ErrNotFound}, ActionPlan).GetRun(context.Background(), runID)
	require.NoError(t, err, "a deleted or unreadable pipeline ends the run instead of being polled forever")
	assert.Equal(t, tfe.RunErrored, run.Status)
	assert.Contains(t, run.Message, "can no longer read pipeline 456")
	assert.Equal(t, exampleWS, run.Workspace.Name)
}

func TestGetRunReadFailuresStayRetryablePastTimeout(t *testing.T) {
	gl := &fakeGitLab{pipeline: pipelineWith("running", 31*time.Minute), jobsErr: errors.New("502")}
	_, err := newTestClient(gl, ActionPlan).GetRun(context.Background(), runID)
	assert.Error(t, err)

	inTime := now.Add(-15 * time.Minute)
	gl = &fakeGitLab{
		pipeline: pipelineWith("success", 40*time.Minute),
		jobs:     []Job{{ID: 7, Name: "tfr:plan", Status: "success", FinishedAt: inTime}},
		artErr:   errors.New("502 Bad Gateway"),
	}
	c := newTestClient(gl, ActionPlan)
	_, err = c.GetRun(context.Background(), runID)
	require.Error(t, err, "a job that finished in time is not errored for a read failure")

	gl.artErr = nil
	gl.artifacts = map[int][]byte{7: planSummary(t)}
	run, err := c.GetRun(context.Background(), runID)
	require.NoError(t, err)
	assert.Equal(t, tfe.RunPlannedAndFinished, run.Status)
}

// Methods fakeTFC doesn't override panic on the nil embedded client.
type fakeTFC struct {
	tfc_api.ApiClient
	calls []string
}

func (f *fakeTFC) GetRun(_ context.Context, id string) (*tfe.Run, error) {
	f.calls = append(f.calls, "GetRun "+id)
	return &tfe.Run{ID: id}, nil
}

func (f *fakeTFC) GetPlanOutput(id string) ([]byte, error) {
	f.calls = append(f.calls, "GetPlanOutput "+id)
	return []byte("{}"), nil
}

func (f *fakeTFC) GetCostEstimate(_ context.Context, id string) (*tfe.CostEstimate, error) {
	f.calls = append(f.calls, "GetCostEstimate "+id)
	return &tfe.CostEstimate{ID: id}, nil
}

func (f *fakeTFC) GetWorkspaceByName(_ context.Context, org, name string) (*tfe.Workspace, error) {
	f.calls = append(f.calls, "GetWorkspaceByName "+org+"/"+name)
	return &tfe.Workspace{ID: "ws-1"}, nil
}

func TestRouter(t *testing.T) {
	tfc := &fakeTFC{}
	gl := &fakeGitLab{pipeline: pipelineWith("running", time.Minute), jobs: []Job{{ID: 7, Name: "tfr:plan", Status: "running"}}}
	settings := Settings{Enabled: true, Workspaces: []string{"zapier/" + exampleWS}, PipelineTimeout: time.Hour}
	r := NewRouter(tfc, newTestClient(gl, ActionPlan), UnavailableLockStore{Err: errors.New("x")}, settings)
	ctx := context.Background()

	got, err := r.GetRun(ctx, "run-abcdefghijklmnop")
	require.NoError(t, err)
	assert.Equal(t, "run-abcdefghijklmnop", got.ID)

	got, err = r.GetRun(ctx, runID)
	require.NoError(t, err)
	assert.Equal(t, tfe.RunPlanning, got.Status)

	b, err := r.GetPlanOutput("plan-abc")
	require.NoError(t, err)
	assert.Equal(t, []byte("{}"), b)

	_, err = r.GetPlanOutput(runID)
	assert.ErrorContains(t, err, "has no summary", "a running pipeline has no summary yet")

	ce, err := r.GetCostEstimate(ctx, runID)
	require.NoError(t, err)
	assert.Nil(t, ce)
	ce, err = r.GetCostEstimate(ctx, "ce-1")
	require.NoError(t, err)
	assert.Equal(t, "ce-1", ce.ID)

	ws, err := r.GetWorkspaceByName(ctx, "zapier", exampleWS)
	require.NoError(t, err)
	assert.Equal(t, "ws-1", ws.ID)

	assert.Equal(t, []string{
		"GetRun run-abcdefghijklmnop",
		"GetPlanOutput plan-abc",
		"GetCostEstimate ce-1",
		"GetWorkspaceByName zapier/" + exampleWS,
	}, tfc.calls, "only Terraform Cloud IDs reach Terraform Cloud")

	assert.True(t, r.IsRunnerWorkspace("zapier", exampleWS))
	assert.False(t, r.IsRunnerWorkspace("zapier", "other"))
	_, _, err = r.Locks().Get("zapier", exampleWS)
	assert.Error(t, err)
}

func TestRouterWithRunnerModeOff(t *testing.T) {
	tfc := &fakeTFC{}
	gl := &fakeGitLab{pipeline: pipelineWith("running", time.Minute), jobs: []Job{{ID: 7, Name: "tfr:plan", Status: "running"}}}
	settings := Settings{Enabled: false, AllWorkspaces: true, PipelineTimeout: time.Hour}
	r := NewRouter(tfc, newTestClient(gl, ActionPlan), UnavailableLockStore{Err: ErrRunnerOff}, settings)
	ctx := context.Background()

	got, err := r.GetRun(ctx, runID)
	require.NoError(t, err)
	assert.Equal(t, tfe.RunPlanning, got.Status, "a run started before runner mode was turned off is still read from GitLab")
	assert.Empty(t, tfc.calls)

	assert.False(t, r.IsRunnerWorkspace("zapier", exampleWS), "nothing new runs in runner mode")
	_, err = r.StartPipeline(ctx, validRequest())
	require.ErrorIs(t, err, ErrRunnerOff)
	assert.Empty(t, gl.created)
	require.ErrorIs(t, r.CheckApprovedHead(ctx, "example/terraform", 42, testSHA), ErrRunnerOff,
		"nothing runner mode decides proceeds while it is off")
}

func TestRouterGuardedFiles(t *testing.T) {
	settings := Settings{Enabled: true, AllWorkspaces: true, PipelineTimeout: time.Hour, GuardedPaths: DefaultGuardedPaths}
	r := NewRouter(&fakeTFC{}, newTestClient(&fakeGitLab{}, ActionPlan), UnavailableLockStore{Err: errors.New("x")}, settings)
	assert.Equal(t, []string{".gitlab-ci.yml", "scripts/tfr/plan.sh"},
		r.GuardedFiles([]string{"services/a/tags.auto.tfvars.json", ".gitlab-ci.yml", "scripts/tfr/plan.sh"}))
	assert.Empty(t, r.GuardedFiles([]string{"services/a/main.tf"}))
}

func TestGetRunTimeoutIsStable(t *testing.T) {
	created := 40 * time.Minute // pipeline age; the timeout is 30m
	late := now.Add(-5 * time.Minute)
	inTime := now.Add(-15 * time.Minute)
	tests := []struct {
		name       string
		pipeline   *Pipeline
		jobs       []Job
		wantStatus tfe.RunStatus
	}{
		{
			name:       "job succeeded after the timeout",
			pipeline:   pipelineWith("success", created),
			jobs:       []Job{{ID: 7, Name: "tfr:plan", Status: "success", FinishedAt: late}},
			wantStatus: tfe.RunErrored,
		},
		{
			name:       "job canceled after the timeout",
			pipeline:   pipelineWith("canceled", created),
			jobs:       []Job{{ID: 7, Name: "tfr:plan", Status: "canceled", FinishedAt: late}},
			wantStatus: tfe.RunErrored,
		},
		{
			name: "pipeline canceled without a job after the timeout",
			pipeline: func() *Pipeline {
				p := pipelineWith("canceled", created)
				p.FinishedAt = late
				return p
			}(),
			wantStatus: tfe.RunErrored,
		},
		{
			name:       "job succeeded within the timeout, read after it",
			pipeline:   pipelineWith("success", created),
			jobs:       []Job{{ID: 7, Name: "tfr:plan", Status: "success", FinishedAt: inTime}},
			wantStatus: tfe.RunPlannedAndFinished,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gl := &fakeGitLab{pipeline: tt.pipeline, jobs: tt.jobs, artifacts: map[int][]byte{7: planSummary(t)}}
			run, err := newTestClient(gl, ActionPlan).GetRun(context.Background(), runID)
			require.NoError(t, err)
			assert.Equal(t, tt.wantStatus, run.Status)
			if tt.wantStatus == tfe.RunErrored {
				assert.Contains(t, run.Message, "did not finish within 30m0s")
			}
		})
	}
}
