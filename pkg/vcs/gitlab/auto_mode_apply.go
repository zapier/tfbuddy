package gitlab

import (
	"context"
	"fmt"

	"github.com/zapier/tfbuddy/pkg/runstream"
)

// fallBackOnUnfinishedAutoModeApply puts the MR of an Auto Mode apply that
// errored or was canceled in Manual Mode, whatever the cause; outcome says
// which, as in "failed" or "was canceled". The apply job checks the class
// policy again before it applies anything, and TFBuddy cannot tell a failed
// class policy from any other failure of the job: an MR that kept TFR_CLASS
// would fail the same way on every retry. The runner has no policy override,
// so a person takes the MR over. A canceled apply may have stopped part way
// through its changes, and whoever canceled it stopped automation on
// purpose, so it is not retried automatically either. It returns the error
// when the fallback could not be recorded, so that the final event is
// handled again.
func (p *RunStatusUpdater) fallBackOnUnfinishedAutoModeApply(ctx context.Context, rmd runstream.RunMetadata, outcome string) error {
	if rmd.GetChangeClass() == "" || rmd.GetAction() != runstream.ApplyAction {
		return nil
	}
	return p.fallBackToManualMode(ctx, rmd, fmt.Sprintf("its apply of `%s` %s (pipeline run `%s`)", rmd.GetWorkspace(), outcome, rmd.GetRunID()))
}
