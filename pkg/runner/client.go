package runner

import (
	"context"
	"errors"
	"fmt"
	"path"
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

// Client runs and reads runner pipelines through the GitLab API.
type Client struct {
	api      GitLabAPI
	meta     MetadataReader
	settings Settings
	now      func() time.Time
}

// NewClient returns a Client. meta is read by GetRun, which only has the run
// ID, to learn the workspace, action and commit the run is for.
func NewClient(api GitLabAPI, meta MetadataReader, settings Settings) *Client {
	return &Client{api: api, meta: meta, settings: settings, now: time.Now}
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
	if len(files) == 0 {
		// Nothing to plan here; Terraform Cloud would be no better, and a
		// root that lost its files must not quietly fall back to it.
		return Detection{}, fmt.Errorf("%s has no Terraform files at %s", dir, shortSHA(sha))
	}
	return DetectBackend(files)
}

// StartPipeline creates the pipeline for req and returns it as a pending run.
func (c *Client) StartPipeline(ctx context.Context, req PipelineRequest) (*tfe.Run, error) {
	if err := req.Validate(); err != nil {
		return nil, fmt.Errorf("refusing to create a pipeline: %w", err)
	}
	p, err := c.api.CreatePipeline(ctx, req.Project, req.Ref, req.Variables())
	if err != nil {
		return nil, err
	}
	if p.ID <= 0 || p.ProjectID <= 0 {
		return nil, fmt.Errorf("GitLab returned a pipeline without an ID")
	}
	if p.SHA != "" && p.SHA != req.SHA {
		// The branch moved between the merge request event and the pipeline.
		// The job runs TFR_SHA, and TFBuddy only accepts a summary for it.
		log.Warn().Str("project", req.Project).Int("pipeline", p.ID).
			Str("pipelineSHA", p.SHA).Str("sha", req.SHA).
			Msg("runner pipeline was created on a newer commit than the one it runs")
	}
	pipelinesCreated.WithLabelValues(req.Action).Inc()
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
	if errors.Is(err, ErrNotFound) {
		// Polling a pipeline that was deleted, or that TFBuddy lost access
		// to, would never end, and the timeout below needs a pipeline.
		run := baseRun(runID, rmd.GetOrganization(), rmd.GetWorkspace(), action, "")
		return errored(run, fmt.Sprintf("TFBuddy can no longer read pipeline %d: it was deleted, or TFBuddy lost access to it.", pipelineID)), nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("could not read pipeline %d: %w", pipelineID, err)
	}
	run := baseRun(runID, rmd.GetOrganization(), rmd.GetWorkspace(), action, p.WebURL)
	elapsed := c.now().Sub(p.CreatedAt)
	timedOut := !p.CreatedAt.IsZero() && elapsed > c.settings.PipelineTimeout

	// The job decides, not the pipeline's own status. When a commit has no
	// merge request pipeline, TFBuddy's commit statuses can land on the
	// runner pipeline itself, and a pending or failed status there holds or
	// fails the pipeline whatever its job did.
	job, err := c.job(ctx, projectID, pipelineID, action)
	if err != nil {
		if timedOut {
			return errored(run, fmt.Sprintf("could not read the jobs of the pipeline for %s: %v", c.settings.PipelineTimeout, err)), nil, nil
		}
		return nil, nil, err
	}
	name := JobName(action)
	pipelineDone := finishedStatuses[p.Status]
	timeoutMsg := fmt.Sprintf("The pipeline did not finish within %s. TFBuddy did not cancel it: check it before you run `tfc %s` again.",
		c.settings.PipelineTimeout, action)

	// A result that came after the timeout does not count. Once TFBuddy has
	// reported a timeout, a later read must say the same: a run that turned
	// into a success would make the timeout event look stale, and with
	// polling already stopped nothing would report the run at all.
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
		// GitLab has not created the job yet.
		run.Status = tfe.RunPending
	} else {
		switch {
		case job.Status == "success":
			raw, sum, reason, err := c.fetchSummary(ctx, projectID, job, rmd)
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
		case job.Status == "failed":
			return errored(run, fmt.Sprintf("The %s job failed. Its log is in the pipeline.", name)), nil, nil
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
			if pipelineDone {
				// A manual job, for example, that the pipeline finished without.
				return errored(run, fmt.Sprintf("The %s job has status %q, and the pipeline finished (%s) without running it.", name, job.Status, p.Status)), nil, nil
			}
			run.Status = tfe.RunPending
		default:
			return errored(run, fmt.Sprintf("The %s job has status %q, which TFBuddy does not know.", name, job.Status)), nil, nil
		}
	}
	if timedOut {
		return errored(run, timeoutMsg), nil, nil
	}
	return run, nil, nil
}

// finishedStatuses are the GitLab pipeline statuses that do not change again.
var finishedStatuses = map[string]bool{"success": true, "failed": true, "canceled": true, "skipped": true}

// waitingStatuses are the GitLab pipeline and job statuses before running.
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

// fetchSummary returns the summary of the run's job, which succeeded. A
// non-empty reason means there is no summary TFBuddy accepts; an error means
// GitLab could not be read.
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
