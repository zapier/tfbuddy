package tfc_trigger

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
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

// runnerBackend reports whether the server wired runner mode in; it never does
// for GitHub.
func (t *TFCTrigger) runnerBackend() (runner.Backend, bool) {
	if t.GetVcsProvider() != "gitlab" {
		return nil, false
	}
	b, ok := t.tfc.(runner.Backend)
	return b, ok
}

// A listed root whose backend can't be read is not run at all: Terraform Cloud
// would use the old state.
func (t *TFCTrigger) runnerModeFor(ctx context.Context, b runner.Backend, ws *TFCWorkspace) (runner.Root, bool, error) {
	if !b.IsRunnerWorkspace(ws.Organization, ws.Name) {
		return runner.Root{}, false, nil
	}
	root, err := b.DetectRoot(ctx, t.GetProjectNameWithNamespace(), ws.Dir, t.GetCommitSHA())
	if err != nil {
		return runner.Root{}, false, fmt.Errorf("could not tell whether workspace %s runs in runner mode: %w", ws.Name, err)
	}
	log.Info().Str("ws", ws.Name).Str("dir", ws.Dir).Str("sha", t.GetCommitSHA()).
		Str("backend", root.String()).Bool("runner", root.Runner()).Str("terraform", root.TerraformVersion).
		Msg("detected the root's backend")
	return root, root.Runner(), nil
}

// runnerRoots reports which workspaces run in runner mode, so their failure
// statuses are TFR/ ones that a later runner run replaces. A root whose
// backend can't be read counts as one.
func (t *TFCTrigger) runnerRoots(ctx context.Context, workspaces []*TFCWorkspace) map[string]bool {
	b, ok := t.runnerBackend()
	if !ok {
		return nil
	}
	roots := map[string]bool{}
	for _, ws := range workspaces {
		_, runnerMode, err := t.runnerModeFor(ctx, b, ws)
		roots[ws.Name] = err != nil || runnerMode
	}
	return roots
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

func (t *TFCTrigger) triggerRunnerRunForWorkspace(ctx context.Context, b runner.Backend, cfgWS *TFCWorkspace, mr vcs.DetailedMR, root runner.Root) error {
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

	// Before the lock, so a pipeline TFBuddy refuses never holds the
	// workspace. StartPipeline refuses it again.
	class, err := t.runnerClass(cfgWS)
	if err != nil {
		return fail(err)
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
		if err := t.acquireRunnerLock(ctx, b.Locks(), cfgWS, forApply); err != nil {
			if errors.Is(err, errMergeReserved) {
				// The merge owns the skipped apply status. A competing comment
				// must not turn it red and strand GitLab auto-merge.
				return err
			}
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
		Project:          t.GetProjectNameWithNamespace(),
		Ref:              mr.GetSourceBranch(),
		Action:           t.GetAction().String(),
		Dir:              cfgWS.Dir,
		Organization:     cfgWS.Organization,
		Workspace:        cfgWS.Name,
		MergeRequestIID:  t.GetMergeRequestIID(),
		SHA:              t.GetCommitSHA(),
		TerraformVersion: root.TerraformVersion,
		AutoMode:         t.cfg.AutoMode,
		Class:            class,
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

// runnerClass returns the change class a runner pipeline of this trigger
// gets as TFR_CLASS: the MR's class in Auto Mode, and none in Manual Mode. It
// refuses an Auto Mode pipeline without a valid class: the job would run
// only the policies every job enforces, not the class policy.
func (t *TFCTrigger) runnerClass(ws *TFCWorkspace) (string, error) {
	if !t.cfg.AutoMode {
		return "", nil
	}
	if !runner.ClassPattern.MatchString(t.cfg.ChangeClass) {
		return "", fmt.Errorf("refusing to start an Auto Mode runner %v for workspace %s without a valid change class (got %q). %w",
			t.GetAction(), ws.Name, t.cfg.ChangeClass, utils.ErrPermanent)
	}
	return t.cfg.ChangeClass, nil
}

func (t *TFCTrigger) postRunnerWorkspaceStatus(ctx context.Context, ws *TFCWorkspace, state vcs.CommitState, description string) {
	t.postRunnerStatusForAction(ctx, ws, t.GetAction(), state, description)
}

func (t *TFCTrigger) postRunnerStatusForAction(ctx context.Context, ws *TFCWorkspace, action TriggerAction, state vcs.CommitState, description string) {
	if err := t.setRunnerStatusForAction(ctx, ws, action, state, description); err != nil {
		log.Error().Err(err).Str("ws", ws.Name).Str("state", string(state)).
			Msg("could not set runner workspace commit status")
	}
}

// setRunnerStatusForAction is postRunnerStatusForAction for a caller that
// must know whether the status was written.
func (t *TFCTrigger) setRunnerStatusForAction(ctx context.Context, ws *TFCWorkspace, action TriggerAction, state vcs.CommitState, description string) error {
	if action != PlanAction && action != ApplyAction {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, statusWriteBudget)
	defer cancel()
	return t.gl.SetWorkspaceStatus(ctx, vcs.WorkspaceStatus{
		Project:         t.GetProjectNameWithNamespace(),
		CommitSHA:       t.GetCommitSHA(),
		MergeRequestIID: t.GetMergeRequestIID(),
		Workspace:       ws.Name,
		Action:          action.String(),
		State:           state,
		Description:     description,
		StatusPrefix:    runner.StatusPrefix,
	})
}

type runnerLockUse int

const (
	forApply runnerLockUse = iota
	forMerge
)

var errMergeReserved = errors.New("this MR already holds a no-change merge reservation")

// A merge must win an atomic Create on every workspace. Only an apply can
// reuse an apply lock, even on the same MR and SHA. No attempt may reuse a
// merge reservation: GitLab can merge long after the request returns.
func (t *TFCTrigger) acquireRunnerLock(ctx context.Context, locks runner.LockStore, ws *TFCWorkspace, use runnerLockUse) error {
	project, iid := t.GetProjectNameWithNamespace(), t.GetMergeRequestIID()
	apply, merge := runner.MRHolder(project, iid), runner.MergeHolder(project, iid)
	holder := apply
	if use == forMerge {
		holder = merge
	}
	for attempt := 0; attempt < 3; attempt++ {
		held, revision, err := locks.Get(ws.Organization, ws.Name)
		if err != nil {
			return fmt.Errorf("could not read the runner lock, so not applying. %v. %w", err, utils.ErrPermanent)
		}
		if held == nil {
			created, err := locks.Create(ws.Organization, ws.Name, runner.Lock{
				Holder:          holder,
				Project:         project,
				MergeRequestIID: iid,
				CommitSHA:       t.GetCommitSHA(),
				AcquiredAt:      time.Now().UTC(),
				Attempt:         t.runnerLockAttempt(),
			})
			if err != nil {
				return fmt.Errorf("could not take the runner lock, so not applying. %v. %w", err, utils.ErrPermanent)
			}
			if created {
				return nil
			}
			continue // someone took it in between; read it again
		}
		if held.Holder == merge {
			return fmt.Errorf("%w on %s. Wait for the MR to merge or close. %w", errMergeReserved, ws.Name, utils.ErrPermanent)
		}
		if held.Holder == apply {
			if use == forMerge {
				return fmt.Errorf("an apply of this MR already holds the runner lock on %s. %w", ws.Name, utils.ErrPermanent)
			}
			relied := *held
			relied.Attempt = t.runnerLockAttempt()
			updated, err := locks.Update(ws.Organization, ws.Name, relied, revision)
			if err != nil {
				return fmt.Errorf("could not take the runner lock, so not applying. %v. %w", err, utils.ErrPermanent)
			}
			if updated {
				return nil
			}
			continue // it changed or was released in between; read it again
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

// runnerLockAttempt returns the attempt this trigger marks the runner locks
// it takes or relies on with.
func (t *TFCTrigger) runnerLockAttempt() string {
	if t.lockAttempt == "" {
		b := make([]byte, 8)
		if _, err := rand.Read(b); err != nil {
			// Unique enough: it only tells two attempts of one MR apart.
			binary.BigEndian.PutUint64(b, uint64(time.Now().UnixNano()))
		}
		t.lockAttempt = hex.EncodeToString(b)
	}
	return t.lockAttempt
}

func (t *TFCTrigger) ownsMergeReservation(held *runner.Lock) bool {
	return held != nil && held.Holder == runner.MergeHolder(t.GetProjectNameWithNamespace(), t.GetMergeRequestIID()) &&
		held.Attempt == t.runnerLockAttempt()
}

// Rollback must never release another attempt's lock, even on this same MR.
func (t *TFCTrigger) releaseMergeReservation(locks runner.LockStore, ws *TFCWorkspace) error {
	held, revision, err := locks.Get(ws.Organization, ws.Name)
	if err != nil || !t.ownsMergeReservation(held) {
		return err
	}
	return locks.Delete(ws.Organization, ws.Name, revision)
}

func (t *TFCTrigger) checkMergeReservations(locks runner.LockStore, workspaces []*TFCWorkspace) error {
	for _, ws := range workspaces {
		held, _, err := locks.Get(ws.Organization, ws.Name)
		if err != nil {
			return fmt.Errorf("could not read the runner locks, so this MR was not merged: %w", err)
		}
		if !t.ownsMergeReservation(held) {
			return fmt.Errorf("refusing to merge this MR without an apply: lost the merge reservation on %s", ws.Name)
		}
	}
	return nil
}

func (t *TFCTrigger) releaseRunnerLock(locks runner.LockStore, ws *TFCWorkspace, mrIID int) (bool, error) {
	held, revision, err := locks.Get(ws.Organization, ws.Name)
	if err != nil {
		return false, err
	}
	project := t.GetProjectNameWithNamespace()
	if held == nil || (held.Holder != runner.MRHolder(project, mrIID) && held.Holder != runner.MergeHolder(project, mrIID)) {
		return false, nil
	}
	if err := locks.Delete(ws.Organization, ws.Name, revision); err != nil {
		return false, err
	}
	return true, nil
}

// A scheduled merge can still run after an unlock. Only terminal MR cleanup
// or stale lock recovery can remove its reservation.
func (t *TFCTrigger) unlockRunnerWorkspace(ctx context.Context, locks runner.LockStore, ws *TFCWorkspace, mr vcs.DetailedMR) error {
	held, revision, err := locks.Get(ws.Organization, ws.Name)
	if err != nil {
		return fmt.Errorf("could not read the runner lock. %w", err)
	}
	msg := fmt.Sprintf("Runner workspace `%s/%s` was not locked.", ws.Organization, ws.Name)
	if held != nil {
		if held.IsMergeReservation() {
			return fmt.Errorf("cannot unlock %s: %s reserved it for a no-change merge. Wait for that MR to merge or close. %w", ws.Name, held.Holder, utils.ErrPermanent)
		}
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
	if held.Holder == runner.MergeHolder(t.GetProjectNameWithNamespace(), t.GetMergeRequestIID()) {
		return fmt.Errorf("%w on %s. Wait for the MR to merge or close. %w", errMergeReserved, ws.Name, utils.ErrPermanent)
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
	released, err = t.releaseRunnerLock(b.Locks(), ws, mrIID)
	if err != nil {
		// The root is on Terraform Cloud, so its Terraform Cloud lock still
		// needs releasing.
		if _, runnerMode, derr := t.runnerModeFor(ctx, b, ws); derr == nil && !runnerMode {
			log.Warn().Err(err).Str("ws", ws.Name).Msg("could not check the runner lock; the root is not in runner mode, so cleaning up in Terraform Cloud")
			return false, false, nil
		}
		return false, true, fmt.Errorf("could not release the runner lock on %s. %w", ws.Name, err)
	}
	if released {
		// The MR may have moved the root back to Terraform Cloud and applied
		// there too.
		if _, runnerMode, derr := t.runnerModeFor(ctx, b, ws); derr == nil && !runnerMode {
			return true, false, nil
		}
		return true, true, nil
	}
	_, runnerMode, err := t.runnerModeFor(ctx, b, ws)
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
