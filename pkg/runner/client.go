package runner

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/hashicorp/go-tfe"
	"github.com/rs/zerolog/log"
	"github.com/zapier/tfbuddy/pkg/runstream"
)

// maxTerraformFiles and maxTerraformFileBytes bound what detection reads from
// one root. A root past either limit is refused rather than half-read.
const (
	maxTerraformFiles     = 200
	maxTerraformFileBytes = 1 << 20
)

// MetadataReader reads the run metadata the trigger stored for a run. The
// run stream implements it.
type MetadataReader interface {
	GetRunMeta(runID string) (runstream.RunMetadata, error)
}

// ErrNoApplyIdentity means runner mode has no apply-only GitLab identity
// (TFBUDDY_RUNNER_APPLY_GITLAB_TOKEN is empty or is TFBuddy's own token), so
// it refuses every apply. It never falls back to TFBuddy's own token.
var ErrNoApplyIdentity = errors.New("runner mode has no separate apply identity (TFBUDDY_RUNNER_APPLY_GITLAB_TOKEN)")

// BranchMovedError is returned by StartPipeline when GitLab created the
// pipeline on another commit than the one TFBuddy asked for: the branch moved
// between the merge request event and the pipeline. The CI job refuses a
// TFR_SHA that is not its own commit, so TFBuddy reports the run as failed at
// once instead of polling the pipeline to a generic failure.
type BranchMovedError struct {
	Action string
	// SHA is the commit TFBuddy asked the pipeline to run.
	SHA string
	// PipelineSHA is the commit GitLab created the pipeline on.
	PipelineSHA string
	PipelineURL string
}

func (e *BranchMovedError) Error() string {
	return fmt.Sprintf("branch moved, plan again: this %s was for commit %s, but the branch was already at %s when TFBuddy created the pipeline (%s), and its job does not run a commit it was not asked for",
		e.Action, shortSHA(e.SHA), shortSHA(e.PipelineSHA), e.PipelineURL)
}

// Client runs and reads runner pipelines through the GitLab API.
type Client struct {
	api GitLabAPI
	// apply creates apply pipelines, as an identity of its own; nil when
	// none is configured, and then every apply is refused.
	apply    PipelineCreator
	meta     MetadataReader
	settings Settings
	now      func() time.Time
}

// NewClient returns a Client. api is TFBuddy's own GitLab access: it reads
// roots and pipelines and creates plan pipelines. apply creates apply
// pipelines only, as a separate GitLab identity, so a pipeline that runs
// with TFBuddy's own identity can never pass a trust meant for applies; pass
// nil when there is none. meta is read by GetRun, which only has the run ID,
// to learn the workspace, action and commit the run is for.
func NewClient(api GitLabAPI, apply PipelineCreator, meta MetadataReader, settings Settings) *Client {
	return &Client{api: api, apply: apply, meta: meta, settings: settings, now: time.Now}
}

// CanApply returns ErrNoApplyIdentity when there is no apply identity.
func (c *Client) CanApply() error {
	if c.apply == nil {
		return ErrNoApplyIdentity
	}
	return nil
}

// creator returns the identity that creates action's pipeline.
func (c *Client) creator(action string) (PipelineCreator, error) {
	switch action {
	case ActionPlan:
		return c.api, nil
	case ActionApply:
		if c.apply == nil {
			return nil, ErrNoApplyIdentity
		}
		return c.apply, nil
	default:
		return nil, fmt.Errorf("action %q is neither plan nor apply", action)
	}
}

// DetectBackend reads the Terraform files directly in dir at sha and reports
// the root's backend.
func (c *Client) DetectBackend(ctx context.Context, project, dir, sha string) (Detection, error) {
	names, err := c.api.ListDirectoryFiles(ctx, project, dir, sha)
	if err != nil {
		return Detection{}, fmt.Errorf("could not list %s at %s: %w", dir, shortSHA(sha), err)
	}
	files := map[string][]byte{}
	for _, name := range names {
		if !IsTerraformFile(name) {
			continue
		}
		if len(files) == maxTerraformFiles {
			return Detection{}, fmt.Errorf("%s has more than %d Terraform files", dir, maxTerraformFiles)
		}
		b, err := c.api.GetFile(ctx, project, path.Join(dir, name), sha)
		if err != nil {
			return Detection{}, fmt.Errorf("could not read %s at %s: %w", path.Join(dir, name), shortSHA(sha), err)
		}
		if len(b) > maxTerraformFileBytes {
			return Detection{}, fmt.Errorf("%s is larger than %d bytes", path.Join(dir, name), maxTerraformFileBytes)
		}
		files[name] = b
	}
	return DetectBackend(files)
}

// StartPipeline creates the pipeline for req and returns it as a pending run.
// A plan pipeline is created with TFBuddy's own GitLab access, an apply
// pipeline with the apply identity only. When GitLab creates the pipeline on
// another commit than req.SHA, it returns a *BranchMovedError.
func (c *Client) StartPipeline(ctx context.Context, req PipelineRequest) (*tfe.Run, error) {
	if err := req.Validate(); err != nil {
		return nil, fmt.Errorf("refusing to create a pipeline: %w", err)
	}
	creator, err := c.creator(req.Action)
	if err != nil {
		return nil, fmt.Errorf("refusing to create a pipeline: %w", err)
	}
	p, err := creator.CreatePipeline(ctx, req.Project, req.Ref, req.Variables())
	if err != nil {
		return nil, err
	}
	if p.ID <= 0 || p.ProjectID <= 0 {
		return nil, fmt.Errorf("GitLab returned a pipeline without an ID")
	}
	pipelinesCreated.WithLabelValues(req.Action).Inc()
	if p.SHA != "" && !strings.EqualFold(p.SHA, req.SHA) {
		log.Warn().Str("project", req.Project).Int("pipeline", p.ID).
			Str("pipelineSHA", p.SHA).Str("sha", req.SHA).Str("action", req.Action).
			Msg("runner pipeline was created on another commit than the one it was asked to run")
		return nil, &BranchMovedError{Action: req.Action, SHA: req.SHA, PipelineSHA: p.SHA, PipelineURL: p.WebURL}
	}
	run := baseRun(NewRunID(p.ProjectID, p.ID), req.Organization, req.Workspace, req.Action, p.WebURL)
	run.Status = tfe.RunPending
	return run, nil
}

// baseRun is the Terraform Cloud shaped run every consumer of run events
// reads. Plan.ID and Apply.ID are the run ID, so GetPlanOutput reaches this
// package too, and LogReadURL is the pipeline's web page.
func baseRun(runID, org, workspace, action, webURL string) *tfe.Run {
	return &tfe.Run{
		ID:        runID,
		AutoApply: action == ActionApply,
		ConfigurationVersion: &tfe.ConfigurationVersion{
			Speculative: action == ActionPlan,
		},
		Workspace: &tfe.Workspace{
			Name:         workspace,
			Organization: &tfe.Organization{Name: org},
		},
		Plan:  &tfe.Plan{ID: runID, LogReadURL: webURL},
		Apply: &tfe.Apply{ID: runID, LogReadURL: webURL},
	}
}

// GetRun reads a runner pipeline and reports it in Terraform Cloud's run
// status vocabulary, so the polling, run event, comment and commit status
// code needs no second set of states.
//
// Every way a finished pipeline can fall short of a summary TFBuddy accepts
// (a failed or missing job, a missing artifact, a summary for something
// else) is reported as errored, with the reason in Run.Message. An error
// return means GitLab could not be read; the poller tries again later.
func (c *Client) GetRun(ctx context.Context, runID string) (*tfe.Run, error) {
	run, _, err := c.read(ctx, runID)
	return run, err
}

// GetSummary returns the summary artifact of a run that succeeded, after the
// same checks as GetRun.
func (c *Client) GetSummary(ctx context.Context, runID string) ([]byte, error) {
	run, raw, err := c.read(ctx, runID)
	if err != nil {
		return nil, err
	}
	if raw == nil {
		return nil, fmt.Errorf("run %s has no summary: %s", runID, run.Message)
	}
	return raw, nil
}

func (c *Client) read(ctx context.Context, runID string) (*tfe.Run, []byte, error) {
	projectID, pipelineID, err := ParseRunID(runID)
	if err != nil {
		return nil, nil, err
	}
	rmd, err := c.meta.GetRunMeta(runID)
	if err != nil {
		return nil, nil, fmt.Errorf("could not read the metadata of run %s: %w", runID, err)
	}
	action := rmd.GetAction()
	if action != ActionPlan && action != ActionApply {
		return nil, nil, fmt.Errorf("run %s has action %q", runID, action)
	}
	p, err := c.api.GetPipeline(ctx, projectID, pipelineID)
	if err != nil {
		return nil, nil, fmt.Errorf("could not read pipeline %d: %w", pipelineID, err)
	}
	run := baseRun(runID, rmd.GetOrganization(), rmd.GetWorkspace(), action, p.WebURL)
	elapsed := c.now().Sub(p.CreatedAt)
	timedOut := !p.CreatedAt.IsZero() && elapsed > c.settings.PipelineTimeout

	switch p.Status {
	case "success":
		raw, sum, reason, err := c.fetchSummary(ctx, projectID, pipelineID, rmd)
		if err != nil {
			if timedOut {
				return errored(run, fmt.Sprintf("could not read %s for %s: %v", SummaryArtifactPath, c.settings.PipelineTimeout, err)), nil, nil
			}
			return nil, nil, err
		}
		if reason != "" {
			return errored(run, reason), nil, nil
		}
		fillCounts(run, sum)
		return run, raw, nil
	case "failed":
		return errored(run, c.failedJobs(ctx, projectID, pipelineID, action)), nil, nil
	case "canceled":
		run.Status = tfe.RunCanceled
		run.Message = "The pipeline was canceled."
		return run, nil, nil
	case "skipped":
		return errored(run, fmt.Sprintf("The pipeline was skipped, so no %s job ran.", JobName(action))), nil, nil
	case "running":
		run.Status = tfe.RunPlanning
		if action == ActionApply {
			run.Status = tfe.RunApplying
		}
	case "created", "waiting_for_resource", "preparing", "pending", "scheduled", "manual":
		run.Status = tfe.RunPending
	default:
		return errored(run, fmt.Sprintf("The pipeline has status %q, which TFBuddy does not know.", p.Status)), nil, nil
	}
	if timedOut {
		return errored(run, fmt.Sprintf("The pipeline did not finish within %s. TFBuddy did not cancel it: check it before you run `tfc %s` again.",
			c.settings.PipelineTimeout, action)), nil, nil
	}
	return run, nil, nil
}

func errored(run *tfe.Run, reason string) *tfe.Run {
	run.Status = tfe.RunErrored
	run.Message = reason
	return run
}

func fillCounts(run *tfe.Run, sum *Summary) {
	run.HasChanges = sum.HasChanges()
	if sum.Action == ActionApply {
		run.Status = tfe.RunApplied
		run.Apply.ResourceAdditions = sum.Add
		run.Apply.ResourceChanges = sum.Change
		run.Apply.ResourceDestructions = sum.Destroy
		run.Apply.ResourceImports = sum.Import
		return
	}
	run.Status = tfe.RunPlannedAndFinished
	run.Plan.HasChanges = sum.HasChanges()
	run.Plan.ResourceAdditions = sum.Add
	run.Plan.ResourceChanges = sum.Change
	run.Plan.ResourceDestructions = sum.Destroy
	run.Plan.ResourceImports = sum.Import
}

// fetchSummary returns the summary of the run's job. A non-empty reason
// means the pipeline finished without a summary TFBuddy accepts; an error
// means GitLab could not be read.
func (c *Client) fetchSummary(ctx context.Context, projectID, pipelineID int, rmd runstream.RunMetadata) (raw []byte, sum *Summary, reason string, err error) {
	job, err := c.job(ctx, projectID, pipelineID, rmd.GetAction())
	if err != nil {
		return nil, nil, "", err
	}
	name := JobName(rmd.GetAction())
	if job == nil {
		return nil, nil, fmt.Sprintf("The pipeline has no %s job, so there is no plan to show.", name), nil
	}
	if job.Status != "success" {
		return nil, nil, fmt.Sprintf("The %s job has status %q.", name, job.Status), nil
	}
	raw, err = c.api.GetJobArtifact(ctx, projectID, job.ID, SummaryArtifactPath, MaxSummaryBytes+1)
	if errors.Is(err, ErrNotFound) {
		return nil, nil, fmt.Sprintf("The %s job succeeded but has no %s artifact. TFBuddy does not report a plan it cannot read.", name, SummaryArtifactPath), nil
	}
	if err != nil {
		return nil, nil, "", fmt.Errorf("could not read %s of job %d: %w", SummaryArtifactPath, job.ID, err)
	}
	sum, err = ParseSummary(raw, ExpectationFor(rmd))
	if err != nil {
		return nil, nil, fmt.Sprintf("The %s job's %s was refused: %v.", name, SummaryArtifactPath, err), nil
	}
	return raw, sum, "", nil
}

// job returns the latest job of the pipeline that runs action, or nil.
func (c *Client) job(ctx context.Context, projectID, pipelineID int, action string) (*Job, error) {
	jobs, err := c.api.ListPipelineJobs(ctx, projectID, pipelineID)
	if err != nil {
		return nil, fmt.Errorf("could not list the jobs of pipeline %d: %w", pipelineID, err)
	}
	var latest *Job
	for i := range jobs {
		if jobs[i].Name == JobName(action) && (latest == nil || jobs[i].ID > latest.ID) {
			latest = &jobs[i]
		}
	}
	return latest, nil
}

// failedJobs names the job that failed, for the merge request note.
func (c *Client) failedJobs(ctx context.Context, projectID, pipelineID int, action string) string {
	job, err := c.job(ctx, projectID, pipelineID, action)
	if err == nil && job != nil && job.Status == "failed" {
		return fmt.Sprintf("The %s job failed. Its log is in the pipeline.", JobName(action))
	}
	return "The pipeline failed. Its jobs' logs say why."
}

// ExpectationFor is what a run's summary must match.
func ExpectationFor(rmd runstream.RunMetadata) Expectation {
	return Expectation{
		Workspace: rmd.GetWorkspace(),
		Action:    rmd.GetAction(),
		SHA:       rmd.GetCommitSHA(),
	}
}

func shortSHA(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}
