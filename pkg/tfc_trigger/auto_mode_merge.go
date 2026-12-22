package tfc_trigger

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/rs/zerolog/log"
	"github.com/zapier/tfbuddy/pkg/runstream"
	"github.com/zapier/tfbuddy/pkg/utils"
	"go.opentelemetry.io/otel"
)

// autoModeMergeAction is the dispatch claim action of the merge of an Auto
// Mode MR that has nothing to apply. A redelivery of the approval that merged
// it finds the claim taken and merges nothing again.
const autoModeMergeAction = "merge"

// mergeUnchangedAutoModeMR merges an approved Auto Mode MR whose class plans
// of the head commit all passed without changes. A runner plan without
// changes posts no TFR/apply status, and there is nothing to apply, so TFBuddy
// merges the MR instead of starting apply pipelines that would change
// nothing. workspaces are the MR's affected workspaces, and blocked the ones
// whose paths the target branch changed since the MR's branch diverged.
//
// Like an apply, the merge takes each workspace's runner lock for the MR
// until it merges. Another MR that holds one has applied its own changes and
// not merged them yet; merging this MR in between would change the target
// branch of a workspace whose state is ahead of it, and that MR's divergence
// check has already run. A lock someone else holds refuses the merge, and
// the MR stays in Auto Mode: nothing was applied.
//
// It reports whether it handled the approval. It does not when the recorded
// class plans are not all finished, passed and without changes for this
// class and these workspaces: the approval then applies as usual, through the
// runner apply path. Once it handles the approval, nothing is applied,
// whatever the error.
func (t *TFCTrigger) mergeUnchangedAutoModeMR(ctx context.Context, workspaces []*TFCWorkspace, blocked map[string]struct{}) (bool, error) {
	if !t.cfg.AutoMode || t.GetAction() != ApplyAction {
		return false, nil
	}
	ctx, span := otel.Tracer(t.tracerName()).Start(ctx, "mergeUnchangedAutoModeMR")
	defer span.End()

	sha := t.GetCommitSHA()
	logger := log.With().Str("project", t.GetProjectNameWithNamespace()).Int("mergeRequestID", t.GetMergeRequestIID()).
		Str("commitSHA", sha).Str("class", t.cfg.ChangeClass).Logger()

	state, err := t.runstream.GetClassPlans(t.classPlanRef())
	switch {
	case errors.Is(err, runstream.ErrClassPlansNotFound):
		return false, nil
	case err != nil:
		span.RecordError(err)
		return true, utils.CreatePermanentError(fmt.Errorf("could not read the class plans of commit %s, so nothing was applied or merged: %w", shortSHA(sha), err))
	}
	if !state.Finished || state.Class != t.cfg.ChangeClass || !state.NoChanges() || !sameWorkspaceSet(state, t.cfg.ClassWorkspaces) {
		return false, nil
	}

	if len(blocked) > 0 {
		names := make([]string, 0, len(blocked))
		for name := range blocked {
			names = append(names, "`"+name+"`")
		}
		slices.Sort(names)
		reason := fmt.Sprintf("the target branch changed the paths of %s since its branch diverged, so its plans without changes may be stale", strings.Join(names, ", "))
		if err := t.fallBackToManualMode(ctx, reason, true); err != nil {
			logger.Error().Err(err).Msg("could not fall back to Manual Mode")
		}
		return true, utils.CreatePermanentError(fmt.Errorf("refusing to merge this MR without an apply: %s. Rebase it", reason))
	}

	trigger := t.dispatchTrigger()
	if trigger == "" {
		return true, utils.CreatePermanentError(errors.New("refusing to merge this MR without an apply: the approval has no stable GitLab delivery ID"))
	}
	claimed, err := t.runstream.ClaimWorkspaceDispatch(runstream.WorkspaceDispatchClaim{
		VcsProvider:  t.GetVcsProvider(),
		Project:      t.GetProjectNameWithNamespace(),
		MergeRequest: t.GetMergeRequestIID(),
		CommitSHA:    sha,
		Action:       autoModeMergeAction,
		Trigger:      trigger,
	})
	if err != nil {
		span.RecordError(err)
		return true, utils.CreatePermanentError(fmt.Errorf("could not record the merge, so this MR was not merged: %w", err))
	}
	if !claimed {
		logger.Info().Str("trigger", trigger).Msg("an earlier delivery of this approval already merged the MR")
		return true, nil
	}

	// The same check an apply makes before it creates its pipeline: the MR
	// targets the default branch, GitLab says it is approved under all of
	// its approval rules, and its head is still sha.
	b, ok := t.runnerBackend()
	if !ok {
		return true, utils.CreatePermanentError(errors.New("refusing to merge this MR without an apply: runner mode is not available"))
	}
	if err := b.CheckApprovedHead(ctx, t.GetProjectNameWithNamespace(), t.GetMergeRequestIID(), sha); err != nil {
		span.RecordError(err)
		return true, utils.CreatePermanentError(fmt.Errorf("refusing to merge this MR without an apply: %w", err))
	}
	for _, ws := range workspaces {
		if err := t.acquireRunnerLock(ctx, b.Locks(), ws); err != nil {
			// The refusal is permanent. Nothing was applied, so the MR stays
			// in Auto Mode: a new approval or `tfc apply` tries again.
			span.RecordError(err)
			return true, fmt.Errorf("refusing to merge this MR without an apply: %w", err)
		}
	}

	if err := t.gl.CreateMergeRequestComment(ctx, t.GetMergeRequestIID(), t.GetProjectNameWithNamespace(), fmt.Sprintf(
		":white_check_mark: **Auto Mode**: every class plan of `%s` (class `%s`) passed without changes, so there is nothing to apply. Merging this MR.",
		sha, t.cfg.ChangeClass)); err != nil {
		logger.Warn().Err(err).Msg("could not post the merge comment")
	}
	if err := t.gl.MergeMRAtSHA(ctx, t.GetMergeRequestIID(), t.GetProjectNameWithNamespace(), sha); err != nil {
		span.RecordError(err)
		return true, utils.CreatePermanentError(fmt.Errorf("could not merge this MR, whose class plans planned no changes: %w. Merge it by hand", err))
	}
	logger.Info().Msg("merged an Auto Mode MR whose class plans planned no changes")
	return true, nil
}

// sameWorkspaceSet reports whether state's class plans are for exactly
// workspaces.
func sameWorkspaceSet(state *runstream.ClassPlanState, workspaces []string) bool {
	if len(state.Workspaces) != len(workspaces) {
		return false
	}
	for _, ws := range workspaces {
		if _, ok := state.Workspaces[ws]; !ok {
			return false
		}
	}
	return true
}
