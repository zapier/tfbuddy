package gitlab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hashicorp/go-tfe"
	"github.com/zapier/tfbuddy/internal/config"
	"github.com/zapier/tfbuddy/pkg/mocks"
	"github.com/zapier/tfbuddy/pkg/runstream"
	"github.com/zapier/tfbuddy/pkg/tfc_trigger"
	"github.com/zapier/tfbuddy/pkg/vcs"
	"go.uber.org/mock/gomock"
)

func TestSetClassStatusPostsTFRClass(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.RawPath
		if path == "" {
			path = r.URL.Path
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(path, "/pipelines"):
			json.NewEncoder(w).Encode([]map[string]any{
				{"id": 900, "source": "merge_request_event", "status": "running"},
			})
		case strings.Contains(path, "/statuses/"):
			json.NewDecoder(r.Body).Decode(&got)
			json.NewEncoder(w).Encode(map[string]any{"id": 1, "name": "TFR/class", "sha": "abc123", "author": map[string]any{"username": "tfbuddy"}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	err := newTestClient(t, srv.URL).SetClassStatus(context.Background(), vcs.ClassStatus{
		Project: testProject, CommitSHA: "abc123", MergeRequestIID: 101,
		State: vcs.CommitStateSuccess, Description: "class tags: every plan passed",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got["name"] != "TFR/class" || got["state"] != "success" || got["pipeline_id"] != float64(900) {
		t.Errorf("unexpected status posted: %v", got)
	}
}

// classPlanRef is the class plans of the commit these tests plan.
var classPlanRef = runstream.ClassPlanRef{VcsProvider: "gitlab", Project: testProject, MergeRequest: 101, CommitSHA: "abc123"}

// currentClassPlans makes the report find that the class plans it reports
// are still the commit's current ones, begun with no trigger.
func currentClassPlans(rs *mocks.MockStreamClient) {
	rs.EXPECT().GetClassPlans(classPlanRef).Return(&runstream.ClassPlanState{}, nil).AnyTimes()
}

func classPlanRun(ws, runID string) *runstream.TFRunMetadata {
	return &runstream.TFRunMetadata{
		Action: runstream.PlanAction, Workspace: ws, RunID: runID, CommitSHA: "abc123",
		MergeRequestProjectNameWithNamespace: testProject, MergeRequestIID: 101,
		ChangeClass: "tags", ClassWorkspaces: []string{"a", "b"},
	}
}

// The plan that finishes the class reports it: TFR/class and one summary
// comment with the class, the commit and each workspace's run and result.
func TestUpdateClassStatusAfterLastPlan(t *testing.T) {
	ctrl := gomock.NewController(t)
	client := mocks.NewMockGitClient(ctrl)
	rs := mocks.NewMockStreamClient(ctrl)
	r := &RunStatusUpdater{cfg: config.C, client: client, rs: rs}
	currentClassPlans(rs)

	// A run that has not finished, a person's run and an apply run make no calls.
	r.updateClassStatus(context.Background(), &tfe.Run{Status: tfe.RunPlanning}, classPlanRun("a", "run-a"))
	r.updateClassStatus(context.Background(), &tfe.Run{Status: tfe.RunPlannedAndFinished}, &runstream.TFRunMetadata{Action: runstream.PlanAction})
	r.updateClassStatus(context.Background(), &tfe.Run{Status: tfe.RunPlannedAndFinished}, &runstream.TFRunMetadata{Action: runstream.ApplyAction, ChangeClass: "tags"})

	// The first plan to pass does not finish the class.
	rs.EXPECT().RecordClassPlanResult(classPlanRef, "a", "run-a", "", true, true, "planned_and_finished").Return(nil, false, nil)
	r.updateClassStatus(context.Background(), &tfe.Run{Status: tfe.RunPlannedAndFinished, HasChanges: true}, classPlanRun("a", "run-a"))

	finished := &runstream.ClassPlanState{
		VcsProvider: "gitlab", Project: testProject, MergeRequest: 101, CommitSHA: "abc123", Class: "tags", Finished: true,
		Workspaces: map[string]*runstream.ClassPlanWorkspace{
			"a": {RunID: "run-a", Outcome: runstream.ClassPlanPassed, HasChanges: true, Detail: "planned_and_finished"},
			"b": {RunID: "run-b", Outcome: runstream.ClassPlanPassed, Detail: "planned_and_finished"},
		},
	}
	rs.EXPECT().RecordClassPlanResult(classPlanRef, "b", "run-b", "", true, false, "planned_and_finished").Return(finished, true, nil)
	mrRef := runstream.AutoModeMRRef{VcsProvider: "gitlab", Project: testProject, MergeRequest: 101}
	rs.EXPECT().IsAutoModeManual(mrRef).Return(false, "", nil)
	client.EXPECT().SetClassStatus(gomock.Any(), vcs.ClassStatus{
		Project: testProject, CommitSHA: "abc123", MergeRequestIID: 101,
		State: vcs.CommitStateSuccess, Description: "class tags: every plan passed",
	}).Return(nil)
	// An existing summary comment is updated in place.
	rs.EXPECT().GetAutoModeSummaryNote(mrRef).Return(int64(55), nil)
	client.EXPECT().UpdateMergeRequestComment(gomock.Any(), 101, int64(55), testProject, gomock.Any()).
		DoAndReturn(func(_ context.Context, _ int, _ int64, _, body string) error {
			for _, want := range []string{"class `tags`", "head commit `abc123`", "TFR/class` **passed**", "| `a` | `run-a` | passed, with changes |", "| `b` | `run-b` | passed, no changes |"} {
				if !strings.Contains(body, want) {
					t.Errorf("summary %q does not contain %q", body, want)
				}
			}
			return nil
		})
	rs.EXPECT().MarkClassPlansReported(classPlanRef, "").Return(nil)
	if err := r.updateClassStatus(context.Background(), &tfe.Run{Status: tfe.RunPlannedAndFinished}, classPlanRun("b", "run-b")); err != nil {
		t.Fatal(err)
	}
}

// A failed class check puts the MR in Manual Mode for good: TFR/class fails
// with that message, the MR is told once, and only its head commit is planned
// again.
func TestUpdateClassStatusFailureFallsBackToManualMode(t *testing.T) {
	ctrl := gomock.NewController(t)
	client := mocks.NewMockGitClient(ctrl)
	rs := mocks.NewMockStreamClient(ctrl)
	replanner := &fakeReplanner{}
	r := &RunStatusUpdater{cfg: config.C, client: client, rs: rs, replanner: replanner}
	mrRef := runstream.AutoModeMRRef{VcsProvider: "gitlab", Project: testProject, MergeRequest: 101}

	// a failed; b has not finished, so the class is not reported yet.
	rs.EXPECT().RecordClassPlanResult(classPlanRef, "a", "run-a", "", false, false, "errored").Return(nil, false, nil)
	rs.EXPECT().MarkAutoModeManual(mrRef, "the plan for a did not pass (errored)").Return(true, nil)
	client.EXPECT().SetClassStatus(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, s vcs.ClassStatus) error {
		if s.State != vcs.CommitStateSkipped || s.Description != "Manual Mode: the plan for a did not pass (errored)" {
			t.Errorf("unexpected class status %+v", s)
		}
		return nil
	})
	client.EXPECT().CreateMergeRequestComment(gomock.Any(), 101, testProject, gomock.Any()).DoAndReturn(func(_ context.Context, _ int, _, msg string) error {
		if !strings.Contains(msg, "now runs in Manual Mode because the plan for a did not pass") {
			t.Errorf("unexpected comment %q", msg)
		}
		return nil
	})
	// No GetMergeRequest or run: the callback only asks for the re-plan.

	if err := r.updateClassStatus(context.Background(), &tfe.Run{Status: tfe.RunErrored}, classPlanRun("a", "run-a")); err != nil {
		t.Fatal(err)
	}
	if len(replanner.requests) != 1 || replanner.requests[0] != testProject+"!101@abc123" {
		t.Errorf("re-plan requests = %q, want one for the failed commit", replanner.requests)
	}
}

// fakeReplanner records the Manual Mode re-plans it is asked for.
type fakeReplanner struct{ requests []string }

func (f *fakeReplanner) RequestManualModeReplan(_ context.Context, project string, mrIID int, commitSHA string) error {
	f.requests = append(f.requests, fmt.Sprintf("%s!%d@%s", project, mrIID, commitSHA))
	return nil
}

// When the last plan finishes a class that failed, the summary says so and
// says the MR is in Manual Mode; a summary without a comment yet posts one.
func TestUpdateClassStatusReportsAFailedClass(t *testing.T) {
	ctrl := gomock.NewController(t)
	client := mocks.NewMockGitClient(ctrl)
	rs := mocks.NewMockStreamClient(ctrl)
	r := &RunStatusUpdater{cfg: config.C, client: client, rs: rs}
	mrRef := runstream.AutoModeMRRef{VcsProvider: "gitlab", Project: testProject, MergeRequest: 101}
	currentClassPlans(rs)

	finished := &runstream.ClassPlanState{
		VcsProvider: "gitlab", Project: testProject, MergeRequest: 101, CommitSHA: "abc123", Class: "tags", Finished: true,
		Workspaces: map[string]*runstream.ClassPlanWorkspace{
			"a": {Outcome: runstream.ClassPlanFailed, Detail: "did not plan: GitLab is down"},
			"b": {RunID: "run-b", Outcome: runstream.ClassPlanPassed, Detail: "planned_and_finished"},
		},
	}
	rs.EXPECT().RecordClassPlanResult(classPlanRef, "b", "run-b", "", true, false, "planned_and_finished").Return(finished, true, nil)
	rs.EXPECT().IsAutoModeManual(mrRef).Return(true, "a plan failed", nil)
	client.EXPECT().SetClassStatus(gomock.Any(), vcs.ClassStatus{
		Project: testProject, CommitSHA: "abc123", MergeRequestIID: 101,
		State: vcs.CommitStateSkipped, Description: "Manual Mode: a plan failed",
	}).Return(nil)
	rs.EXPECT().GetAutoModeSummaryNote(mrRef).Return(int64(0), nil)
	client.EXPECT().CreateMergeRequestCommentWithID(gomock.Any(), 101, testProject, gomock.Any()).
		DoAndReturn(func(_ context.Context, _ int, _, body string) (int64, error) {
			for _, want := range []string{"TFR/class` **skipped**", "in Manual Mode because a plan failed", "| `a` | none | failed: did not plan: GitLab is down |", "| `b` | `run-b` | passed, no changes |"} {
				if !strings.Contains(body, want) {
					t.Errorf("summary %q does not contain %q", body, want)
				}
			}
			return 66, nil
		})
	rs.EXPECT().SetAutoModeSummaryNote(mrRef, int64(66)).Return(nil)
	rs.EXPECT().MarkClassPlansReported(classPlanRef, "").Return(nil)

	if err := r.updateClassStatus(context.Background(), &tfe.Run{Status: tfe.RunPlannedAndFinished}, classPlanRun("b", "run-b")); err != nil {
		t.Fatal(err)
	}
}

// Every plan passed, but the MR fell back to Manual Mode meanwhile (here a
// `tfc plan -w` run with the class failed): TFR/class does not pass.
func TestReportClassPlansFailsAManualModeMR(t *testing.T) {
	ctrl := gomock.NewController(t)
	client := mocks.NewMockGitClient(ctrl)
	rs := mocks.NewMockStreamClient(ctrl)
	mrRef := runstream.AutoModeMRRef{VcsProvider: "gitlab", Project: testProject, MergeRequest: 101}
	currentClassPlans(rs)
	state := &runstream.ClassPlanState{
		VcsProvider: "gitlab", Project: testProject, MergeRequest: 101, CommitSHA: "abc123", Class: "tags", Finished: true,
		Workspaces: map[string]*runstream.ClassPlanWorkspace{"a": {RunID: "run-a", Outcome: runstream.ClassPlanPassed}},
	}
	rs.EXPECT().IsAutoModeManual(mrRef).Return(true, "a plan failed", nil)
	client.EXPECT().SetClassStatus(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, s vcs.ClassStatus) error {
		if s.State != vcs.CommitStateSkipped || s.Description != "Manual Mode: a plan failed" {
			t.Errorf("unexpected class status %+v", s)
		}
		return nil
	})
	rs.EXPECT().GetAutoModeSummaryNote(mrRef).Return(int64(0), nil)
	client.EXPECT().CreateMergeRequestCommentWithID(gomock.Any(), 101, testProject, gomock.Any()).Return(int64(1), nil)
	rs.EXPECT().SetAutoModeSummaryNote(mrRef, int64(1)).Return(nil)
	rs.EXPECT().MarkClassPlansReported(classPlanRef, "").Return(nil)

	if err := tfc_trigger.ReportClassPlans(context.Background(), client, rs, state, false); err != nil {
		t.Fatal(err)
	}
}

// A TFR/class write that fails leaves the finished class unreported, and the
// event is handled again; its redelivery reports the class, once.
func TestUpdateClassStatusReportsAgainAfterAFailedReport(t *testing.T) {
	ctrl := gomock.NewController(t)
	client := mocks.NewMockGitClient(ctrl)
	rs := mocks.NewMockStreamClient(ctrl)
	r := &RunStatusUpdater{cfg: config.C, client: client, rs: rs}
	mrRef := runstream.AutoModeMRRef{VcsProvider: "gitlab", Project: testProject, MergeRequest: 101}
	currentClassPlans(rs)
	state := func(reported bool) *runstream.ClassPlanState {
		return &runstream.ClassPlanState{
			VcsProvider: "gitlab", Project: testProject, MergeRequest: 101, CommitSHA: "abc123", Class: "tags",
			Finished: true, Reported: reported,
			Workspaces: map[string]*runstream.ClassPlanWorkspace{"a": {RunID: "run-a", Outcome: runstream.ClassPlanPassed}},
		}
	}
	success := vcs.ClassStatus{
		Project: testProject, CommitSHA: "abc123", MergeRequestIID: 101,
		State: vcs.CommitStateSuccess, Description: "class tags: every plan passed without changes",
	}
	rs.EXPECT().IsAutoModeManual(mrRef).Return(false, "", nil).Times(2)
	gomock.InOrder(
		// The plan finishes the class, but GitLab refuses the status.
		rs.EXPECT().RecordClassPlanResult(classPlanRef, "a", "run-a", "", true, false, "planned_and_finished").Return(state(false), true, nil),
		client.EXPECT().SetClassStatus(gomock.Any(), success).Return(errors.New("502 Bad Gateway")),
		// The redelivery changes no outcome, and finds the class unreported.
		rs.EXPECT().RecordClassPlanResult(classPlanRef, "a", "run-a", "", true, false, "planned_and_finished").Return(state(false), false, nil),
		client.EXPECT().SetClassStatus(gomock.Any(), success).Return(nil),
		rs.EXPECT().GetAutoModeSummaryNote(mrRef).Return(int64(0), nil),
		client.EXPECT().CreateMergeRequestCommentWithID(gomock.Any(), 101, testProject, gomock.Any()).Return(int64(3), nil),
		rs.EXPECT().SetAutoModeSummaryNote(mrRef, int64(3)).Return(nil),
		rs.EXPECT().MarkClassPlansReported(classPlanRef, "").Return(nil),
		// Once reported, a later event reports nothing.
		rs.EXPECT().RecordClassPlanResult(classPlanRef, "a", "run-a", "", true, false, "planned_and_finished").Return(state(true), false, nil),
	)

	run := &tfe.Run{Status: tfe.RunPlannedAndFinished}
	if err := r.updateClassStatus(context.Background(), run, classPlanRun("a", "run-a")); err == nil {
		t.Fatal("a TFR/class write that failed must be retried")
	}
	for i := range 2 {
		if err := r.updateClassStatus(context.Background(), run, classPlanRun("a", "run-a")); err != nil {
			t.Fatalf("event %d: %v", i+2, err)
		}
	}
}

// When NATS cannot record a class plan's outcome, the run event is not acked,
// so that the outcome is recorded when it is handled again.
func TestEventStreamCallbackRetriesAnUnrecordedClassPlan(t *testing.T) {
	ctrl := gomock.NewController(t)
	tfc := mocks.NewMockApiClient(ctrl)
	tfc.EXPECT().GetRun(gomock.Any(), "run-123").Return(testRun(tfe.RunErrored), nil)
	client := mocks.NewMockGitClient(ctrl)
	client.EXPECT().GetOldRunUrls(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()
	client.EXPECT().UpdateMergeRequestDiscussionNote(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()
	client.EXPECT().AddMergeRequestDiscussionReply(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()
	client.EXPECT().SetWorkspaceStatus(gomock.Any(), gomock.Any()).Return(nil)
	// The MR was already marked, so the fallback only sets TFR/class.
	client.EXPECT().SetClassStatus(gomock.Any(), gomock.Any()).Return(nil)
	rs := mocks.NewMockStreamClient(ctrl)
	ref := runstream.ClassPlanRef{VcsProvider: "gitlab", Project: "zapier/tfbuddy", MergeRequest: 101, CommitSHA: "commit-123"}
	rs.EXPECT().RecordClassPlanResult(ref, "service-tfbuddy", "run-123", "", false, false, "errored").Return(nil, false, errors.New("nats: timeout"))
	rs.EXPECT().MarkAutoModeManual(gomock.Any(), gomock.Any()).Return(false, nil)
	// No RecordRunFinished: the event is not done.
	r := &RunStatusUpdater{cfg: config.C, tfc: tfc, client: client, rs: rs}
	re := testPlanRunEvent(tfe.RunErrored)
	re.Metadata.(*runstream.TFRunMetadata).ChangeClass = "tags"

	if r.eventStreamCallback(re) {
		t.Fatal("an event whose class plan outcome was not recorded must be retried")
	}
}

// When the final TFR/plan/<workspace> status of a class plan cannot be
// written, the run event is not acked: the Auto Mode gate needs that status
// green, and no later event is sure to come to write it. A failed status
// write of a plan without a class is only logged, and its event is acked.
func TestEventStreamCallbackRetriesAFailedClassPlanStatus(t *testing.T) {
	for _, tt := range []struct {
		status    tfe.RunStatus
		class     string
		wantRetry bool
	}{
		{status: tfe.RunPlannedAndFinished, class: "tags", wantRetry: true},
		{status: tfe.RunErrored, class: "tags", wantRetry: true},
		{status: tfe.RunCanceled, class: "tags", wantRetry: true},
		{status: tfe.RunPlannedAndFinished, wantRetry: false},
	} {
		t.Run(fmt.Sprintf("%s class %q", tt.status, tt.class), func(t *testing.T) {
			ctrl := gomock.NewController(t)
			run := testRun(tt.status)
			run.Plan = &tfe.Plan{ID: "plan-123"}
			tfc := mocks.NewMockApiClient(ctrl)
			tfc.EXPECT().GetRun(gomock.Any(), "run-123").Return(run, nil)
			tfc.EXPECT().GetPlanOutput("plan-123").Return(nil, errors.New("not found")).AnyTimes()
			client := mocks.NewMockGitClient(ctrl)
			client.EXPECT().GetOldRunUrls(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()
			client.EXPECT().UpdateMergeRequestDiscussionNote(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()
			client.EXPECT().AddMergeRequestDiscussionReply(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()
			client.EXPECT().ResolveMergeRequestDiscussion(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
			client.EXPECT().SetWorkspaceStatus(gomock.Any(), gomock.Any()).Return(errors.New("gitlab: 502 Bad Gateway"))
			rs := mocks.NewMockStreamClient(ctrl)
			re := testPlanRunEvent(tt.status)
			if tt.class != "" {
				re.Metadata.(*runstream.TFRunMetadata).ChangeClass = tt.class
				passed := tt.status == tfe.RunPlannedAndFinished
				ref := runstream.ClassPlanRef{VcsProvider: "gitlab", Project: "zapier/tfbuddy", MergeRequest: 101, CommitSHA: "commit-123"}
				// The outcome is recorded, and the class is not finished yet.
				rs.EXPECT().RecordClassPlanResult(ref, "service-tfbuddy", "run-123", "", passed, false, string(tt.status)).Return(nil, false, nil)
				if !passed {
					// The MR was already marked, so the fallback only sets TFR/class.
					rs.EXPECT().MarkAutoModeManual(gomock.Any(), gomock.Any()).Return(false, nil)
					client.EXPECT().SetClassStatus(gomock.Any(), gomock.Any()).Return(nil)
				}
			} else {
				rs.EXPECT().RecordRunFinished("gitlab", re)
			}
			r := &RunStatusUpdater{cfg: config.C, tfc: tfc, client: client, rs: rs}

			if retried := !r.eventStreamCallback(re); retried != tt.wantRetry {
				t.Fatalf("retried = %v, want %v", retried, tt.wantRetry)
			}
		})
	}
}

// An Auto Mode apply pipeline that fails, for whatever reason, such as the
// class policy denying the apply, or that is canceled, takes the same
// fallback as a failed class check; a Manual Mode apply does not.
func TestUnfinishedAutoModeApplyFallsBackToManualMode(t *testing.T) {
	for _, status := range []struct {
		run     tfe.RunStatus
		outcome string
	}{{tfe.RunErrored, "failed"}, {tfe.RunCanceled, "was canceled"}} {
		for _, class := range []string{"tags", ""} {
			t.Run(string(status.run)+" class "+class, func(t *testing.T) {
				ctrl := gomock.NewController(t)
				client := mocks.NewMockGitClient(ctrl)
				rs := mocks.NewMockStreamClient(ctrl)
				replanner := &fakeReplanner{}
				r := &RunStatusUpdater{cfg: config.C, client: client, rs: rs, replanner: replanner}
				rmd := &runstream.TFRunMetadata{
					Action: runstream.ApplyAction, Workspace: "a", RunID: "run-a", CommitSHA: "abc123", Organization: "zapier",
					MergeRequestProjectNameWithNamespace: testProject, MergeRequestIID: 101, ChangeClass: class,
				}
				client.EXPECT().SetWorkspaceStatus(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, s vcs.WorkspaceStatus) error {
					if s.Action != "apply" || s.State != vcs.CommitStateFailed {
						t.Errorf("status = %+v, want a failed apply", s)
					}
					return nil
				})
				reason := "its apply of `a` " + status.outcome + " (pipeline run `run-a`)"
				if class != "" {
					rs.EXPECT().MarkAutoModeManual(runstream.AutoModeMRRef{VcsProvider: "gitlab", Project: testProject, MergeRequest: 101},
						reason).Return(true, nil)
					client.EXPECT().SetClassStatus(gomock.Any(), vcs.ClassStatus{
						Project: testProject, CommitSHA: "abc123", MergeRequestIID: 101,
						State: vcs.CommitStateSkipped, Description: "Manual Mode: " + reason,
					}).Return(nil)
					client.EXPECT().CreateMergeRequestComment(gomock.Any(), 101, testProject, gomock.Any()).Return(nil)
				}

				if err := r.updateCommitStatusForRun(context.Background(), &tfe.Run{ID: "run-a", Status: status.run}, rmd); err != nil {
					t.Fatal(err)
				}
				if want := map[bool]int{true: 1, false: 0}[class != ""]; len(replanner.requests) != want {
					t.Errorf("re-plan requests = %q, want %d", replanner.requests, want)
				}
			})
		}
	}
}

// When the MR's mode cannot be read, TFR/class fails closed, and the report is
// not recorded, so that a retry can report the real result.
func TestReportClassPlansRetriesAnUnreadableMode(t *testing.T) {
	ctrl := gomock.NewController(t)
	client := mocks.NewMockGitClient(ctrl)
	rs := mocks.NewMockStreamClient(ctrl)
	currentClassPlans(rs)
	state := &runstream.ClassPlanState{
		VcsProvider: "gitlab", Project: testProject, MergeRequest: 101, CommitSHA: "abc123", Class: "tags", Finished: true,
		Workspaces: map[string]*runstream.ClassPlanWorkspace{"a": {RunID: "run-a", Outcome: runstream.ClassPlanPassed}},
	}
	rs.EXPECT().IsAutoModeManual(gomock.Any()).Return(false, "", errors.New("nats: timeout"))
	client.EXPECT().SetClassStatus(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, s vcs.ClassStatus) error {
		if s.State != vcs.CommitStateFailed {
			t.Errorf("TFR/class = %+v, want failed until the mode can be read", s)
		}
		return nil
	})
	// No summary and no MarkClassPlansReported.

	if err := tfc_trigger.ReportClassPlans(context.Background(), client, rs, state, false); err == nil {
		t.Fatal("a report that could not read the MR's mode must be retried")
	}
}

// Plans that another trigger has begun again for the commit do not report:
// the new plans report themselves.
func TestReportClassPlansSkipsSupersededPlans(t *testing.T) {
	ctrl := gomock.NewController(t)
	client := mocks.NewMockGitClient(ctrl)
	rs := mocks.NewMockStreamClient(ctrl)
	rs.EXPECT().GetClassPlans(classPlanRef).Return(&runstream.ClassPlanState{Trigger: "note:2"}, nil)
	state := &runstream.ClassPlanState{
		VcsProvider: "gitlab", Project: testProject, MergeRequest: 101, CommitSHA: "abc123", Class: "tags", Finished: true,
		Trigger:    "delivery:1",
		Workspaces: map[string]*runstream.ClassPlanWorkspace{"a": {RunID: "run-a", Outcome: runstream.ClassPlanPassed}},
	}
	// No status, summary or mark: any call fails the test.

	if err := tfc_trigger.ReportClassPlans(context.Background(), client, rs, state, false); err != nil {
		t.Fatal(err)
	}
}

// An errored or canceled Auto Mode apply whose fallback NATS cannot record is
// retried, so that the MR does not stay in Auto Mode.
func TestUnfinishedAutoModeApplyRetriesAnUnrecordedFallback(t *testing.T) {
	for _, status := range []tfe.RunStatus{tfe.RunErrored, tfe.RunCanceled} {
		t.Run(string(status), func(t *testing.T) {
			testUnfinishedAutoModeApplyRetriesAnUnrecordedFallback(t, status)
		})
	}
}

func testUnfinishedAutoModeApplyRetriesAnUnrecordedFallback(t *testing.T, status tfe.RunStatus) {
	ctrl := gomock.NewController(t)
	client := mocks.NewMockGitClient(ctrl)
	rs := mocks.NewMockStreamClient(ctrl)
	r := &RunStatusUpdater{cfg: config.C, client: client, rs: rs, replanner: &fakeReplanner{}}
	rmd := &runstream.TFRunMetadata{
		Action: runstream.ApplyAction, Workspace: "a", RunID: "run-a", CommitSHA: "abc123", Organization: "zapier",
		MergeRequestProjectNameWithNamespace: testProject, MergeRequestIID: 101, ChangeClass: "tags",
	}
	client.EXPECT().SetWorkspaceStatus(gomock.Any(), gomock.Any()).Return(nil)
	rs.EXPECT().MarkAutoModeManual(gomock.Any(), gomock.Any()).Return(false, errors.New("nats: timeout")).MinTimes(1)
	client.EXPECT().SetClassStatus(gomock.Any(), gomock.Any()).Return(nil)

	if err := r.updateCommitStatusForRun(context.Background(), &tfe.Run{ID: "run-a", Status: status}, rmd); err == nil {
		t.Fatal("an unfinished apply whose fallback was not recorded must be retried")
	}
}

// A runner plan pipeline with TFR_CLASS that is canceled, like one whose job
// fails because the class policy denies the plan, fails the class and puts
// the MR in Manual Mode.
func TestUpdateClassStatusCanceledPlanFallsBack(t *testing.T) {
	ctrl := gomock.NewController(t)
	client := mocks.NewMockGitClient(ctrl)
	rs := mocks.NewMockStreamClient(ctrl)
	replanner := &fakeReplanner{}
	r := &RunStatusUpdater{cfg: config.C, client: client, rs: rs, replanner: replanner}
	rs.EXPECT().RecordClassPlanResult(classPlanRef, "a", "tfr-1-2", "", false, false, "canceled").Return(nil, false, nil)
	rs.EXPECT().MarkAutoModeManual(gomock.Any(), "the plan for a did not pass (canceled)").Return(true, nil)
	client.EXPECT().SetClassStatus(gomock.Any(), gomock.Any()).Return(nil)
	client.EXPECT().CreateMergeRequestComment(gomock.Any(), 101, testProject, gomock.Any()).Return(nil)

	if err := r.updateClassStatus(context.Background(), &tfe.Run{Status: tfe.RunCanceled}, classPlanRun("a", "tfr-1-2")); err != nil {
		t.Fatal(err)
	}
	if len(replanner.requests) != 1 {
		t.Errorf("re-plan requests = %q, want one", replanner.requests)
	}
}

// A class whose plans all passed without changes says so in TFR/class and
// in the summary: its approval merges the MR without an apply.
func TestReportClassPlansWithoutChanges(t *testing.T) {
	ctrl := gomock.NewController(t)
	client := mocks.NewMockGitClient(ctrl)
	rs := mocks.NewMockStreamClient(ctrl)
	mrRef := runstream.AutoModeMRRef{VcsProvider: "gitlab", Project: testProject, MergeRequest: 101}
	currentClassPlans(rs)
	state := &runstream.ClassPlanState{
		VcsProvider: "gitlab", Project: testProject, MergeRequest: 101, CommitSHA: "abc123", Class: "renovate-safe-plan", Finished: true,
		Workspaces: map[string]*runstream.ClassPlanWorkspace{
			"a": {RunID: "tfr-1-2", Outcome: runstream.ClassPlanPassed},
			"b": {RunID: "tfr-1-3", Outcome: runstream.ClassPlanPassed},
		},
	}
	rs.EXPECT().IsAutoModeManual(mrRef).Return(false, "", nil)
	client.EXPECT().SetClassStatus(gomock.Any(), vcs.ClassStatus{
		Project: testProject, CommitSHA: "abc123", MergeRequestIID: 101,
		State: vcs.CommitStateSuccess, Description: "class renovate-safe-plan: every plan passed without changes",
	}).Return(nil)
	rs.EXPECT().GetAutoModeSummaryNote(mrRef).Return(int64(0), nil)
	client.EXPECT().CreateMergeRequestCommentWithID(gomock.Any(), 101, testProject, gomock.Any()).
		DoAndReturn(func(_ context.Context, _ int, _, body string) (int64, error) {
			for _, want := range []string{"TFR/class` **passed**", "an approval merges the MR without an apply", "| `a` | `tfr-1-2` | passed, no changes |"} {
				if !strings.Contains(body, want) {
					t.Errorf("summary %q does not contain %q", body, want)
				}
			}
			return 4, nil
		})
	rs.EXPECT().SetAutoModeSummaryNote(mrRef, int64(4)).Return(nil)
	rs.EXPECT().MarkClassPlansReported(classPlanRef, "").Return(nil)

	if err := tfc_trigger.ReportClassPlans(context.Background(), client, rs, state, false); err != nil {
		t.Fatal(err)
	}
}

// Auto Mode never applies a merge-only class, so its plan that passes with
// changes puts the MR in Manual Mode, as a failed plan does. Here the MR's
// first commit planned without changes, and a later push brought changes:
// the push's plan falls back, and its commit is planned again without the
// class.
func TestUpdateClassStatusMergeOnlyPlanWithChangesFallsBack(t *testing.T) {
	ctrl := gomock.NewController(t)
	client := mocks.NewMockGitClient(ctrl)
	rs := mocks.NewMockStreamClient(ctrl)
	replanner := &fakeReplanner{}
	r := &RunStatusUpdater{cfg: config.C, client: client, rs: rs, replanner: replanner}
	mrRef := runstream.AutoModeMRRef{VcsProvider: "gitlab", Project: testProject, MergeRequest: 101}
	mergeOnlyRun := func(sha string) *runstream.TFRunMetadata {
		rmd := classPlanRun("a", "run-"+sha)
		rmd.CommitSHA = sha
		rmd.MergeOnly = true
		return rmd
	}

	// The first commit's plan has no changes: the MR stays in Auto Mode.
	rs.EXPECT().RecordClassPlanResult(classPlanRef, "a", "run-abc123", "", true, false, "planned_and_finished").Return(nil, false, nil)
	if err := r.updateClassStatus(context.Background(), &tfe.Run{Status: tfe.RunPlannedAndFinished}, mergeOnlyRun("abc123")); err != nil {
		t.Fatal(err)
	}

	pushRef := classPlanRef
	pushRef.CommitSHA = "def456"
	rs.EXPECT().RecordClassPlanResult(pushRef, "a", "run-def456", "", true, true, "planned_and_finished").Return(nil, false, nil)
	rs.EXPECT().MarkAutoModeManual(mrRef, "class tags is merge-only, and the plan for a has changes").Return(true, nil)
	client.EXPECT().SetClassStatus(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, s vcs.ClassStatus) error {
		if s.State != vcs.CommitStateSkipped || s.CommitSHA != "def456" || s.Description != "Manual Mode: class tags is merge-only, and the plan for a has changes" {
			t.Errorf("unexpected class status %+v", s)
		}
		return nil
	})
	client.EXPECT().CreateMergeRequestComment(gomock.Any(), 101, testProject, gomock.Any()).DoAndReturn(func(_ context.Context, _ int, _, msg string) error {
		if !strings.Contains(msg, "now runs in Manual Mode because class tags is merge-only") {
			t.Errorf("unexpected comment %q", msg)
		}
		return nil
	})
	if err := r.updateClassStatus(context.Background(), &tfe.Run{Status: tfe.RunPlannedAndFinished, HasChanges: true}, mergeOnlyRun("def456")); err != nil {
		t.Fatal(err)
	}
	if len(replanner.requests) != 1 || replanner.requests[0] != testProject+"!101@def456" {
		t.Errorf("re-plan requests = %q, want one for the push's commit", replanner.requests)
	}
}

// A merge-only class whose plans passed with changes never reports a passed
// TFR/class, even when its fallback to Manual Mode did not land.
func TestReportClassPlansFailsAMergeOnlyClassWithChanges(t *testing.T) {
	ctrl := gomock.NewController(t)
	client := mocks.NewMockGitClient(ctrl)
	rs := mocks.NewMockStreamClient(ctrl)
	mrRef := runstream.AutoModeMRRef{VcsProvider: "gitlab", Project: testProject, MergeRequest: 101}
	currentClassPlans(rs)
	state := &runstream.ClassPlanState{
		VcsProvider: "gitlab", Project: testProject, MergeRequest: 101, CommitSHA: "abc123", Class: "tags", Finished: true,
		Workspaces: map[string]*runstream.ClassPlanWorkspace{
			"a": {RunID: "run-a", Outcome: runstream.ClassPlanPassed, HasChanges: true},
			"b": {RunID: "run-b", Outcome: runstream.ClassPlanPassed},
		},
	}
	rs.EXPECT().IsAutoModeManual(mrRef).Return(false, "", nil)
	client.EXPECT().SetClassStatus(gomock.Any(), vcs.ClassStatus{
		Project: testProject, CommitSHA: "abc123", MergeRequestIID: 101,
		State: vcs.CommitStateFailed, Description: "class tags failed: class tags is merge-only, and the plan for a has changes",
	}).Return(nil)
	rs.EXPECT().GetAutoModeSummaryNote(mrRef).Return(int64(0), nil)
	client.EXPECT().CreateMergeRequestCommentWithID(gomock.Any(), 101, testProject, gomock.Any()).
		DoAndReturn(func(_ context.Context, _ int, _, body string) (int64, error) {
			if !strings.Contains(body, "TFR/class` **failed**") {
				t.Errorf("summary %q does not say the class failed", body)
			}
			return 1, nil
		})
	rs.EXPECT().SetAutoModeSummaryNote(mrRef, int64(1)).Return(nil)
	rs.EXPECT().MarkClassPlansReported(classPlanRef, "").Return(nil)

	if err := tfc_trigger.ReportClassPlans(context.Background(), client, rs, state, true); err != nil {
		t.Fatal(err)
	}
}
