package runner

import "github.com/zapier/tfbuddy/pkg/vcs"

// WithoutRunnerPipelines drops API-created pipelines whose tfr job ran: those
// are TFBuddy's own runner pipelines, not CI. Other pipelines may be real CI,
// even with a manual or skipped tfr job. Pass every status of the commit,
// superseded ones included, so every runner pipeline is found.
func WithoutRunnerPipelines(pipelines []vcs.ProjectPipeline, statuses []vcs.CommitJobStatus) []vcs.ProjectPipeline {
	runnerPipelines := map[int]bool{}
	for _, s := range statuses {
		if s.GetStatus() == "manual" || s.GetStatus() == "skipped" {
			continue
		}
		if s.GetName() == JobName(ActionPlan) || s.GetName() == JobName(ActionApply) {
			runnerPipelines[s.GetPipelineID()] = true
		}
	}
	out := make([]vcs.ProjectPipeline, 0, len(pipelines))
	for _, p := range pipelines {
		if p.GetSource() != vcs.PipelineSourceAPI || !runnerPipelines[p.GetID()] {
			out = append(out, p)
		}
	}
	return out
}
