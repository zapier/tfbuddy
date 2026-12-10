package tfc_trigger

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/rs/zerolog/log"
	"go.opentelemetry.io/otel"

	"github.com/zapier/tfbuddy/pkg/runner"
	"github.com/zapier/tfbuddy/pkg/utils"
	"github.com/zapier/tfbuddy/pkg/vcs"
)

// runnerBackend returns runner mode when it is wired in. The server only
// wires it in when TFBUDDY_RUNNER_ENABLED is true, and only for GitLab, by
// handing the trigger a runner.Router as its Terraform Cloud client. Without
// it this returns false and every workspace takes the Terraform Cloud path.
func (t *TFCTrigger) runnerBackend() (runner.Backend, bool) {
	if t.GetVcsProvider() != "gitlab" {
		return nil, false
	}
	b, ok := t.tfc.(runner.Backend)
	return b, ok
}

// runnerModeFor reports whether ws runs in runner mode. Only a workspace on
// the runner list is checked, and only its root's terraform block at the
// trigger's commit decides: `backend "s3"` means runner mode, anything else
// means Terraform Cloud as before.
//
// When a listed workspace's backend cannot be read the error is returned and
// the workspace is not run at all: running it in Terraform Cloud after its
// state moved to S3 would plan, or apply, against the old state.
func (t *TFCTrigger) runnerModeFor(ctx context.Context, b runner.Backend, ws *TFCWorkspace) (bool, error) {
	if !b.IsRunnerWorkspace(ws.Organization, ws.Name) {
		return false, nil
	}
	d, err := b.DetectBackend(ctx, t.GetProjectNameWithNamespace(), ws.Dir, t.GetCommitSHA())
	if err != nil {
		return false, fmt.Errorf("could not tell whether workspace %s runs in runner mode: %w", ws.Name, err)
	}
	log.Info().Str("ws", ws.Name).Str("dir", ws.Dir).Str("sha", t.GetCommitSHA()).
		Str("backend", d.String()).Bool("runner", d.Runner()).Msg("detected the root's backend")
	return d.Runner(), nil
}

// runnerDispatchError marks a dispatch error for which runner mode already
// posted a TFR/<action>/<workspace> status, so dispatchWorkspaces does not
// add a TFC/<action>/<workspace> status for a workspace Terraform Cloud
// never saw.
type runnerDispatchError struct {
	err error
}

func (e *runnerDispatchError) Error() string { return e.err.Error() }
func (e *runnerDispatchError) Unwrap() error { return e.err }

// triggerRunnerRunForWorkspace is triggerRunForWorkspace for a runner
// workspace: the same lock, discussion and run metadata steps, with a GitLab
// CI pipeline instead of a Terraform Cloud run.
func (t *TFCTrigger) triggerRunnerRunForWorkspace(ctx context.Context, b runner.Backend, cfgWS *TFCWorkspace, mr vcs.DetailedMR) error {
	ctx, span := otel.Tracer("TFC").Start(ctx, "triggerRunnerRunForWorkspace")
	defer span.End()

	switch t.GetAction() {
	case LockAction:
		return fmt.Errorf("`tfc lock` is not supported for runner workspace %s: runner mode has no workspace lock outside an apply. %w", cfgWS.Name, utils.ErrPermanent)
	case UnlockAction:
		return t.unlockRunnerWorkspace(ctx, b.Locks(), cfgWS, mr)
	case PlanAction, ApplyAction:
	default:
		return fmt.Errorf("run action was not apply or plan. %w", utils.ErrPermanent)
	}
	// The CI job always runs the whole root with the repository's own
	// Terraform version, so these flags would be silently ignored.
	if t.cfg.Target != "" || t.cfg.TFVersion != "" {
		err := fmt.Errorf("`-t` and `-v` are not supported for runner workspace %s. %w", cfgWS.Name, utils.ErrPermanent)
		t.postRunnerWorkspaceStatus(ctx, cfgWS, vcs.CommitStateFailed, err.Error())
		return &runnerDispatchError{err: err}
	}

	fail := func(err error) error {
		t.postRunnerWorkspaceStatus(ctx, cfgWS, vcs.CommitStateFailed, err.Error())
		return &runnerDispatchError{err: err}
	}

	if t.GetAction() == ApplyAction {
		if err := t.acquireRunnerLock(ctx, b.Locks(), cfgWS); err != nil {
			return fail(err)
		}
	}

	disc, err := t.gl.CreateMergeRequestDiscussion(ctx, mr.GetInternalID(),
		t.GetProjectNameWithNamespace(),
		fmt.Sprintf("Starting runner %v (GitLab CI) for Workspace: `%s/%s`.\n", t.GetAction(), cfgWS.Organization, cfgWS.Name)+
			utils.FormatTFBuddyMarker(cfgWS.Name, t.GetAction().String()),
	)
	if err != nil {
		return fail(fmt.Errorf("could not create MR discussion thread for runner status updates. %w", err))
	}
	discussionID := disc.GetDiscussionID()
	var rootNoteID int64
	if len(disc.GetMRNotes()) > 0 {
		rootNoteID = disc.GetMRNotes()[0].GetNoteID()
	}

	run, err := b.StartPipeline(ctx, runner.PipelineRequest{
		Project:         t.GetProjectNameWithNamespace(),
		Ref:             mr.GetSourceBranch(),
		Action:          t.GetAction().String(),
		Dir:             cfgWS.Dir,
		Organization:    cfgWS.Organization,
		Workspace:       cfgWS.Name,
		MergeRequestIID: t.GetMergeRequestIID(),
		SHA:             t.GetCommitSHA(),
	})
	if err != nil {
		err = fmt.Errorf("could not create the runner pipeline. %w", err)
		if _, rerr := t.gl.AddMergeRequestDiscussionReply(ctx, t.GetMergeRequestIID(), t.GetProjectNameWithNamespace(), discussionID,
			fmt.Sprintf(":no_entry: %v", err)); rerr != nil {
			log.Error().Err(rerr).Str("ws", cfgWS.Name).Msg("could not post the pipeline error to the MR thread")
		}
		return fail(err)
	}
	log.Info().Str("RunID", run.ID).Str("Org", cfgWS.Organization).Str("WS", cfgWS.Name).
		Str("action", t.GetAction().String()).Msg("created runner pipeline")

	if err := t.publishRunToStream(ctx, run, cfgWS, discussionID, rootNoteID); err != nil {
		return fail(err)
	}
	return nil
}

// postRunnerWorkspaceStatus posts a TFR/<action>/<workspace> status, the
// runner counterpart of postWorkspaceStatus.
func (t *TFCTrigger) postRunnerWorkspaceStatus(ctx context.Context, ws *TFCWorkspace, state vcs.CommitState, description string) {
	action := t.GetAction()
	if action != PlanAction && action != ApplyAction {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, statusWriteBudget)
	defer cancel()
	if err := t.gl.SetWorkspaceStatus(ctx, vcs.WorkspaceStatus{
		Project:         t.GetProjectNameWithNamespace(),
		CommitSHA:       t.GetCommitSHA(),
		MergeRequestIID: t.GetMergeRequestIID(),
		Workspace:       ws.Name,
		Action:          action.String(),
		State:           state,
		Description:     description,
		StatusPrefix:    runner.StatusPrefix,
	}); err != nil {
		log.Error().Err(err).Str("ws", ws.Name).Str("state", string(state)).
			Msg("could not set runner workspace commit status")
	}
}

// acquireRunnerLock takes the runner lock on ws for this merge request, as
// the tfbuddylock-<iid> tag does for a Terraform Cloud workspace. A lock held
// by a merge request that has merged or closed is stale and is released
// first. Anything it cannot read or decide refuses the apply.
func (t *TFCTrigger) acquireRunnerLock(ctx context.Context, locks runner.LockStore, ws *TFCWorkspace) error {
	me := runner.MRHolder(t.GetProjectNameWithNamespace(), t.GetMergeRequestIID())
	// A few rounds: one may clear a stale lock, the next takes the workspace,
	// and losing a race to another writer costs one more read.
	for attempt := 0; attempt < 3; attempt++ {
		held, revision, err := locks.Get(ws.Organization, ws.Name)
		if err != nil {
			return fmt.Errorf("could not read the runner lock, so not applying. %v. %w", err, utils.ErrPermanent)
		}
		if held == nil {
			created, err := locks.Create(ws.Organization, ws.Name, runner.Lock{
				Holder:          me,
				Project:         t.GetProjectNameWithNamespace(),
				MergeRequestIID: t.GetMergeRequestIID(),
				CommitSHA:       t.GetCommitSHA(),
				AcquiredAt:      time.Now().UTC(),
			})
			if err != nil {
				return fmt.Errorf("could not take the runner lock, so not applying. %v. %w", err, utils.ErrPermanent)
			}
			if created {
				return nil
			}
			continue // someone took it in between; read it again
		}
		if held.Holder == me {
			return nil
		}
		if !held.IsMergeRequest() {
			return fmt.Errorf("refusing to Apply changes: workspace %s is locked by %s. %w", ws.Name, held.Holder, utils.ErrPermanent)
		}
		other, err := t.gl.GetMergeRequest(ctx, held.MergeRequestIID, held.Project)
		if err != nil {
			return fmt.Errorf("workspace is locked by another MR! %s!%d. %w", held.Project, held.MergeRequestIID, utils.ErrPermanent)
		}
		if state := other.GetState(); state != "merged" && state != "closed" {
			return fmt.Errorf("workspace is locked by another MR! %s. %w", other.GetWebURL(), utils.ErrPermanent)
		}
		log.Warn().Str("workspace", ws.Name).Str("holder", held.Holder).Msg("releasing stale runner lock of a merged/closed MR")
		if err := locks.Delete(ws.Organization, ws.Name, revision); err != nil {
			log.Warn().Err(err).Str("workspace", ws.Name).Msg("could not release stale runner lock; reading it again")
		}
	}
	return fmt.Errorf("could not take the runner lock on %s: it kept changing. Retry the apply. %w", ws.Name, utils.ErrPermanent)
}

// releaseRunnerLock releases the runner lock on ws if this merge request
// holds it, for cleanup on merge or close. It reports whether it did.
func (t *TFCTrigger) releaseRunnerLock(locks runner.LockStore, ws *TFCWorkspace, mrIID int) (bool, error) {
	held, revision, err := locks.Get(ws.Organization, ws.Name)
	if err != nil {
		return false, err
	}
	if held == nil || held.Holder != runner.MRHolder(t.GetProjectNameWithNamespace(), mrIID) {
		return false, nil
	}
	if err := locks.Delete(ws.Organization, ws.Name, revision); err != nil {
		return false, err
	}
	return true, nil
}

// unlockRunnerWorkspace is `tfc unlock` for a runner workspace. Like the
// Terraform Cloud unlock, which removes every tfbuddylock tag, it releases
// the lock whoever holds it.
func (t *TFCTrigger) unlockRunnerWorkspace(ctx context.Context, locks runner.LockStore, ws *TFCWorkspace, mr vcs.DetailedMR) error {
	held, revision, err := locks.Get(ws.Organization, ws.Name)
	if err != nil {
		return fmt.Errorf("could not read the runner lock. %w", err)
	}
	msg := fmt.Sprintf("Runner workspace `%s/%s` was not locked.", ws.Organization, ws.Name)
	if held != nil {
		if err := locks.Delete(ws.Organization, ws.Name, revision); err != nil {
			return fmt.Errorf("could not release the runner lock. %w", err)
		}
		msg = fmt.Sprintf("Successfully unlocked runner workspace `%s/%s` (it was locked by %s).", ws.Organization, ws.Name, held.Holder)
	}
	if _, err := t.gl.CreateMergeRequestDiscussion(ctx, mr.GetInternalID(), t.GetProjectNameWithNamespace(), msg); err != nil {
		return fmt.Errorf("error posting successful lock modification status. %w", err)
	}
	return nil
}

// cleanupRunnerWorkspace handles a runner workspace on merge or close. It
// returns released when this merge request held the runner lock and it was
// released, and done when the Terraform Cloud cleanup must be skipped
// because the root is (or, when it can't be read, was) in runner mode and has
// no Terraform Cloud lock to release.
func (t *TFCTrigger) cleanupRunnerWorkspace(ctx context.Context, b runner.Backend, ws *TFCWorkspace, mrIID int) (released, done bool, err error) {
	if !b.IsRunnerWorkspace(ws.Organization, ws.Name) {
		return false, false, nil
	}
	released, err = t.releaseRunnerLock(b.Locks(), ws, mrIID)
	if err != nil {
		// A root that is back on (or never left) Terraform Cloud still needs
		// its Terraform Cloud lock released, even when the runner locks
		// can't be read.
		if runnerMode, derr := t.runnerModeFor(ctx, b, ws); derr == nil && !runnerMode {
			log.Warn().Err(err).Str("ws", ws.Name).Msg("could not check the runner lock; the root is not in runner mode, so cleaning up in Terraform Cloud")
			return false, false, nil
		}
		return false, true, fmt.Errorf("could not release the runner lock on %s. %w", ws.Name, err)
	}
	if released {
		// The merge request may have moved the root back to Terraform Cloud
		// after a runner apply, and applied there too: then it also holds a
		// Terraform Cloud lock to release.
		if runnerMode, derr := t.runnerModeFor(ctx, b, ws); derr == nil && !runnerMode {
			return true, false, nil
		}
		return true, true, nil
	}
	runnerMode, err := t.runnerModeFor(ctx, b, ws)
	if err != nil {
		// Fall back to the Terraform Cloud cleanup, as before runner mode.
		log.Warn().Err(err).Str("ws", ws.Name).Msg("could not detect the backend during cleanup")
		return false, false, nil
	}
	return false, runnerMode, nil
}

// isRunnerDispatchError reports whether runner mode already posted a status
// for a dispatch error.
func isRunnerDispatchError(err error) bool {
	var rde *runnerDispatchError
	return errors.As(err, &rde)
}
