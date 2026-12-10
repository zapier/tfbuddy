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

// fakeGitLab is an in-memory GitLabAPI. Nothing here talks to GitLab.
type fakeGitLab struct {
	files     map[string][]byte // repo path -> content
	listErr   error
	readErr   error
	reads     []string
	created   []createdPipeline
	createErr error
	// pipelineSHA is the commit created pipelines are on; testSHA if empty.
	pipelineSHA string
	pipeline    *Pipeline
	getErr      error
	jobs        []Job
	jobsErr     error
	artifacts   map[int][]byte
	artErr      error
}

type createdPipeline struct {
	project, ref string
	vars         []Variable
}

// fakeApplyAPI is the apply identity's PipelineCreator.
type fakeApplyAPI struct {
	created     []createdPipeline
	pipelineSHA string
}

func (f *fakeApplyAPI) CreatePipeline(_ context.Context, project, ref string, vars []Variable) (*Pipeline, error) {
	f.created = append(f.created, createdPipeline{project: project, ref: ref, vars: vars})
	sha := f.pipelineSHA
	if sha == "" {
		sha = testSHA
	}
	return &Pipeline{ID: 789, ProjectID: 123, Status: "created", Ref: ref, SHA: sha,
		WebURL: "https://gitlab.com/example/terraform/-/pipelines/789"}, nil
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

func (f *fakeGitLab) GetFile(_ context.Context, _, file, _ string) ([]byte, error) {
	f.reads = append(f.reads, file)
	if f.readErr != nil {
		return nil, f.readErr
	}
	return f.files[file], nil
}

func (f *fakeGitLab) CreatePipeline(_ context.Context, project, ref string, vars []Variable) (*Pipeline, error) {
	f.created = append(f.created, createdPipeline{project: project, ref: ref, vars: vars})
	if f.createErr != nil {
		return nil, f.createErr
	}
	sha := f.pipelineSHA
	if sha == "" {
		sha = testSHA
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
	c := NewClient(gl, apply, meta, Settings{Enabled: true, PipelineTimeout: 30 * time.Minute})
	c.now = func() time.Time { return now }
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
	assert.Equal(t, tfe.RunPending, run.Status)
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
	assert.Len(t, gl.created, 1, "TFBuddy's own client creates plan pipelines")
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
	assert.False(t, run.ConfigurationVersion.Speculative)
	assert.Empty(t, gl.created, "TFBuddy's own client never creates an apply pipeline")
	require.Len(t, apply.created, 1)
	assert.Equal(t, req.Variables(), apply.created[0].vars)
	assert.Equal(t, "apply", apply.created[0].vars[0].Value)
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

	// Plans still work without an apply identity.
	_, err = c.StartPipeline(context.Background(), validRequest())
	require.NoError(t, err)
	assert.Len(t, gl.created, 1)
}

func TestStartPipelineBranchMoved(t *testing.T) {
	moved := "fedcba9876543210fedcba9876543210fedcba98"
	for _, action := range []string{ActionPlan, ActionApply} {
		t.Run(action, func(t *testing.T) {
			gl := &fakeGitLab{pipelineSHA: moved}
			apply := &fakeApplyAPI{pipelineSHA: moved}
			req := validRequest()
			req.Action = action

			run, err := newTestClientWithApply(gl, apply, action).StartPipeline(context.Background(), req)
			assert.Nil(t, run)
			var bm *BranchMovedError
			require.ErrorAs(t, err, &bm)
			assert.Equal(t, action, bm.Action)
			assert.Equal(t, testSHA, bm.SHA)
			assert.Equal(t, moved, bm.PipelineSHA)
			assert.True(t, strings.HasPrefix(err.Error(), "branch moved, plan again:"), err.Error())
			assert.Contains(t, err.Error(), shortSHA(moved))
		})
	}
}

func TestStartPipelineSameCommitInOtherCaseIsNotAMove(t *testing.T) {
	gl := &fakeGitLab{pipelineSHA: strings.ToUpper(testSHA)}
	_, err := newTestClient(gl, ActionPlan).StartPipeline(context.Background(), validRequest())
	require.NoError(t, err)
}

func planSummary(t *testing.T) []byte {
	return summaryJSON(t, nil)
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
		{name: "created", action: ActionPlan, pipeline: pipelineWith("created", time.Minute), wantStatus: tfe.RunPending},
		{name: "pending", action: ActionPlan, pipeline: pipelineWith("pending", time.Minute), wantStatus: tfe.RunPending},
		{name: "waiting for resource group", action: ActionApply, pipeline: pipelineWith("waiting_for_resource", time.Minute), wantStatus: tfe.RunPending},
		{name: "running plan", action: ActionPlan, pipeline: pipelineWith("running", time.Minute), wantStatus: tfe.RunPlanning},
		{name: "running apply", action: ActionApply, pipeline: pipelineWith("running", time.Minute), wantStatus: tfe.RunApplying},
		{name: "canceled", action: ActionPlan, pipeline: pipelineWith("canceled", time.Minute), wantStatus: tfe.RunCanceled, wantMsg: "canceled"},
		{name: "skipped", action: ActionPlan, pipeline: pipelineWith("skipped", time.Minute), wantStatus: tfe.RunErrored, wantMsg: "skipped"},
		{name: "unknown status", action: ActionPlan, pipeline: pipelineWith("exploded", time.Minute), wantStatus: tfe.RunErrored, wantMsg: "does not know"},
		{
			name: "failed names the job", action: ActionPlan, pipeline: pipelineWith("failed", time.Minute),
			jobs: []Job{{ID: 7, Name: "tfr:plan", Status: "failed"}}, wantStatus: tfe.RunErrored, wantMsg: "The tfr:plan job failed",
		},
		{
			name: "failed without the job", action: ActionPlan, pipeline: pipelineWith("failed", time.Minute),
			wantStatus: tfe.RunErrored, wantMsg: "The pipeline failed",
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
			jobs: []Job{{ID: 7, Name: "fmt", Status: "success"}}, wantStatus: tfe.RunErrored, wantMsg: "has no tfr:plan job",
		},
		{
			name: "success but job not successful", action: ActionPlan, pipeline: pipelineWith("success", time.Minute),
			jobs: []Job{{ID: 7, Name: "tfr:plan", Status: "manual"}}, wantStatus: tfe.RunErrored, wantMsg: `status "manual"`,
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
		{
			name: "artifact read keeps failing past the timeout", action: ActionPlan, pipeline: pipelineWith("success", 31*time.Minute),
			jobs: []Job{{ID: 7, Name: "tfr:plan", Status: "success"}}, artErr: errors.New("502 Bad Gateway"),
			wantStatus: tfe.RunErrored, wantMsg: "could not read tfr-summary.json",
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

	// A plan summary in an apply job is someone else's summary.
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

	none, err := newTestClient(&fakeGitLab{files: map[string][]byte{}}, ActionPlan).DetectBackend(context.Background(), "p", dir, testSHA)
	require.NoError(t, err)
	assert.False(t, none.Runner())
}

// fakeTFC records the calls that reach Terraform Cloud. Methods it does not
// override panic on the nil embedded interface, so a stray call fails loudly.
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
	gl := &fakeGitLab{pipeline: pipelineWith("running", time.Minute)}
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
