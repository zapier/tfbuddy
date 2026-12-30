package gitlab_hooks

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/zapier/tfbuddy/pkg/mocks"
	"github.com/zapier/tfbuddy/pkg/runstream"
	"github.com/zapier/tfbuddy/pkg/tfc_trigger"
	"github.com/zapier/tfbuddy/pkg/vcs"
	"go.uber.org/mock/gomock"
)

// recordFallbacks makes the MR's Manual Mode mark land, as the first one,
// with err (nil for a mark that lands), and returns the reasons it was
// asked for. It must run before expectMR.
func (f *autoModeFixture) recordFallbacks(err error) *[]string {
	var mu sync.Mutex
	reasons := &[]string{}
	f.stream.EXPECT().MarkAutoModeManual(runstream.AutoModeMRRef{VcsProvider: "gitlab", Project: gateProject, MergeRequest: gateMRIID}, gomock.Any()).
		DoAndReturn(func(_ runstream.AutoModeMRRef, reason string) (bool, error) {
			mu.Lock()
			defer mu.Unlock()
			*reasons = append(*reasons, reason)
			return err == nil, err
		}).AnyTimes()
	return reasons
}

// A `tfc apply` comment on an Auto Mode MR whose gate passes runs in Auto Mode,
// like an approval's apply: the MR does not fall back.
func TestTakeOverAutoModeMR_GatePasses(t *testing.T) {
	f := newAutoModeFixture(t, true)
	fallbacks := f.recordFallbacks(nil)
	f.expectMR("tags-bot")
	f.expectGates(true, "success")

	if err := f.worker.takeOverAutoModeMR(context.Background(), gateProject, gateMRIID); err != nil {
		t.Fatal(err)
	}
	if len(*fallbacks) != 0 {
		t.Fatalf("an MR whose gate passes must stay in Auto Mode, got fallbacks %q", *fallbacks)
	}
}

// A person whose `tfc apply` the Auto Mode gate refuses takes the MR over: it
// falls back to Manual Mode, says why, and the apply that follows runs in
// Manual Mode, so a person can fix and apply what automation could not.
func TestTakeOverAutoModeMR_GateFailsTakesTheMROver(t *testing.T) {
	unfinished := passedClassPlans()
	unfinished.Finished = false
	unfinished.Workspaces["svc-a"].Outcome = runstream.ClassPlanPending
	for _, tt := range []struct {
		name, buildStatus string
		plans             *runstream.ClassPlanState
		wantReason        string
	}{
		{name: "the pipeline has not succeeded", buildStatus: "failed", wantReason: "still waiting on: aa:code-review (failed)"},
		{name: "the class plans have not finished", buildStatus: "success", plans: unfinished, wantReason: "have not all finished"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newAutoModeFixture(t, true)
			fallbacks := f.recordFallbacks(nil)
			f.expectMR("tags-bot")
			if tt.plans != nil {
				f.stream.EXPECT().GetClassPlans(gomock.Any()).Return(tt.plans, nil)
			}
			f.expectGates(true, tt.buildStatus)
			var comments []string
			f.client.EXPECT().CreateMergeRequestComment(gomock.Any(), gateMRIID, gateProject, gomock.Any()).
				DoAndReturn(func(_ context.Context, _ int, _ string, msg string) error {
					comments = append(comments, msg)
					return nil
				}).AnyTimes()

			if err := f.worker.takeOverAutoModeMR(context.Background(), gateProject, gateMRIID); err != nil {
				t.Fatal(err)
			}
			if len(*fallbacks) != 1 || !strings.HasPrefix((*fallbacks)[0], "a person commented `tfc apply` while the Auto Mode gate did not pass (") ||
				!strings.Contains((*fallbacks)[0], tt.wantReason) {
				t.Fatalf("expected one takeover naming %q, got %q", tt.wantReason, *fallbacks)
			}
			// The apply that follows plans without the class, so nothing is
			// planned again.
			if len(comments) != 1 || !strings.Contains(comments[0], "now runs in Manual Mode because a person commented `tfc apply`") ||
				strings.Contains(comments[0], "planning it again") {
				t.Errorf("expected one takeover comment, got %q", comments)
			}
		})
	}
}

// When the takeover cannot be recorded, the apply must not run: it would run
// in Auto Mode past a gate that refused it.
func TestTakeOverAutoModeMR_UnrecordedTakeoverFails(t *testing.T) {
	f := newAutoModeFixture(t, true)
	f.recordFallbacks(errors.New("nats: timeout"))
	f.expectMR("tags-bot")
	f.expectGates(true, "failed")

	if err := f.worker.takeOverAutoModeMR(context.Background(), gateProject, gateMRIID); err == nil {
		t.Fatal("a takeover that could not be recorded must stop the apply")
	}
}

// applyComment is a `tfc apply` comment on the fixture's MR.
func applyComment(ctrl *gomock.Controller) vcs.MRCommentEvent {
	project := mocks.NewMockProject(ctrl)
	project.EXPECT().GetPathWithNamespace().Return(gateProject).AnyTimes()
	lastCommit := mocks.NewMockCommit(ctrl)
	lastCommit.EXPECT().GetSHA().Return(gateCommitSHA).AnyTimes()
	attributes := mocks.NewMockMRAttributes(ctrl)
	attributes.EXPECT().GetNote().Return("tfc apply").AnyTimes()
	attributes.EXPECT().GetType().Return("SomeNote").AnyTimes()
	mr := mocks.NewMockMR(ctrl)
	mr.EXPECT().GetSourceBranch().Return("tags-bot/tags").AnyTimes()
	mr.EXPECT().GetInternalID().Return(gateMRIID).AnyTimes()
	event := mocks.NewMockMRCommentEvent(ctrl)
	event.EXPECT().GetProject().Return(project).AnyTimes()
	event.EXPECT().GetAttributes().Return(attributes).AnyTimes()
	event.EXPECT().GetLastCommit().Return(lastCommit).AnyTimes()
	event.EXPECT().GetMR().Return(mr).AnyTimes()
	return event
}

// The takeover is wired into the `tfc apply` comment: after a takeover the
// apply runs (as a Manual Mode apply, which the trigger decides), and when
// the takeover cannot be recorded, nothing runs.
func TestProcessNoteEvent_AutoModeApplyTakeover(t *testing.T) {
	for _, markFails := range []bool{false, true} {
		t.Run(map[bool]string{false: "takeover recorded", true: "takeover not recorded"}[markFails], func(t *testing.T) {
			f := newAutoModeFixture(t, true)
			var markErr error
			if markFails {
				markErr = errors.New("nats: timeout")
			}
			fallbacks := f.recordFallbacks(markErr)
			f.expectMR("tags-bot")
			f.expectGates(true, "failed")
			// The comment's own checks read the MR and its approvals again.
			f.client.EXPECT().GetMergeRequest(gomock.Any(), gateMRIID, gateProject).Return(f.mr, nil).AnyTimes()
			approvals := mocks.NewMockMRApproved(f.ctrl)
			approvals.EXPECT().IsApproved().Return(true).AnyTimes()
			f.client.EXPECT().GetMergeRequestApprovals(gomock.Any(), gateMRIID, gateProject).Return(approvals, nil).AnyTimes()
			f.client.EXPECT().CreateMergeRequestComment(gomock.Any(), gateMRIID, gateProject, gomock.Any()).Return(nil).AnyTimes()
			if !markFails {
				f.trigger.EXPECT().TriggerTFCEvents(gomock.Any()).Return(&tfc_trigger.TriggeredTFCWorkspaces{Executed: []string{"svc-a"}}, nil)
			}
			// With markFails, no TriggerTFCEvents expectation: nothing may run.

			_, err := f.worker.processNoteEvent(context.Background(), applyComment(f.ctrl))
			if markFails != (err != nil) {
				t.Fatalf("processNoteEvent() error = %v, want an error only when the takeover is not recorded", err)
			}
			if len(*fallbacks) == 0 {
				t.Fatal("expected the failed gate to take the MR over")
			}
		})
	}
}

// autoModeMergeOnlyTargetConfig is autoModeTargetConfig with the tags class
// merge-only.
const autoModeMergeOnlyTargetConfig = autoModeTargetConfig + "      mergeOnly: true\n"

// classPlansWithChanges are the recorded class plans of a head commit whose
// tags class passed with changes.
func classPlansWithChanges() *runstream.ClassPlanState {
	state := passedClassPlans()
	state.Workspaces["svc-a"].HasChanges = true
	return state
}

// expectPassingGate answers every gate the Auto Mode gate checks, so that it
// passes, without requiring any of them to be asked.
func (f *autoModeFixture) expectPassingGate() {
	f.stream.EXPECT().GetClassPlans(gomock.Any()).Return(passedClassPlans(), nil).AnyTimes()
	f.client.EXPECT().GetAuthenticatedUsername(gomock.Any()).Return(tfbuddyUsername, nil).AnyTimes()
	approvals := mocks.NewMockMRApproved(f.ctrl)
	approvals.EXPECT().IsApproved().Return(true).AnyTimes()
	f.client.EXPECT().GetMergeRequestApprovals(gomock.Any(), gateMRIID, gateProject).Return(approvals, nil).AnyTimes()
	f.client.EXPECT().GetCommitJobStatuses(gomock.Any(), gateProject, gateCommitSHA).Return([]vcs.CommitJobStatus{
		fakeJobStatus{name: "TFR/plan/svc-a", status: "success", pipelineID: 900},
		fakeJobStatus{name: vcs.ClassStatusName, status: "success", pipelineID: 900},
		fakeJobStatus{name: "aa:code-review", status: "success", pipelineID: 900},
	}, nil).AnyTimes()
	f.client.EXPECT().GetPipelinesForCommit(gomock.Any(), gateProject, gateCommitSHA).Return([]vcs.ProjectPipeline{
		fakePipeline{id: 900, source: vcs.PipelineSourceMergeRequestEvent, status: "running", ref: fmt.Sprintf("refs/merge-requests/%d/head", gateMRIID)},
	}, nil).AnyTimes()
}

// A `tfc apply` comment on an MR of a merge-only class always takes the MR
// over, even when the Auto Mode gate passes: Auto Mode never applies the
// class, so the apply that follows is a Manual Mode one.
func TestTakeOverAutoModeMR_MergeOnlyAlwaysTakesTheMROver(t *testing.T) {
	f := newAutoModeFixture(t, true)
	f.targetConfig = autoModeMergeOnlyTargetConfig
	fallbacks := f.recordFallbacks(nil)
	f.expectMR("tags-bot")
	// The gate would pass, but a merge-only class does not need to ask it.
	f.expectPassingGate()
	var comments []string
	f.client.EXPECT().CreateMergeRequestComment(gomock.Any(), gateMRIID, gateProject, gomock.Any()).
		DoAndReturn(func(_ context.Context, _ int, _ string, msg string) error {
			comments = append(comments, msg)
			return nil
		}).AnyTimes()

	if err := f.worker.takeOverAutoModeMR(context.Background(), gateProject, gateMRIID); err != nil {
		t.Fatal(err)
	}
	want := "a person commented `tfc apply`, and Auto Mode never applies class tags, which is merge-only"
	if len(*fallbacks) != 1 || (*fallbacks)[0] != want {
		t.Fatalf("expected one takeover %q, got %q", want, *fallbacks)
	}
	if len(comments) != 1 || !strings.Contains(comments[0], "now runs in Manual Mode because "+want) {
		t.Errorf("expected one takeover comment, got %q", comments)
	}
}

// An approval of a merge-only MR never starts an apply. With class plans that
// all passed without changes it starts the trigger, which merges the MR.
// With a plan that has changes, which the run event most likely already
// fell back for, the approval falls back itself, before the gate, and builds
// no apply. That includes the case where the run event's fallback did not
// land: TFR/class then failed for the same changes, and the gate would
// refuse the approval without falling back.
func TestAutoModeApproval_MergeOnly(t *testing.T) {
	for _, tt := range []struct {
		name         string
		plans        *runstream.ClassPlanState
		wantTrigger  bool
		wantFallback string
	}{
		{name: "plans without changes merge", plans: passedClassPlans(), wantTrigger: true},
		{name: "a plan with changes falls back", plans: classPlansWithChanges(), wantFallback: "class tags is merge-only, and the plan for svc-a has changes"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newAutoModeFixture(t, true)
			f.targetConfig = autoModeMergeOnlyTargetConfig
			fallbacks := f.recordFallbacks(nil)
			f.expectMR("tags-bot")
			f.stream.EXPECT().GetClassPlans(gomock.Any()).Return(tt.plans, nil).AnyTimes()
			if tt.wantTrigger {
				f.expectGates(true, "success")
				f.trigger.EXPECT().TriggerTFCEvents(gomock.Any()).Return(&tfc_trigger.TriggeredTFCWorkspaces{}, nil)
			}
			// With changes there are no gate expectations: the fallback
			// does not ask the gate, whose TFR/class failed for them.
			f.client.EXPECT().CreateMergeRequestComment(gomock.Any(), gateMRIID, gateProject, gomock.Any()).Return(nil).AnyTimes()

			if _, err := f.worker.processMergeRequestEvent(mergeEventMsg("approved")); err != nil {
				t.Fatal(err)
			}
			applies := f.applies()
			if tt.wantTrigger != (len(applies) == 1) || (len(applies) == 1 && !applies[0].AutoModeApproval) {
				t.Fatalf("apply triggers = %+v, want one Auto Mode approval trigger: %v", applies, tt.wantTrigger)
			}
			if tt.wantFallback == "" && len(*fallbacks) != 0 {
				t.Errorf("an MR without changes stays in Auto Mode, got fallbacks %q", *fallbacks)
			}
			if tt.wantFallback != "" && (len(*fallbacks) != 1 || (*fallbacks)[0] != tt.wantFallback) {
				t.Errorf("fallbacks = %q, want one %q", *fallbacks, tt.wantFallback)
			}
		})
	}
}

// An approval of a merge-only MR whose class plans cannot be read, or have
// not all finished, does not fall back: the gate refuses the apply and says
// why.
func TestAutoModeApproval_MergeOnlyUnreadablePlansAreLeftToTheGate(t *testing.T) {
	unfinished := classPlansWithChanges()
	unfinished.Finished = false
	otherClass := classPlansWithChanges()
	otherClass.Class = "other"
	for _, tt := range []struct {
		name  string
		plans *runstream.ClassPlanState
		err   error
		want  string
	}{
		{name: "unreadable", err: errors.New("nats: timeout"), want: "could not read the head commit's class plans: nats: timeout"},
		{name: "missing", err: runstream.ErrClassPlansNotFound, want: "the head commit has no recorded class plans"},
		{name: "unfinished", plans: unfinished, want: "the head commit's class plans have not all finished"},
		{name: "another class", plans: otherClass, want: "the head commit was planned with class other, not tags"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newAutoModeFixture(t, true)
			f.targetConfig = autoModeMergeOnlyTargetConfig
			f.stream.EXPECT().MarkAutoModeManual(gomock.Any(), gomock.Any()).DoAndReturn(func(_ runstream.AutoModeMRRef, reason string) (bool, error) {
				t.Errorf("unexpected fallback %q", reason)
				return true, nil
			}).AnyTimes()
			f.expectMR("tags-bot")
			f.stream.EXPECT().GetClassPlans(gomock.Any()).Return(tt.plans, tt.err).AnyTimes()
			f.expectGates(true, "success")
			var comments []string
			f.client.EXPECT().CreateMergeRequestComment(gomock.Any(), gateMRIID, gateProject, gomock.Any()).
				DoAndReturn(func(_ context.Context, _ int, _ string, msg string) error {
					comments = append(comments, msg)
					return nil
				}).AnyTimes()

			if _, err := f.worker.processMergeRequestEvent(mergeEventMsg("approved")); err != nil {
				t.Fatal(err)
			}
			if applies := f.applies(); len(applies) != 0 {
				t.Fatalf("expected no apply, got %+v", applies)
			}
			if len(comments) != 1 || !strings.Contains(comments[0], tt.want) {
				t.Errorf("comments = %q, want one that says %q", comments, tt.want)
			}
		})
	}
}

// An approval redelivered after a merge-only MR fell back starts nothing:
// the MR is in Manual Mode, which a person applies, so the redelivery
// decides no class, and says and records nothing.
func TestAutoModeApproval_MergeOnlyRedeliveryAfterFallbackStartsNothing(t *testing.T) {
	f := newAutoModeFixture(t, true)
	f.targetConfig = autoModeMergeOnlyTargetConfig
	var mu sync.Mutex
	manual, marks := false, 0
	f.stream.EXPECT().MarkAutoModeManual(gomock.Any(), gomock.Any()).DoAndReturn(func(_ runstream.AutoModeMRRef, _ string) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		marks++
		first := !manual
		manual = true
		return first, nil
	}).AnyTimes()
	f.stream.EXPECT().IsAutoModeManual(gomock.Any()).DoAndReturn(func(runstream.AutoModeMRRef) (bool, string, error) {
		mu.Lock()
		defer mu.Unlock()
		return manual, "class tags is merge-only, and the plan for svc-a has changes", nil
	}).AnyTimes()
	f.expectMR("tags-bot")
	// The redelivery reads the MR again.
	f.client.EXPECT().GetMergeRequest(gomock.Any(), gateMRIID, gateProject).Return(f.mr, nil).AnyTimes()
	f.stream.EXPECT().GetClassPlans(gomock.Any()).Return(classPlansWithChanges(), nil).AnyTimes()
	// No gate expectations: the fallback does not ask the gate.
	var comments []string
	f.client.EXPECT().CreateMergeRequestComment(gomock.Any(), gateMRIID, gateProject, gomock.Any()).
		DoAndReturn(func(_ context.Context, _ int, _ string, msg string) error {
			comments = append(comments, msg)
			return nil
		}).AnyTimes()

	if _, err := f.worker.processMergeRequestEvent(mergeEventMsg("approved")); err != nil {
		t.Fatal(err)
	}
	if marks != 1 || !manual {
		t.Fatalf("expected the first delivery to fall back once, got %d marks", marks)
	}
	commentsBefore := len(comments)
	if _, err := f.worker.processMergeRequestEvent(mergeEventMsg("approved")); err != nil {
		t.Fatal(err)
	}
	if marks != 1 {
		t.Errorf("the redelivery must not fall back again, got %d marks", marks)
	}
	if len(comments) != commentsBefore {
		t.Errorf("the redelivery must say nothing, got %q", comments[commentsBefore:])
	}
	if applies := f.applies(); len(applies) != 0 {
		t.Fatalf("expected no apply, but an apply trigger was built: %+v", applies[0])
	}
}
