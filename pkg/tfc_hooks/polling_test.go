package tfc_hooks

import (
	"testing"

	"github.com/hashicorp/go-tfe"
	"github.com/stretchr/testify/assert"
)

// Runner runs wait for their pipeline in plan_queued or apply_queued, so
// polling must go on in those states.
func TestIsRunningKeepsPollingQueuedRuns(t *testing.T) {
	for _, s := range []tfe.RunStatus{tfe.RunPlanQueued, tfe.RunApplyQueued, tfe.RunPending, tfe.RunPlanning, tfe.RunApplying} {
		assert.True(t, isRunning(&tfe.Run{Status: s}), s)
	}
	for _, s := range []tfe.RunStatus{tfe.RunPlannedAndFinished, tfe.RunApplied, tfe.RunErrored, tfe.RunCanceled} {
		assert.False(t, isRunning(&tfe.Run{Status: s}), s)
	}
}
