package comment_formatter

import (
	"context"
	"errors"
	"testing"

	"github.com/hashicorp/go-tfe"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/zapier/tfbuddy/internal/config"
	"github.com/zapier/tfbuddy/pkg/mocks"
	"github.com/zapier/tfbuddy/pkg/runstream"
	"github.com/zapier/tfbuddy/pkg/utils"
)

const (
	runnerTestWS     = "services-example-staging-us-east-1"
	runnerTestRunID  = "tfr-123-456"
	runnerTestSHA    = "0123456789abcdef0123456789abcdef01234567"
	runnerTestURL    = "https://gitlab.com/example/terraform/-/pipelines/456"
	runnerTestPlanJS = `{"workspace":"` + runnerTestWS + `","action":"plan","sha":"` + runnerTestSHA + `","status":"planned",
"add":1,"change":1,"destroy":1,"import":1,"resources":[
{"address":"aws_s3_bucket.new","action":"create"},
{"address":"aws_iam_role.app","action":"update"},
{"address":"aws_sqs_queue.old","action":"delete"},
{"address":"opslevel_tag.owner","action":"import"}]}`
)

func runnerRun(status tfe.RunStatus) *tfe.Run {
	return &tfe.Run{
		ID:        runnerTestRunID,
		Status:    status,
		Workspace: &tfe.Workspace{Name: runnerTestWS, Organization: &tfe.Organization{Name: "zapier"}},
		Plan:      &tfe.Plan{ID: runnerTestRunID, LogReadURL: runnerTestURL},
		Apply:     &tfe.Apply{ID: runnerTestRunID, LogReadURL: runnerTestURL},
	}
}

func runnerMeta(action string, autoMerge bool) *runstream.TFRunMetadata {
	return &runstream.TFRunMetadata{
		RunID:                                runnerTestRunID,
		Organization:                         "zapier",
		Workspace:                            runnerTestWS,
		Action:                               action,
		CommitSHA:                            runnerTestSHA,
		MergeRequestProjectNameWithNamespace: "example/terraform",
		MergeRequestIID:                      42,
		AutoMerge:                            autoMerge,
	}
}

func TestRunnerPlanNote(t *testing.T) {
	ctrl := gomock.NewController(t)
	tfc := mocks.NewMockApiClient(ctrl)
	tfc.EXPECT().GetPlanOutput(runnerTestRunID).Return([]byte(runnerTestPlanJS), nil)
	tfc.EXPECT().GetCostEstimate(gomock.Any(), gomock.Any()).Times(0)

	run := runnerRun(tfe.RunPlannedAndFinished)
	run.HasChanges = true
	run.Plan.ResourceAdditions, run.Plan.ResourceChanges, run.Plan.ResourceDestructions, run.Plan.ResourceImports = 1, 1, 1, 1

	cfg := config.Config{CostEstimateMinDelta: 10}
	main, top, resolve := FormatRunStatusCommentBody(context.Background(), cfg, tfc, run, runnerMeta(runstream.PlanAction, true))

	assert.False(t, resolve, "a plan with changes waits for an apply")
	assert.Contains(t, main, ":seedling: <b>Additions:</b> 1")
	assert.Contains(t, main, "<li><code>aws_s3_bucket.new</code></li>")
	assert.Contains(t, main, "<li><code>aws_iam_role.app</code>")
	assert.Contains(t, main, "<li><code>aws_sqs_queue.old</code></li>")
	assert.Contains(t, main, "<li><code>opslevel_tag.owner</code></li>")
	assert.Contains(t, main, "<b>Plan: </b> 1 to import, 1 to add, 1 to change, 0 to replace and 1 to destroy.")
	assert.Contains(t, main, "See [GitLab CI pipeline]("+runnerTestURL+") for more info.")
	assert.Contains(t, main, "`tfc apply -w "+runnerTestWS+"`")
	assert.Contains(t, main, autoMRMergeSnippet)
	assert.NotContains(t, main, "Terraform Cloud")
	assert.NotContains(t, main, "Cost estimate")

	assert.Contains(t, top, "### Terraform runner (GitLab CI)")
	assert.Contains(t, top, "**Workspace**: `"+runnerTestWS+"`<br>")
	assert.Contains(t, top, "**Status**: `planned_and_finished`<br>")
	assert.Contains(t, top, "**Run URL**: ["+runnerTestRunID+"]("+runnerTestURL+") <br>")
	assert.Contains(t, top, utils.FormatTFBuddyMarker(runnerTestWS, "plan"))
	assert.NotContains(t, top, "app.terraform.io")

	assert.Equal(t, "["+runnerTestRunID+"]("+runnerTestURL+") ", utils.CaptureSubstring(top, utils.URL_RUN_PREFIX, utils.URL_RUN_SUFFIX))
	assert.Equal(t, "`planned_and_finished`", utils.CaptureSubstring(top, utils.URL_RUN_STATUS_PREFIX, utils.URL_RUN_SUFFIX))
}

func TestRunnerPlanNoteWithoutChangesResolves(t *testing.T) {
	ctrl := gomock.NewController(t)
	tfc := mocks.NewMockApiClient(ctrl)
	tfc.EXPECT().GetPlanOutput(runnerTestRunID).Return([]byte(`{"workspace":"`+runnerTestWS+`","action":"plan","sha":"`+runnerTestSHA+`","status":"planned","add":0,"change":0,"destroy":0,"import":0,"resources":[]}`), nil)

	main, _, resolve := FormatRunStatusCommentBody(context.Background(), config.Config{}, tfc, runnerRun(tfe.RunPlannedAndFinished), runnerMeta(runstream.PlanAction, false))
	assert.True(t, resolve)
	assert.Contains(t, main, "<b>Plan: </b> 0 to import, 0 to add, 0 to change, 0 to replace and 0 to destroy.")
	assert.NotContains(t, main, "tfc apply")
}

func TestRunnerPlanNoteFallsBackToCounts(t *testing.T) {
	ctrl := gomock.NewController(t)
	tfc := mocks.NewMockApiClient(ctrl)
	tfc.EXPECT().GetPlanOutput(runnerTestRunID).Return(nil, errors.New("502"))

	run := runnerRun(tfe.RunPlannedAndFinished)
	run.HasChanges = true
	run.Plan.ResourceAdditions = 3
	main, _, resolve := FormatRunStatusCommentBody(context.Background(), config.Config{}, tfc, run, runnerMeta(runstream.PlanAction, false))
	assert.False(t, resolve)
	assert.Contains(t, main, "* Additions: 3")
	assert.Contains(t, main, "Could not list the resources")
	assert.Contains(t, main, "tfc apply")
}

func TestRunnerPlanNoteWithoutResourceList(t *testing.T) {
	ctrl := gomock.NewController(t)
	tfc := mocks.NewMockApiClient(ctrl)
	tfc.EXPECT().GetPlanOutput(runnerTestRunID).Return([]byte(`{"workspace":"`+runnerTestWS+`","action":"plan","sha":"`+runnerTestSHA+`","status":"planned","add":2,"change":1,"destroy":0,"import":1}`), nil)

	run := runnerRun(tfe.RunPlannedAndFinished)
	run.HasChanges = true
	main, _, resolve := FormatRunStatusCommentBody(context.Background(), config.Config{}, tfc, run, runnerMeta(runstream.PlanAction, false))
	assert.False(t, resolve)
	assert.Contains(t, main, "* Imports: 1")
	assert.Contains(t, main, "* Additions: 2")
	assert.Contains(t, main, "* Changes: 1")
	assert.Contains(t, main, "The resources are in the [GitLab CI pipeline]("+runnerTestURL+").")
	assert.NotContains(t, main, "Could not list the resources")
	assert.Contains(t, main, "tfc apply")
}

const runnerTestForgetJS = `{"workspace":"` + runnerTestWS + `","action":"plan","sha":"` + runnerTestSHA + `","status":"planned",
"add":0,"change":1,"destroy":0,"import":0,"forget":2,"resources":[
{"address":"module.app.vault_generic_secret.s","action":"forget"},
{"address":"module.app.aws_iam_user.u","action":"update"},
{"address":"module.app.aws_iam_access_key.k","action":"forget"}]}`

func TestRunnerPlanNoteListsForgets(t *testing.T) {
	ctrl := gomock.NewController(t)
	tfc := mocks.NewMockApiClient(ctrl)
	tfc.EXPECT().GetPlanOutput(runnerTestRunID).Return([]byte(runnerTestForgetJS), nil)

	run := runnerRun(tfe.RunPlannedAndFinished)
	run.HasChanges = true
	main, _, resolve := FormatRunStatusCommentBody(context.Background(), config.Config{}, tfc, run, runnerMeta(runstream.PlanAction, false))

	assert.False(t, resolve, "a plan that forgets waits for an apply")
	assert.Contains(t, main, ":outbox_tray: <b>Forgets:</b> 2 (removed from the state and left in place, not destroyed)\n<ul>\n"+
		"    <li><code>module.app.vault_generic_secret.s</code></li>\n"+
		"    <li><code>module.app.aws_iam_access_key.k</code></li>\n</ul>")
	assert.Contains(t, main, ":boom: <b>Destructions:</b> 0")
	assert.Contains(t, main, "<b>Plan: </b> 0 to import, 0 to add, 1 to change, 0 to replace, 0 to destroy and 2 to forget.")
	assert.Contains(t, main, "tfc apply")
}

func TestRunnerPlanNoteWithoutForgetsHasNoForgets(t *testing.T) {
	ctrl := gomock.NewController(t)
	tfc := mocks.NewMockApiClient(ctrl)
	tfc.EXPECT().GetPlanOutput(runnerTestRunID).Return([]byte(runnerTestPlanJS), nil)

	run := runnerRun(tfe.RunPlannedAndFinished)
	run.HasChanges = true
	main, _, _ := FormatRunStatusCommentBody(context.Background(), config.Config{}, tfc, run, runnerMeta(runstream.PlanAction, false))
	assert.NotContains(t, main, "Forgets")
	assert.NotContains(t, main, "to forget")
}

func TestRunnerPlanNoteWithoutResourceListCountsForgets(t *testing.T) {
	ctrl := gomock.NewController(t)
	tfc := mocks.NewMockApiClient(ctrl)
	tfc.EXPECT().GetPlanOutput(runnerTestRunID).Return([]byte(`{"workspace":"`+runnerTestWS+`","action":"plan","sha":"`+runnerTestSHA+`","status":"planned","add":0,"change":0,"destroy":0,"import":0,"forget":1}`), nil)

	run := runnerRun(tfe.RunPlannedAndFinished)
	run.HasChanges = true
	main, _, resolve := FormatRunStatusCommentBody(context.Background(), config.Config{}, tfc, run, runnerMeta(runstream.PlanAction, false))
	assert.False(t, resolve)
	assert.Contains(t, main, "* Destructions: 0\n  * Forgets: 1 (removed from the state and left in place, not destroyed)")
	assert.Contains(t, main, "tfc apply")
}

func TestRunnerOtherNotes(t *testing.T) {
	ctrl := gomock.NewController(t)
	tfc := mocks.NewMockApiClient(ctrl)

	for _, s := range []tfe.RunStatus{tfe.RunPlanQueued, tfe.RunApplyQueued, tfe.RunPending} {
		main, top, resolve := FormatRunStatusCommentBody(context.Background(), config.Config{}, tfc, runnerRun(s), runnerMeta(runstream.PlanAction, false))
		assert.Contains(t, main, "Waiting for the GitLab CI pipeline", s)
		assert.Contains(t, top, "**Status**: `"+string(s)+"`")
		assert.False(t, resolve)
	}

	errored := runnerRun(tfe.RunErrored)
	errored.Message = "The tfr:plan job succeeded but has no tfr-summary.json artifact."
	var main, top string
	var resolve bool
	main, _, resolve = FormatRunStatusCommentBody(context.Background(), config.Config{}, tfc, errored, runnerMeta(runstream.PlanAction, false))
	assert.Contains(t, main, ":no_entry: The tfr:plan job succeeded but has no tfr-summary.json artifact.")
	assert.Contains(t, main, "[GitLab CI pipeline]("+runnerTestURL+")")
	assert.False(t, resolve)

	applied := runnerRun(tfe.RunApplied)
	applied.Apply.ResourceAdditions, applied.Apply.ResourceImports = 2, 1
	main, top, resolve = FormatRunStatusCommentBody(context.Background(), config.Config{}, tfc, applied, runnerMeta(runstream.ApplyAction, true))
	assert.Contains(t, main, "* Imports: 1")
	assert.Contains(t, main, "* Additions: 2")
	assert.Contains(t, top, "**Command**: apply <br>")
	assert.True(t, resolve)

	canceled := runnerRun(tfe.RunCanceled)
	canceled.Message = "The pipeline was canceled."
	main, _, _ = FormatRunStatusCommentBody(context.Background(), config.Config{}, tfc, canceled, runnerMeta(runstream.PlanAction, false))
	assert.Equal(t, "The pipeline was canceled.", main)

	main, top, _ = FormatRunStatusCommentBody(context.Background(), config.Config{}, tfc, runnerRun(tfe.RunPolicyChecked), runnerMeta(runstream.PlanAction, false))
	assert.Empty(t, main)
	assert.Empty(t, top)
}

func TestTFCNoteUnchangedByRunnerMode(t *testing.T) {
	ctrl := gomock.NewController(t)
	tfc := mocks.NewMockApiClient(ctrl)
	tfc.EXPECT().GetPlanOutput("plan-1").Return([]byte(testPlanJSON), nil)

	run := &tfe.Run{
		ID:        "run-abcdefghijklmnop",
		Status:    tfe.RunPlannedAndFinished,
		Workspace: &tfe.Workspace{Name: "ws", Organization: &tfe.Organization{Name: "zapier"}},
		Plan:      &tfe.Plan{ID: "plan-1"},
	}
	main, top, _ := FormatRunStatusCommentBody(context.Background(), config.Config{}, tfc, run, &runstream.TFRunMetadata{Action: "plan"})
	require.Contains(t, main, "See [Terraform Cloud Output](https://app.terraform.io/app/zapier/workspaces/ws/runs/run-abcdefghijklmnop) for more info.")
	assert.Contains(t, top, "### Terraform Cloud")
	assert.NotContains(t, top, "runner")
}
