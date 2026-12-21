package gitlab

import (
	"context"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/cenkalti/backoff/v4"
	"github.com/rs/zerolog/log"
	"github.com/zapier/tfbuddy/pkg/runner"
	"github.com/zapier/tfbuddy/pkg/vcs"
	gogitlab "gitlab.com/gitlab-org/api/client-go"
	"go.opentelemetry.io/otel"
)

// maxDescriptionLen mirrors GitLab's own validation:
//
//	validates :ref, :target_url, :description, length: { maximum: 255 }
//
// GitLab rejects an over-long description rather than truncating it, and
// wrapped TFC error strings routinely exceed it, so we cut it ourselves.
const maxDescriptionLen = 255

// buildStateFor maps a provider-agnostic state onto the GitLab build state.
// Every vcs.CommitState has a GitLab equivalent; an unknown value is reported
// as failed rather than silently dropped.
func buildStateFor(state vcs.CommitState) gogitlab.BuildStateValue {
	switch state {
	case vcs.CommitStatePending:
		return gogitlab.Pending
	case vcs.CommitStateRunning:
		return gogitlab.Running
	case vcs.CommitStateSuccess:
		return gogitlab.Success
	case vcs.CommitStateFailed:
		return gogitlab.Failed
	case vcs.CommitStateCanceled:
		return gogitlab.Canceled
	case vcs.CommitStateSkipped:
		return gogitlab.Skipped
	}
	log.Warn().Str("state", string(state)).Msg("unknown commit state, reporting as failed")
	return gogitlab.Failed
}

// commitStateFor is the inverse of buildStateFor, used by the run-event path
// which still speaks gogitlab.BuildStateValue internally.
func commitStateFor(state gogitlab.BuildStateValue) vcs.CommitState {
	switch state {
	case gogitlab.Pending:
		return vcs.CommitStatePending
	case gogitlab.Running:
		return vcs.CommitStateRunning
	case gogitlab.Success:
		return vcs.CommitStateSuccess
	case gogitlab.Canceled:
		return vcs.CommitStateCanceled
	case gogitlab.Skipped:
		return vcs.CommitStateSkipped
	}
	return vcs.CommitStateFailed
}

// truncateDescription cuts s to maxDescriptionLen bytes, backing up to a rune
// boundary so the result is always valid UTF-8.
func truncateDescription(s string) string {
	if len(s) <= maxDescriptionLen {
		return s
	}
	const ellipsis = "..."
	cut := maxDescriptionLen - len(ellipsis)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + ellipsis
}

// SetWorkspaceStatus publishes one TFC/<action>/<workspace> commit status.
// This is the only place in the codebase that builds one.
//
// How long it may take is the caller's to decide, via the context deadline.
// The asynchronous run-event path passes no deadline and keeps the full
// eventual-consistency window, because a GitLab pipeline can take seconds to
// become visible and a status posted too early lands on an unrelated external
// pipeline. Synchronous webhook callers set a short deadline instead, since
// overrunning their JetStream AckWait causes a redelivery.
func (c *GitlabClient) SetWorkspaceStatus(ctx context.Context, ws vcs.WorkspaceStatus) error {
	ctx, span := otel.Tracer("TFC").Start(ctx, "SetWorkspaceStatus")
	defer span.End()

	name := *statusName(ws.Workspace, ws.Action)
	if ws.StatusPrefix != "" {
		name = fmt.Sprintf("%s%v/%s", ws.StatusPrefix, ws.Action, ws.Workspace)
	}
	if err := c.setTFBuddyStatus(ctx, name, ws); err != nil {
		return fmt.Errorf("could not set commit status for workspace %s: %w", ws.Workspace, err)
	}
	return nil
}

// SetClassStatus publishes the TFC/class commit status of an Auto Mode merge
// request. It is placed on the merge request pipeline the same way as a
// workspace status.
func (c *GitlabClient) SetClassStatus(ctx context.Context, cs vcs.ClassStatus) error {
	ctx, span := otel.Tracer("TFC").Start(ctx, "SetClassStatus")
	defer span.End()

	if err := c.setTFBuddyStatus(ctx, vcs.ClassStatusName, vcs.WorkspaceStatus{
		Project:         cs.Project,
		CommitSHA:       cs.CommitSHA,
		MergeRequestIID: cs.MergeRequestIID,
		State:           cs.State,
		Description:     cs.Description,
	}); err != nil {
		return fmt.Errorf("could not set %s commit status: %w", vcs.ClassStatusName, err)
	}
	return nil
}

// setTFBuddyStatus publishes the commit status name for ws's commit, on the
// merge request pipeline when it can find one.
func (c *GitlabClient) setTFBuddyStatus(ctx context.Context, name string, ws vcs.WorkspaceStatus) error {
	state := buildStateFor(ws.State)
	description := ws.Description
	if description == "" {
		description = *descriptionForState(state)
	}
	description = truncateDescription(description)

	status := &gogitlab.SetCommitStatusOptions{
		Name:        &name,
		Context:     &name,
		Description: &description,
		State:       state,
	}
	if ws.TargetURL != "" {
		status.TargetURL = &ws.TargetURL
	}

	// Look up the pipeline ID, since GitLab is eventually consistent. Without
	// one the status lands on a stray "external" pipeline instead of the
	// merge request's.
	//
	// When the caller set a deadline, reserve half of it for the write: a
	// status with no pipeline ID still lands somewhere useful, but a lookup
	// that consumes the whole budget leaves nothing to post with and the
	// workspace disappears entirely — the failure this feature exists to fix.
	lookupCtx := ctx
	if deadline, ok := ctx.Deadline(); ok {
		var cancelLookup context.CancelFunc
		lookupCtx, cancelLookup = context.WithTimeout(ctx, time.Until(deadline)/2)
		defer cancelLookup()
	}

	var pipelineID *int
	if err := backoff.Retry(func() error {
		pipelineID = c.latestPipelineID(lookupCtx, ws.Project, ws.CommitSHA, ws.MergeRequestIID)
		if pipelineID == nil {
			return errNoPipelineStatus
		}
		return nil
	}, backoff.WithContext(configureBackOff(), lookupCtx)); err != nil {
		log.Warn().Str("project", ws.Project).Int("mergeRequestID", ws.MergeRequestIID).
			Msg("no pipeline id for commit; posting status to the implicit external pipeline")
	}
	status.PipelineID = pipelineID

	cs, err := c.SetCommitStatus(ctx, ws.Project, ws.CommitSHA, &GitlabCommitStatusOptions{status})
	if err != nil {
		return err
	}
	log.Debug().Str("project", ws.Project).Int("mergeRequestID", ws.MergeRequestIID).
		Interface("commit_status", cs.Info()).Msg("updated Commit Status")
	return nil
}

// latestPipelineID prefers the merge request pipeline and falls back to the
// newest pipeline for the commit.
func (c *GitlabClient) latestPipelineID(ctx context.Context, project, commitSHA string, mrIID int) *int {
	pipelines, err := c.GetPipelinesForCommit(ctx, project, commitSHA)
	if err != nil {
		log.Error().Str("project", project).Int("mergeRequestID", mrIID).Err(err).
			Msg("could not retrieve pipelines for commit")
		return nil
	}
	log.Trace().Str("project", project).Int("mergeRequestID", mrIID).Int("pipelines", len(pipelines)).Msg("retrieved pipelines for commit")
	selected := vcs.SelectPipelineForCommit(pipelines)
	if selected == nil {
		return nil
	}
	if selected.GetSource() != vcs.PipelineSourceMergeRequestEvent {
		log.Debug().Str("project", project).Int("mergeRequestID", mrIID).
			Msg("No merge request pipeline ID found for the commit. Using latest pipeline ID as fallback...")
	}
	return ptr(selected.GetID())
}

// SetNoWorkspacesStatus implements vcs.GitClient.
//
// GitLab creates a merge request pipeline in the background, often after it
// sends the webhook for the push, so this waits for one: as long as ctx
// allows, and at most configureBackOff's 30 seconds. It only ever passes the
// pipeline ID of a CI pipeline. Without one GitLab would put the status on a
// new "external" pipeline, and on a commit with no CI that pipeline would hold
// nothing but this success. A runner pipeline is not CI either: a success on
// it would sit beside the plan TFBuddy ran, not the project's own jobs.
func (c *GitlabClient) SetNoWorkspacesStatus(ctx context.Context, project, commitSHA string, mrIID int) error {
	ctx, span := otel.Tracer("TFC").Start(ctx, "SetNoWorkspacesStatus")
	defer span.End()

	var pipelineID int
	if err := backoff.Retry(func() error {
		id, ok := c.ciPipelineID(ctx, project, commitSHA, mrIID)
		if !ok {
			return vcs.ErrNoCIPipeline
		}
		pipelineID = id
		return nil
	}, backoff.WithContext(configureBackOff(), ctx)); err != nil {
		return fmt.Errorf("could not post %s on %s: %w", vcs.NoWorkspacesStatusName, commitSHA, vcs.ErrNoCIPipeline)
	}

	status := &gogitlab.SetCommitStatusOptions{
		Name:        ptr(vcs.NoWorkspacesStatusName),
		Context:     ptr(vcs.NoWorkspacesStatusName),
		Description: ptr(vcs.NoWorkspacesStatusDescription),
		State:       gogitlab.Success,
		PipelineID:  &pipelineID,
	}
	if _, err := c.SetCommitStatus(ctx, project, commitSHA, &GitlabCommitStatusOptions{status}); err != nil {
		return fmt.Errorf("could not post %s on %s: %w", vcs.NoWorkspacesStatusName, commitSHA, err)
	}
	log.Debug().Str("project", project).Int("mergeRequestID", mrIID).Str("commitSHA", commitSHA).
		Int("pipelineID", pipelineID).Msg("posted the no-workspaces commit status")
	return nil
}

// ciPipelineID returns the commit's CI pipeline: its merge request pipeline,
// or else its newest pipeline that is neither one GitLab created for commit
// statuses nor a TFBuddy runner pipeline. Runner pipelines are told apart the
// way the apply gate tells them apart (runner.WithoutRunnerPipelines).
func (c *GitlabClient) ciPipelineID(ctx context.Context, project, commitSHA string, mrIID int) (int, bool) {
	pipelines, err := c.GetPipelinesForCommit(ctx, project, commitSHA)
	if err != nil {
		log.Error().Str("project", project).Int("mergeRequestID", mrIID).Err(err).
			Msg("could not retrieve pipelines for commit")
		return 0, false
	}
	ci := make([]vcs.ProjectPipeline, 0, len(pipelines))
	viaAPI := false
	for _, p := range pipelines {
		if p.GetSource() != vcs.PipelineSourceExternal {
			ci = append(ci, p)
			viaAPI = viaAPI || p.GetSource() == vcs.PipelineSourceAPI
		}
	}
	// Only a pipeline created through the API can be a runner pipeline, so
	// the job statuses are only read when there is one.
	if viaAPI {
		statuses, err := c.GetAllCommitJobStatuses(ctx, project, commitSHA)
		if err != nil {
			log.Error().Str("project", project).Int("mergeRequestID", mrIID).Err(err).
				Msg("could not retrieve job statuses for commit")
			return 0, false
		}
		ci = runner.WithoutRunnerPipelines(ci, statuses)
	}
	selected := vcs.SelectPipelineForCommit(ci)
	if selected == nil {
		return 0, false
	}
	return selected.GetID(), true
}
