package vcs

import (
	"fmt"
	"strings"
)

const (
	// PipelineSourceMergeRequestEvent is the GitLab pipeline source for pipelines
	// created by a merge request.
	PipelineSourceMergeRequestEvent = "merge_request_event"
	// PipelineSourcePush is the GitLab pipeline source for pipelines created by
	// a push to a branch.
	PipelineSourcePush = "push"
	// PipelineSourceExternal is the GitLab pipeline source for pipelines created
	// implicitly by the commit status API. TFBuddy produces these whenever it
	// posts a status without a pipeline ID to attach it to.
	PipelineSourceExternal = "external"
	// PipelineSourceAPI is the source of pipelines created through the API,
	// as runner mode creates them.
	PipelineSourceAPI = "api"
	// CommitStatusPrefix prefixes every commit status TFBuddy publishes, which is
	// how TFBuddy's own statuses are told apart from a project's CI jobs.
	CommitStatusPrefix = "TFC/"
	// RunnerCommitStatusPrefix prefixes runner mode's commit statuses.
	RunnerCommitStatusPrefix = "TFR/"
)

// SelectPipelineForCommit returns the pipeline that represents CI for a commit:
// the merge request pipeline when the commit has one, otherwise the newest
// pipeline. It returns nil for an empty list.
//
// GitLab lists pipelines newest first (order_by=id, sort=desc by default), so
// the fallback is the head of the list.
func SelectPipelineForCommit(pipelines []ProjectPipeline) ProjectPipeline {
	for _, p := range pipelines {
		if p.GetSource() == PipelineSourceMergeRequestEvent {
			return p
		}
	}
	if len(pipelines) > 0 {
		return pipelines[0]
	}
	return nil
}

// DescribePipeline renders a pipeline for a merge request comment, as a
// markdown link when GitLab supplied a URL and as plain text when it did not.
func DescribePipeline(p ProjectPipeline) string {
	if url := p.GetWebURL(); url != "" {
		return fmt.Sprintf("[pipeline %d](%s)", p.GetID(), url)
	}
	return fmt.Sprintf("pipeline %d", p.GetID())
}

// IsTFBuddyCommitStatus reports whether a commit status was published by
// TFBuddy rather than by the project's CI.
func IsTFBuddyCommitStatus(s CommitJobStatus) bool {
	return strings.HasPrefix(s.GetName(), CommitStatusPrefix)
}

// IsRunnerCommitStatus reports whether TFBuddy posted s for a runner run.
func IsRunnerCommitStatus(s CommitJobStatus) bool {
	return strings.HasPrefix(s.GetName(), RunnerCommitStatusPrefix)
}
