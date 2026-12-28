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
	"github.com/zapier/tfbuddy/pkg/vcs"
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
// recheck runs that divergence check again.
//
// Like an apply, the merge takes each workspace's runner lock for the MR
// until it merges. Another MR that holds one has applied its own changes and
// not merged them yet; merging this MR in between would change the target
// branch of a workspace whose state is ahead of it, and that MR's divergence
// check has already run. A lock someone else holds refuses the merge, and
// the MR stays in Auto Mode: nothing was applied. A refused merge releases
// the locks it took, so it never holds a workspace another MR waits for;
// a lock the MR already held, from an apply, stays held, and so does one
// another attempt of the MR relied on since the merge took it. So does a merge
// GitLab refuses for good. A merge request that failed otherwise may still
// have been scheduled, so it keeps its locks.
//
// The divergence check runs again once the merge holds every lock: an MR
// that held one may have merged since the first check, and no other MR can
// apply these workspaces now until this one merges.
//
// It reports whether it handled the approval. It does not when the recorded
// class plans are not all finished, passed and without changes for this
// class and these workspaces: the approval then applies as usual, through the
// runner apply path. Once it handles the approval, nothing is applied,
// whatever the error.
func (t *TFCTrigger) mergeUnchangedAutoModeMR(ctx context.Context, workspaces []*TFCWorkspace, blocked map[string]struct{},
	recheck func(context.Context) (map[string]struct{}, error)) (bool, error) {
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
		return true, t.refuseDivergedMerge(ctx, blocked, nil)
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

	var taken []*TFCWorkspace
	// A lock another attempt of this MR, such as a concurrent `tfc apply`,
	// relied on since this merge took it stays held: that attempt needs it.
	release := func() {
		for _, ws := range taken {
			if _, err := t.releaseOwnRunnerLock(b.Locks(), ws); err != nil {
				logger.Error().Err(err).Str("workspace", ws.Name).Msg("could not release a runner lock the refused merge took")
			}
		}
	}
	for _, ws := range workspaces {
		took, err := t.acquireRunnerLock(ctx, b.Locks(), ws)
		if err != nil {
			// The refusal is permanent. Nothing was applied, so the MR stays
			// in Auto Mode: a new approval or `tfc apply` tries again.
			release()
			span.RecordError(err)
			return true, fmt.Errorf("refusing to merge this MR without an apply: %w", err)
		}
		if took {
			taken = append(taken, ws)
		}
	}
	if blocked, err := recheck(ctx); err != nil || len(blocked) > 0 {
		release()
		span.RecordError(err)
		return true, t.refuseDivergedMerge(ctx, blocked, err)
	}

	// Every lock now names this merge's attempt. Another attempt of this MR,
	// such as a concurrent `tfc apply`, that relies on one marks it as its
	// own before it starts its pipeline, and its apply may then be running:
	// this merge must neither set that apply's status to skipped nor merge
	// under it. That attempt merges the MR once it has applied. The locks
	// are checked before the statuses are written and again before the
	// merge is requested.
	ownLocks := func() error {
		ws, err := t.runnerLocksNotOwn(b.Locks(), workspaces)
		switch {
		case err != nil:
			return fmt.Errorf("could not read the runner locks, so this MR was not merged: %w", err)
		case ws != "":
			return fmt.Errorf("refusing to merge this MR without an apply: another attempt of the MR, such as a `tfc apply`, relied on the runner lock of %s since this merge took it, and it merges the MR when it finishes", ws)
		}
		return nil
	}
	if err := ownLocks(); err != nil {
		release()
		span.RecordError(err)
		return true, utils.CreatePermanentError(err)
	}

	// An earlier plan of this commit with changes posted a pending
	// TFR/apply/<workspace> status, and a later plan without changes does
	// not clear it. Left pending, it would hold the merge GitLab schedules
	// below. No apply of this MR runs in a workspace whose lock this merge
	// took, so its apply status becomes skipped. One whose lock the MR
	// already held keeps its status: an apply of the MR may still run there.
	// A status that cannot be written refuses the merge and releases the
	// locks, so that a new approval writes it again.
	for _, ws := range taken {
		if err := t.setRunnerStatusForAction(ctx, ws, ApplyAction, vcs.CommitStateSkipped, "nothing to apply: every class plan passed without changes"); err != nil {
			release()
			span.RecordError(err)
			return true, utils.CreatePermanentError(fmt.Errorf("could not set the TFR/apply status of %s to skipped, so this MR was not merged: %w. Approve it again", ws.Name, err))
		}
	}
	// The merge is requested right after this last check, with no other
	// call in between, and the comment follows it.
	if err := ownLocks(); err != nil {
		release()
		span.RecordError(err)
		return true, utils.CreatePermanentError(err)
	}
	if err := t.gl.MergeMRAtSHA(ctx, t.GetMergeRequestIID(), t.GetProjectNameWithNamespace(), sha); err != nil {
		span.RecordError(err)
		if errors.Is(err, utils.ErrPermanent) {
			// GitLab refused the merge, so nothing will merge. Any other
			// error may come after GitLab scheduled it, and the locks stay.
			release()
		}
		return true, utils.CreatePermanentError(fmt.Errorf("could not merge this MR, whose class plans planned no changes: %w. Merge it by hand", err))
	}
	if err := t.gl.CreateMergeRequestComment(ctx, t.GetMergeRequestIID(), t.GetProjectNameWithNamespace(), fmt.Sprintf(
		":white_check_mark: **Auto Mode**: every class plan of `%s` (class `%s`) passed without changes, so there is nothing to apply. Merging this MR.",
		sha, t.cfg.ChangeClass)); err != nil {
		logger.Warn().Err(err).Msg("could not post the merge comment")
	}
	logger.Info().Msg("merged an Auto Mode MR whose class plans planned no changes")
	return true, nil
}

// refuseDivergedMerge puts the MR in Manual Mode and returns why its merge
// without an apply was refused: the target branch changed the paths of the
// blocked workspaces since the MR's branch diverged, so its plans without
// changes may be stale, or checkErr says why that could not be checked.
func (t *TFCTrigger) refuseDivergedMerge(ctx context.Context, blocked map[string]struct{}, checkErr error) error {
	var reason string
	if checkErr != nil {
		reason = "TFBuddy could not check the target branch for changes to workspace paths"
	} else {
		names := make([]string, 0, len(blocked))
		for name := range blocked {
			names = append(names, "`"+name+"`")
		}
		slices.Sort(names)
		reason = fmt.Sprintf("the target branch changed the paths of %s since its branch diverged, so its plans without changes may be stale", strings.Join(names, ", "))
	}
	if err := t.fallBackToManualMode(ctx, reason, true); err != nil {
		log.Error().Err(err).Str("project", t.GetProjectNameWithNamespace()).Int("mergeRequestID", t.GetMergeRequestIID()).
			Msg("could not fall back to Manual Mode")
	}
	if checkErr != nil {
		return utils.CreatePermanentError(fmt.Errorf("refusing to merge this MR without an apply: %s: %w", reason, checkErr))
	}
	return utils.CreatePermanentError(fmt.Errorf("refusing to merge this MR without an apply: %s. Rebase it", reason))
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
