package comment_formatter

import (
	"fmt"

	"github.com/hashicorp/go-tfe"
	"github.com/rs/zerolog/log"
	"github.com/zapier/tfbuddy/pkg/runner"
	"github.com/zapier/tfbuddy/pkg/runstream"
	"github.com/zapier/tfbuddy/pkg/terraform_plan"
	"github.com/zapier/tfbuddy/pkg/tfc_api"
	"github.com/zapier/tfbuddy/pkg/utils"
)

// MR_RUNNER_COMMENT_FORMAT heads every reply about a runner run.
const MR_RUNNER_COMMENT_FORMAT = `
### Terraform runner (GitLab CI)
%s
`

// MR_RUNNER_DETAILS_FORMAT is the top note of a runner run's thread. It keeps
// the Status and Run URL labels of MR_RUN_DETAILS_FORMAT, which
// GetOldRunUrls reads to list a workspace's earlier runs.
const MR_RUNNER_DETAILS_FORMAT = `
### Terraform runner (GitLab CI)
**Workspace**: ` + "`%s`" + `<br>
**Command**: %s <br>
**Status**: ` + "`%s`" + `<br>
**Run URL**: [%s](%s) <br>
`

// RunnerOutputLinkText is the text of the link to the pipeline at the end of
// a runner plan note.
const RunnerOutputLinkText = "GitLab CI pipeline"

// formatRunnerRunStatusCommentBody is FormatRunStatusCommentBody for a runner
// run. The plan note has the same counts and resource lists as a Terraform
// Cloud one, read from the tfr-summary.json artifact instead of plan JSON.
// There is no cost estimate, policy check or targeted run in runner mode.
func formatRunnerRunStatusCommentBody(tfc tfc_api.ApiClient, run *tfe.Run, rmd runstream.RunMetadata) (main, toplevel string, resolve bool) {
	wsName := run.Workspace.Name
	url := ""
	if run.Plan != nil {
		url = run.Plan.LogReadURL
	}

	extraInfo := ""
	resolveDiscussion := false

	switch run.Status {
	case tfe.RunPending:
		extraInfo = "Waiting for the GitLab CI pipeline to start."
	case tfe.RunPlanning, tfe.RunApplying:
		// no extra info
	case tfe.RunPlannedAndFinished:
		extraInfo += runnerPlanSummary(tfc, run, rmd, url)
		// Imports count as changes here: an import-only plan must be applied.
		if run.HasChanges {
			extraInfo += getProperApplyText(rmd, wsName)
		} else {
			resolveDiscussion = true
		}
	case tfe.RunApplied:
		extraInfo = fmt.Sprintf(successPlanSummaryFormat, run.Apply.ResourceImports, run.Apply.ResourceAdditions, run.Apply.ResourceChanges, run.Apply.ResourceDestructions)
		resolveDiscussion = true
	case tfe.RunErrored:
		extraInfo = fmt.Sprintf(":no_entry: %s\n\n*See the [%s](%s) for details.*", run.Message, RunnerOutputLinkText, url)
	case tfe.RunCanceled:
		extraInfo = run.Message
	default:
		log.Debug().Str("project", rmd.GetMRProjectNameWithNamespace()).Int("mergeRequestID", rmd.GetMRInternalID()).Str("run_status", string(run.Status)).Msg("No action defined for status.")
		return
	}

	topLevelNoteBody := fmt.Sprintf(
		MR_RUNNER_DETAILS_FORMAT,
		wsName,
		rmd.GetAction(),
		run.Status,
		run.ID, url,
	) + "\n" + utils.FormatTFBuddyMarker(wsName, rmd.GetAction())

	return extraInfo, topLevelNoteBody, resolveDiscussion
}

// runnerPlanSummary renders the plan's resource lists from the summary
// artifact. GetRun accepted that artifact moments ago; if it cannot be read
// again the note falls back to the counts and says so, and the commit status
// (set from the run, not from this note) still asks for an apply.
func runnerPlanSummary(tfc tfc_api.ApiClient, run *tfe.Run, rmd runstream.RunMetadata, url string) string {
	b, err := tfc.GetPlanOutput(run.Plan.ID)
	var sum *runner.Summary
	if err == nil {
		sum, err = runner.ParseSummary(b, runner.ExpectationFor(rmd))
	}
	if err != nil {
		log.Error().Err(err).Str("runID", run.ID).Msg("could not read the runner plan summary for the note")
		return fmt.Sprintf(successPlanSummaryFormat, run.Plan.ResourceImports, run.Plan.ResourceAdditions, run.Plan.ResourceChanges, run.Plan.ResourceDestructions) +
			fmt.Sprintf("\n\n:warning: Could not list the resources. See the [%s](%s).\n", RunnerOutputLinkText, url)
	}
	return "<br>" + terraform_plan.RenderPlanTemplate(sum.TemplateData(url, RunnerOutputLinkText)) + "</br>"
}
