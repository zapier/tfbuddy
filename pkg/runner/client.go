package runner

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"time"

	"github.com/hashicorp/go-tfe"
	"github.com/zapier/tfbuddy/pkg/runstream"
)

// A root module past either limit is refused rather than half-read.
const (
	maxTerraformFiles     = 200
	maxTerraformFileBytes = 1 << 20
)

// MetadataReader reads the metadata stored for a run.
type MetadataReader interface {
	GetRunMeta(runID string) (runstream.RunMetadata, error)
}

// Client runs and reads runner pipelines through the GitLab API.
type Client struct {
	api GitLabAPI
	// apply is a separate GitLab identity, so a plan pipeline's ID token
	// never passes an apply trust. nil refuses every apply.
	apply    PipelineCreator
	meta     MetadataReader
	settings Settings
	now      func() time.Time
	nonce    func() string
	// sleep waits d or until ctx is done.
	sleep func(ctx context.Context, d time.Duration) error
	// approvalReadGrace is how long the approval wait's last reads may run
	// past ApprovalSyncWait.
	approvalReadGrace time.Duration
}

// ErrNoApplyIdentity means there is no separate apply identity, so applies
// are refused rather than created with TFBuddy's own token.
var ErrNoApplyIdentity = errors.New("runner mode has no separate apply identity (TFBUDDY_RUNNER_APPLY_GITLAB_TOKEN)")

// NewClient returns a Client. apply creates apply pipelines only; nil
// refuses applies.
func NewClient(api GitLabAPI, apply PipelineCreator, meta MetadataReader, settings Settings) *Client {
	return &Client{api: api, apply: apply, meta: meta, settings: settings, now: time.Now, nonce: randomNonce, sleep: sleepContext,
		approvalReadGrace: approvalSyncReadGrace}
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// CanApply returns ErrNoApplyIdentity when there is no apply identity.
func (c *Client) CanApply() error {
	if c.apply == nil {
		return ErrNoApplyIdentity
	}
	return nil
}

// DetectBackend reports the backend of the root module in dir at sha.
func (c *Client) DetectBackend(ctx context.Context, project, dir, sha string) (Detection, error) {
	names, err := c.api.ListDirectoryFiles(ctx, project, dir, sha)
	if err != nil {
		return Detection{}, fmt.Errorf("could not list %s at %s: %w", dir, shortSHA(sha), err)
	}
	if !slices.ContainsFunc(names, IsTerraformFile) {
		// Fail closed: a root module without Terraform files never falls back to
		// Terraform Cloud.
		return Detection{}, fmt.Errorf("%s has no Terraform files at %s", dir, shortSHA(sha))
	}
	return detectRoot(names, func(name string) ([]byte, error) {
		file := path.Join(dir, name)
		b, err := c.api.GetFile(ctx, project, file, sha, maxTerraformFileBytes+1)
		if err != nil {
			return nil, fmt.Errorf("could not read %s at %s: %w", file, shortSHA(sha), err)
		}
		if len(b) > maxTerraformFileBytes {
			return nil, fmt.Errorf("%s is larger than %d bytes", file, maxTerraformFileBytes)
		}
		return b, nil
	})
}

// StartPipeline creates the pipeline for req and returns it as a pending run.
// A pipeline GitLab creates on any commit but req.SHA is canceled.
func (c *Client) StartPipeline(ctx context.Context, req PipelineRequest) (*tfe.Run, error) {
	if err := req.Validate(); err != nil {
		return nil, fmt.Errorf("refusing to create a pipeline: %w", err)
	}
	start := c.startPlan
	if req.Action == ActionApply {
		start = c.startApply
	}
	p, err := start(ctx, req)
	if err != nil {
		if errors.Is(err, ErrNoApplyIdentity) {
			return nil, fmt.Errorf("refusing to create a pipeline: %w", err)
		}
		return nil, err
	}
	pipelinesCreated.WithLabelValues(req.Action).Inc()
	run := baseRun(NewRunID(p.ProjectID, p.ID), req.Organization, req.Workspace, req.Action, p.WebURL)
	run.Status = queued(req.Action)
	return run, nil
}

// queued is the status of a run whose job hasn't started. Not RunPending: for
// a plan, the status updater marks the apply failed, and a plan without
// changes never clears it.
func queued(action string) tfe.RunStatus {
	if action == ActionApply {
		return tfe.RunApplyQueued
	}
	return tfe.RunPlanQueued
}

// Plan.ID and Apply.ID are the run ID, so GetPlanOutput also reaches this
// package.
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

// GetRun reports a runner pipeline as a Terraform Cloud run. An error means
// GitLab could not be read.
func (c *Client) GetRun(ctx context.Context, runID string) (*tfe.Run, error) {
	run, _, err := c.read(ctx, runID)
	return run, err
}

// GetSummary returns the summary of a run that succeeded.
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
	if errors.Is(err, ErrNotFound) {
		// A deleted or unreadable pipeline would otherwise be polled forever.
		run := baseRun(runID, rmd.GetOrganization(), rmd.GetWorkspace(), action, "")
		return errored(run, fmt.Sprintf("TFBuddy can no longer read pipeline %d: it was deleted, or TFBuddy lost access to it.", pipelineID)), nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("could not read pipeline %d: %w", pipelineID, err)
	}
	run := baseRun(runID, rmd.GetOrganization(), rmd.GetWorkspace(), action, p.WebURL)
	elapsed := c.now().Sub(p.CreatedAt)
	timedOut := !p.CreatedAt.IsZero() && elapsed > c.settings.PipelineTimeout

	// The job decides, not the pipeline: TFBuddy's own statuses can land on
	// the runner pipeline and hold or fail it.
	// Read failures stay retryable: an errored verdict that a later read
	// turns into success would leave the run unreported.
	job, err := c.job(ctx, projectID, pipelineID, action)
	if err != nil {
		return nil, nil, err
	}
	name := JobName(action)
	pipelineDone := finishedStatuses[p.Status]
	timeoutMsg := fmt.Sprintf("The pipeline did not finish within %s. TFBuddy did not cancel it: check it before you run `tfc %s` again.",
		c.settings.PipelineTimeout, action)

	// A result after the timeout still reports the timeout, so later reads
	// never contradict it.
	finishedAt := p.FinishedAt
	if job != nil {
		finishedAt = job.FinishedAt
	}
	if !p.CreatedAt.IsZero() && !finishedAt.IsZero() && finishedAt.After(p.CreatedAt.Add(c.settings.PipelineTimeout)) {
		return errored(run, timeoutMsg), nil, nil
	}

	if job == nil {
		switch {
		case p.Status == "canceled":
			run.Status = tfe.RunCanceled
			run.Message = "The pipeline was canceled."
			return run, nil, nil
		case pipelineDone:
			return errored(run, fmt.Sprintf("The pipeline finished (%s) without a %s job, so there is nothing to report.", p.Status, name)), nil, nil
		case !waitingStatuses[p.Status] && p.Status != "running":
			return errored(run, fmt.Sprintf("The pipeline has status %q, which TFBuddy does not know.", p.Status)), nil, nil
		}
		run.Status = queued(action)
	} else {
		switch {
		case job.Status == "success":
			raw, sum, reason, err := c.fetchSummary(ctx, projectID, job, rmd)
			if err != nil {
				return nil, nil, err
			}
			if reason != "" {
				return errored(run, reason), nil, nil
			}
			fillCounts(run, sum)
			return run, raw, nil
		case job.Status == "failed":
			return errored(run, c.failureReason(ctx, projectID, job, rmd)), nil, nil
		case job.Status == "canceled":
			run.Status = tfe.RunCanceled
			run.Message = fmt.Sprintf("The %s job was canceled.", name)
			return run, nil, nil
		case job.Status == "skipped":
			return errored(run, fmt.Sprintf("The %s job was skipped, so it did not run.", name)), nil, nil
		case job.Status == "running":
			run.Status = tfe.RunPlanning
			if action == ActionApply {
				run.Status = tfe.RunApplying
			}
		case waitingStatuses[job.Status]:
			// A manual job never starts by itself. Any other waiting job can
			// still run whatever the pipeline's status says, so the job's own
			// status or the timeout decides.
			if pipelineDone && job.Status == "manual" {
				return errored(run, fmt.Sprintf("The %s job has status %q, and the pipeline finished (%s) without running it.", name, job.Status, p.Status)), nil, nil
			}
			run.Status = queued(action)
		default:
			return errored(run, fmt.Sprintf("The %s job has status %q, which TFBuddy does not know.", name, job.Status)), nil, nil
		}
	}
	if timedOut {
		return errored(run, timeoutMsg), nil, nil
	}
	return run, nil, nil
}

var finishedStatuses = map[string]bool{"success": true, "failed": true, "canceled": true, "skipped": true}

var waitingStatuses = map[string]bool{
	"created": true, "waiting_for_resource": true, "preparing": true, "pending": true, "scheduled": true, "manual": true,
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

// A non-empty reason means no acceptable summary; an error means GitLab could
// not be read.
func (c *Client) fetchSummary(ctx context.Context, projectID int, job *Job, rmd runstream.RunMetadata) (raw []byte, sum *Summary, reason string, err error) {
	name := JobName(rmd.GetAction())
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
	if sum.Status == StatusErrored {
		return nil, nil, fmt.Sprintf("The %s job succeeded, but its %s reports errors:\n\n%s", name, SummaryArtifactPath, sum.ErrorText()), nil
	}
	return raw, sum, "", nil
}

// failureReason says why a job failed, with the errors its summary lists
// when it wrote one with StatusErrored. The run fails either way, so a
// summary that can't be read or is refused only leaves the errors out.
func (c *Client) failureReason(ctx context.Context, projectID int, job *Job, rmd runstream.RunMetadata) string {
	name := JobName(rmd.GetAction())
	reason := fmt.Sprintf("The %s job failed. Its log is in the pipeline.", name)
	raw, err := c.api.GetJobArtifact(ctx, projectID, job.ID, SummaryArtifactPath, MaxSummaryBytes+1)
	if err != nil {
		return reason
	}
	sum, err := ParseSummary(raw, ExpectationFor(rmd))
	if err != nil || sum.Status != StatusErrored {
		return reason
	}
	return fmt.Sprintf("The %s job failed:\n\n%s", name, sum.ErrorText())
}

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
