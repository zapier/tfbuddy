package tfc_trigger

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
	"go.opentelemetry.io/otel"

	"github.com/zapier/tfbuddy/pkg/runner"
	"github.com/zapier/tfbuddy/pkg/runstream"
	"github.com/zapier/tfbuddy/pkg/utils"
	"github.com/zapier/tfbuddy/pkg/vcs"
)

// runnerBackend reports whether a runner-aware client is wired in; it never is
// for GitHub. It answers "can TFBuddy read roots through the runner", not "is
// runner mode on": the server wires a router either way, so use appCfg for
// enablement.
func (t *TFCTrigger) runnerBackend() (runner.Backend, bool) {
	if t.GetVcsProvider() != "gitlab" {
		return nil, false
	}
	b, ok := t.tfc.(runner.Backend)
	return b, ok
}

// runnerTakesWorkspace reports whether the runner runs this workspace, and is
// the only question the trigger asks. Anything it does not take goes to
// Terraform Cloud, which is the default: whether Terraform Cloud can run it is
// Terraform Cloud's business, not the runner's.
//
// An error means nothing may run: runner mode is switched on where it is not
// implemented (GitHub), or a workspace on the runner list declares a backend
// TFBuddy cannot read, which Terraform Cloud would plan against the state the
// backend has moved away from.
func (t *TFCTrigger) runnerTakesWorkspace(ctx context.Context, ws *TFCWorkspace) (bool, error) {
	if t.appCfg.RunnerEnabled && t.GetVcsProvider() != "gitlab" {
		// Runner mode runs pipelines in the merge request's project, which only
		// the GitLab client can do. A shared configuration can turn the setting
		// on for the GitHub hooks too, so say so instead of planning the
		// workspace on an engine that cannot run it.
		return false, fmt.Errorf(
			"runner mode is not implemented for %s, so workspace %s cannot run; set TFBUDDY_RUNNER_ENABLED=false. %w",
			t.GetVcsProvider(), ws.Name, utils.ErrPermanent)
	}
	b, _ := t.runnerBackend()
	// Enablement is the setting, not the router: the GitLab server wires a
	// runner router even with runner mode off, so a router says nothing about
	// whether this TFBuddy runs pipelines.
	if !t.appCfg.RunnerEnabled || b == nil || !b.IsRunnerWorkspace(ws.Organization, ws.Name) {
		return false, nil
	}
	d, err := b.DetectBackend(ctx, t.GetProjectNameWithNamespace(), ws.Dir, t.GetCommitSHA())
	if err != nil {
		return false, fmt.Errorf("could not tell whether workspace %s runs in runner mode: %w", ws.Name, err)
	}
	log.Info().Str("ws", ws.Name).Str("dir", ws.Dir).Str("sha", t.GetCommitSHA()).
		Str("backend", d.String()).Bool("s3", d.S3()).Msg("detected the workspace's backend")
	return d.S3(), nil
}

// runnerWorkspaces reports which workspaces the runner is responsible for, so
// their failure statuses are TFR/ ones that a later runner run replaces. A
// workspace on the runner list whose backend cannot be read counts as one.
func (t *TFCTrigger) runnerWorkspaces(ctx context.Context, workspaces []*TFCWorkspace) map[string]bool {
	if _, ok := t.runnerBackend(); !ok {
		return nil
	}
	listed := map[string]bool{}
	for _, ws := range workspaces {
		runner, err := t.runnerTakesWorkspace(ctx, ws)
		if runner || err != nil {
			listed[ws.Name] = true
		}
	}
	return listed
}

// noteRunnerDetectionFailure posts the detection error on an automatic event,
// once per workspace and commit; a tfc comment already gets it as a note.
func (t *TFCTrigger) noteRunnerDetectionFailure(ctx context.Context, ws *TFCWorkspace, detectErr error) {
	t.noteOnceForAutomaticEvent(ctx, fmt.Sprintf("runner-detection:%s/%s@%s", ws.Organization, ws.Name, t.GetCommitSHA()),
		fmt.Sprintf(":no_entry: %s could not be run because: %v", ws.Name, detectErr))
}

// noteOnceForAutomaticEvent posts body once per kind on an automatic event.
func (t *TFCTrigger) noteOnceForAutomaticEvent(ctx context.Context, kind, body string) {
	if t.GetTriggerSource() != MergeRequestEventTrigger {
		return
	}
	notice := runstream.MergeRequestNotice{
		VcsProvider:  t.GetVcsProvider(),
		Project:      t.GetProjectNameWithNamespace(),
		MergeRequest: t.GetMergeRequestIID(),
		Kind:         kind,
	}
	logger := log.With().Str("kind", kind).Int("mergeRequestID", notice.MergeRequest).Logger()
	lease, claimed, err := t.runstream.ClaimMergeRequestNotice(notice)
	if err != nil || !claimed {
		if err != nil {
			logger.Warn().Err(err).Msg("could not check whether the note was posted; not posting it for an automatic event")
		}
		return
	}
	if err := t.gl.CreateMergeRequestComment(ctx, notice.MergeRequest, notice.Project, body); err != nil {
		logger.Error().Err(err).Msg("could not post the note")
		if err := t.runstream.ReleaseMergeRequestNotice(lease); err != nil {
			logger.Error().Err(err).Msg("could not release the note claim")
		}
		return
	}
	if err := t.runstream.ConfirmMergeRequestNotice(notice); err != nil {
		logger.Warn().Err(err).Msg("could not record that the note was posted")
	}
}

// runnerFilesCheck holds one trigger's CheckRunnerFiles result: every
// workspace of a trigger runs the same commit.
type runnerFilesCheck struct {
	once sync.Once
	err  error
}

func (t *TFCTrigger) checkRunnerFiles(ctx context.Context, b runner.Backend) error {
	t.runnerFiles.once.Do(func() {
		t.runnerFiles.err = b.CheckRunnerFiles(ctx, t.GetProjectNameWithNamespace(), t.GetMergeRequestIID(), t.GetCommitSHA())
		if t.runnerFiles.err == nil {
			return
		}
		log.Warn().Err(t.runnerFiles.err).Int("mergeRequestID", t.GetMergeRequestIID()).Str("sha", t.GetCommitSHA()).
			Msg("runner pipelines refused for this commit")
		// A moved head is planned on its own push.
		var moved *runner.HeadMovedError
		if !errors.As(t.runnerFiles.err, &moved) {
			note := fmt.Sprintf(":no_entry: TFBuddy did not start runner pipelines for %s: %v", t.GetCommitSHA(), t.runnerFiles.err)
			// Approval starts no plan, so say what to do after it.
			var target *runner.TargetBranchError
			if errors.Is(t.runnerFiles.err, runner.ErrNotApproved) || errors.As(t.runnerFiles.err, &target) {
				note += "." + runnerRefusalHint(t.GetAction(), t.runnerFiles.err)
			}
			t.noteOnceForAutomaticEvent(ctx, fmt.Sprintf("runner-files@%s", t.GetCommitSHA()), note)
		}
	})
	return t.runnerFiles.err
}

// runnerRefusal explains a refused runner run and what to do next.
func (t *TFCTrigger) runnerRefusal(ws *TFCWorkspace, err error) error {
	action := t.GetAction()
	return fmt.Errorf("refusing to run runner %v for workspace %s: %w.%s", action, ws.Name, err, runnerRefusalHint(action, err))
}

// runnerRefusalHint says what to do after a refused runner run.
func runnerRefusalHint(action TriggerAction, err error) string {
	var moved *runner.HeadMovedError
	var commit *runner.PipelineCommitError
	var target *runner.TargetBranchError
	var syncing *runner.ApprovalSyncError
	switch {
	case errors.As(err, &target) && action == ApplyAction:
		return fmt.Sprintf(" Runner mode applies only merge requests into the default branch, whose approval rules it relies on. Retarget the merge request to `%s`, get it approved there, then comment `tfc apply` again.", target.Default)
	case errors.As(err, &target):
		return fmt.Sprintf(" Runner plans in this repository wait for an approved merge request into the default branch. Retarget the merge request to `%s`, get it approved there, then comment `tfc %v` again.", target.Default, action)
	case errors.As(err, &moved) && action == ApplyAction:
		return " TFBuddy applies only the commit `tfc apply` was run on. Comment `tfc apply` again once the merge request is approved at its head."
	case errors.As(err, &moved):
		return " The new head gets its own plan when it is pushed, or comment `tfc plan`."
	case errors.As(err, &syncing):
		return fmt.Sprintf(" If this merge request was approved before the push, comment `tfc %v` again: GitLab keeps approvals when a push doesn't change the diff. Otherwise get it approved at its head, then comment `tfc %v` again.", action, action)
	case errors.Is(err, runner.ErrNotApproved):
		return fmt.Sprintf(" Get it approved at its head, then comment `tfc %v` again.", action)
	case errors.As(err, &commit) || !errors.Is(err, runner.ErrRefused):
		return fmt.Sprintf(" Comment `tfc %v` again.", action)
	}
	return ""
}

// runnerDispatchError marks an error that already has a TFR/ status, so no
// TFC/ status is added.
type runnerDispatchError struct {
	err error
}

func (e *runnerDispatchError) Error() string { return e.err.Error() }
func (e *runnerDispatchError) Unwrap() error { return e.err }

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
	// The CI job would silently ignore these.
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
		// Never fall back to TFBuddy's own token for an apply.
		if err := b.CanApply(); err != nil {
			return fail(fmt.Errorf("refusing to Apply changes to runner workspace %s: %v. Ask the team that runs TFBuddy. %w", cfgWS.Name, err, utils.ErrPermanent))
		}
	}
	// A merge request must not change its own runner before its code owners
	// approve.
	if err := t.checkRunnerFiles(ctx, b); err != nil {
		return fail(t.runnerRefusal(cfgWS, err))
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
		if errors.Is(err, runner.ErrRefused) {
			err = t.runnerRefusal(cfgWS, err)
		} else {
			err = fmt.Errorf("could not create the runner pipeline. %w", err)
		}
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

func (t *TFCTrigger) postRunnerWorkspaceStatus(ctx context.Context, ws *TFCWorkspace, state vcs.CommitState, description string) {
	t.postRunnerStatusForAction(ctx, ws, t.GetAction(), state, description)
}

func (t *TFCTrigger) postRunnerStatusForAction(ctx context.Context, ws *TFCWorkspace, action TriggerAction, state vcs.CommitState, description string) {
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

// A lock held by a merged or closed MR is stale. Anything unreadable refuses
// the apply.
func (t *TFCTrigger) acquireRunnerLock(ctx context.Context, locks runner.LockStore, ws *TFCWorkspace) error {
	me := runner.MRHolder(t.GetProjectNameWithNamespace(), t.GetMergeRequestIID())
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

// Like the Terraform Cloud unlock, this releases the lock whoever holds it.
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

// checkRunnerLockForTFCApply refuses a Terraform Cloud apply while another
// open merge request holds the workspace's runner lock. During a backend
// migration one merge request can apply in runner mode and another in
// Terraform Cloud. It reads nothing from Terraform Cloud, so runner mode
// keeps working while Terraform Cloud is down.
func (t *TFCTrigger) checkRunnerLockForTFCApply(ctx context.Context, b runner.Backend, ws *TFCWorkspace) error {
	held, _, err := b.Locks().Get(ws.Organization, ws.Name)
	if errors.Is(err, runner.ErrRunnerOff) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("could not read the runner lock, so not applying. %v. %w", err, utils.ErrPermanent)
	}
	if held == nil || held.Holder == runner.MRHolder(t.GetProjectNameWithNamespace(), t.GetMergeRequestIID()) {
		return nil
	}
	if !held.IsMergeRequest() {
		return fmt.Errorf("refusing to Apply changes: workspace %s is locked in runner mode by %s. %w", ws.Name, held.Holder, utils.ErrPermanent)
	}
	other, err := t.gl.GetMergeRequest(ctx, held.MergeRequestIID, held.Project)
	if err != nil {
		return fmt.Errorf("workspace is locked in runner mode by another MR! %s!%d. %w", held.Project, held.MergeRequestIID, utils.ErrPermanent)
	}
	if state := other.GetState(); state == "merged" || state == "closed" {
		return nil
	}
	return fmt.Errorf("workspace is locked in runner mode by another MR! %s. It is released when that MR merges or closes. %w", other.GetWebURL(), utils.ErrPermanent)
}

// done means the Terraform Cloud cleanup is skipped.
func (t *TFCTrigger) cleanupRunnerWorkspace(ctx context.Context, b runner.Backend, ws *TFCWorkspace, mrIID int) (released, done bool, err error) {
	if !b.IsRunnerWorkspace(ws.Organization, ws.Name) {
		return false, false, nil
	}
	// runsInRunner re-reads the backend: cleanup runs long after the run, and
	// the merge request may have moved the workspace back to Terraform Cloud
	// since.
	runsInRunner := func() (bool, error) { return t.runnerTakesWorkspace(ctx, ws) }
	released, err = t.releaseRunnerLock(b.Locks(), ws, mrIID)
	if err != nil {
		// The workspace is on Terraform Cloud, so its Terraform Cloud lock still
		// needs releasing.
		if runnerMode, derr := runsInRunner(); derr == nil && !runnerMode {
			log.Warn().Err(err).Str("ws", ws.Name).Msg("could not check the runner lock; the workspace is not in runner mode, so cleaning up in Terraform Cloud")
			return false, false, nil
		}
		return false, true, fmt.Errorf("could not release the runner lock on %s. %w", ws.Name, err)
	}
	if released {
		// The MR may have moved the workspace back to Terraform Cloud and applied
		// there too.
		if runnerMode, derr := runsInRunner(); derr == nil && !runnerMode {
			return true, false, nil
		}
		return true, true, nil
	}
	runnerMode, err := runsInRunner()
	if err != nil {
		log.Warn().Err(err).Str("ws", ws.Name).Msg("could not detect the backend during cleanup")
		return false, false, nil
	}
	return false, runnerMode, nil
}

func isRunnerDispatchError(err error) bool {
	var rde *runnerDispatchError
	return errors.As(err, &rde)
}
