package gitlab

import (
	"context"
	"fmt"

	"github.com/zapier/tfbuddy/pkg/runstream"
)

// fallBackOnErroredAutoModeApply puts the MR of an Auto Mode apply that
// errored in Manual Mode, whatever the error was. The apply job checks the
// class policy again before it applies anything, and TFBuddy cannot tell a
// failed class policy from any other failure of the job: an MR that kept
// TFR_CLASS would fail the same way on every retry. The runner has no policy
// override, so a person takes the MR over. It returns the error when the
// fallback could not be recorded, so that the final event is handled again.
func (p *RunStatusUpdater) fallBackOnErroredAutoModeApply(ctx context.Context, rmd runstream.RunMetadata) error {
	if rmd.GetChangeClass() == "" || rmd.GetAction() != runstream.ApplyAction {
		return nil
	}
	return p.fallBackToManualMode(ctx, rmd, fmt.Sprintf("its apply of `%s` failed (pipeline run `%s`)", rmd.GetWorkspace(), rmd.GetRunID()))
}
