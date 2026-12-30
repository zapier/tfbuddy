package gitlab_hooks

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/zapier/tfbuddy/internal/config"
	"github.com/zapier/tfbuddy/pkg/mocks"
	"github.com/zapier/tfbuddy/pkg/runstream"
	"github.com/zapier/tfbuddy/pkg/tfc_api"
	"github.com/zapier/tfbuddy/pkg/tfc_trigger"
	"github.com/zapier/tfbuddy/pkg/utils"
	"github.com/zapier/tfbuddy/pkg/vcs"
	gogitlab "gitlab.com/gitlab-org/api/client-go"
	"go.uber.org/mock/gomock"
)

// autoModeSourceConfig is the MR's own .tfbuddy.yaml: one workspace that every
// change triggers.
const autoModeSourceConfig = `
workspaces:
  - name: svc-a
    organization: zapier-test
    mode: apply-before-merge
    autoMerge: true
    triggerDirs: ["**"]
`

const autoModeTargetConfig = `
autoMode:
  authors:
    - username: tags-bot
      commitEmails: [tags-bot@example.com]
  classes:
    - name: tags
      authors: [tags-bot]
      paths: ["**/tags.auto.tfvars.json"]
      workspaces: ["svc-*"]
`

func TestPlanStatusBlocker(t *testing.T) {
	green := []vcs.CommitJobStatus{
		fakeJobStatus{name: "TFR/plan/svc-a", status: "success"},
		fakeJobStatus{name: "TFR/plan/svc-b", status: "success"},
		fakeJobStatus{name: "TFR/apply/svc-a", status: "pending"},
		fakeJobStatus{name: vcs.ClassStatusName, status: "success"},
	}
	if got := planStatusBlocker(green, tfbuddyUsername, nil); got != "" {
		t.Fatalf("expected green plans and class to pass, got %q", got)
	}
	// GitLab usernames are case-insensitive.
	if got := planStatusBlocker(green, "TFBuddy", nil); got != "" {
		t.Fatalf("expected TFBuddy's statuses to count whatever the case, got %q", got)
	}

	// GitLab lists a name once per pipeline. A pending plan and TFR/class
	// posted on an external pipeline before the MR pipeline existed do not
	// block their newer results on the MR pipeline.
	twoPipelines := []vcs.CommitJobStatus{
		fakeJobStatus{id: 1, name: "TFR/plan/svc-a", status: "pending", pipelineID: 7},
		fakeJobStatus{id: 2, name: vcs.ClassStatusName, status: "pending", pipelineID: 7},
		fakeJobStatus{id: 3, name: "TFR/plan/svc-a", status: "success", pipelineID: 8},
		fakeJobStatus{id: 4, name: vcs.ClassStatusName, status: "success", pipelineID: 8},
	}
	if got := planStatusBlocker(twoPipelines, tfbuddyUsername, nil); got != "" {
		t.Fatalf("expected the newest status of each name to count, got %q", got)
	}

	// Each workspace of the class plans has its own green plan status.
	if got := planStatusBlocker(green, tfbuddyUsername, []string{"svc-a", "svc-b"}); got != "" {
		t.Fatalf("expected every planned workspace's green status to pass, got %q", got)
	}

	tests := map[string]struct {
		statuses []vcs.CommitJobStatus
		// planned are the workspaces of the class plans.
		planned []string
		want    string
	}{
		"a planned workspace without a plan status": {
			// Both writes of svc-b's status failed, while its outcome and
			// TFR/class were recorded.
			statuses: []vcs.CommitJobStatus{
				fakeJobStatus{name: "TFR/plan/svc-a", status: "success"},
				fakeJobStatus{name: vcs.ClassStatusName, status: "success"},
			},
			planned: []string{"svc-a", "svc-b", "svc-c"},
			want:    "TFR/plan/svc-b, TFR/plan/svc-c is not set on the head commit",
		},
		"a planned workspace whose only plan status is someone else's": {
			statuses: []vcs.CommitJobStatus{
				fakeJobStatus{name: "TFR/plan/svc-a", status: "success"},
				fakeJobStatus{name: "TFR/plan/svc-b", status: "success", author: "mallory"},
				fakeJobStatus{name: vcs.ClassStatusName, status: "success"},
			},
			planned: []string{"svc-a", "svc-b"},
			want:    "TFR/plan/svc-b on the head commit was not posted by TFBuddy",
		},
		"no plans": {
			statuses: []vcs.CommitJobStatus{fakeJobStatus{name: vcs.ClassStatusName, status: "success"}},
			want:     "no plans",
		},
		"a plan still running": {
			statuses: []vcs.CommitJobStatus{
				fakeJobStatus{name: "TFR/plan/svc-a", status: "running"},
				fakeJobStatus{name: vcs.ClassStatusName, status: "success"},
			},
			want: "TFR/plan/svc-a (running)",
		},
		"class not set": {
			statuses: []vcs.CommitJobStatus{fakeJobStatus{name: "TFR/plan/svc-a", status: "success"}},
			want:     "TFR/class is not set",
		},
		"class failed": {
			statuses: []vcs.CommitJobStatus{
				fakeJobStatus{name: "TFR/plan/svc-a", status: "success"},
				fakeJobStatus{name: vcs.ClassStatusName, status: "failed"},
			},
			want: "TFR/class is failed",
		},
		"green statuses from someone else are ignored": {
			statuses: []vcs.CommitJobStatus{
				fakeJobStatus{name: "TFR/plan/svc-a", status: "success", author: "mallory"},
				fakeJobStatus{name: vcs.ClassStatusName, status: "success", author: "mallory"},
			},
			want: "TFR/class, TFR/plan/svc-a on the head commit was not posted by TFBuddy",
		},
		"a foreign green class does not replace a missing one": {
			statuses: []vcs.CommitJobStatus{
				fakeJobStatus{name: "TFR/plan/svc-a", status: "success"},
				fakeJobStatus{name: vcs.ClassStatusName, status: "success", author: "mallory"},
			},
			want: "TFR/class on the head commit was not posted by TFBuddy",
		},
		"a foreign plan for a workspace TFBuddy never planned": {
			statuses: []vcs.CommitJobStatus{
				fakeJobStatus{name: "TFR/plan/svc-a", status: "success"},
				fakeJobStatus{name: "TFR/plan/svc-b", status: "success", author: "mallory"},
				fakeJobStatus{name: vcs.ClassStatusName, status: "success"},
			},
			want: "TFR/plan/svc-b on the head commit was not posted by TFBuddy",
		},
		"TFBuddy's account is unknown": {
			statuses: green,
			want:     "account is unknown",
		},
		"a newer failed plan on another pipeline": {
			statuses: []vcs.CommitJobStatus{
				fakeJobStatus{id: 1, name: "TFR/plan/svc-a", status: "success", pipelineID: 7},
				fakeJobStatus{id: 2, name: "TFR/plan/svc-a", status: "failed", pipelineID: 8},
				fakeJobStatus{id: 3, name: vcs.ClassStatusName, status: "success", pipelineID: 8},
			},
			want: "TFR/plan/svc-a (failed)",
		},
		"a newer failed class on another pipeline": {
			statuses: []vcs.CommitJobStatus{
				fakeJobStatus{id: 1, name: "TFR/plan/svc-a", status: "success", pipelineID: 8},
				fakeJobStatus{id: 3, name: vcs.ClassStatusName, status: "failed", pipelineID: 8},
				fakeJobStatus{id: 2, name: vcs.ClassStatusName, status: "success", pipelineID: 7},
			},
			want: "TFR/class is failed",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			account := tfbuddyUsername
			if name == "TFBuddy's account is unknown" {
				account = ""
			}
			if got := planStatusBlocker(tt.statuses, account, tt.planned); !strings.Contains(got, tt.want) || got == "" {
				t.Fatalf("blocker = %q, want it to mention %q", got, tt.want)
			}
		})
	}
}

// autoModeFixture drives processMergeRequestEvent with an "approved" event.
type autoModeFixture struct {
	ctrl    *gomock.Controller
	worker  *GitlabEventWorker
	client  *mocks.MockGitClient
	mr      *mocks.MockDetailedMR
	trigger *mocks.MockTrigger
	stream  *mocks.MockStreamClient
	// changedFiles are the files the MR changes. They fit the tags class
	// unless a test sets others.
	changedFiles []string
	// targetConfig is the default branch's .tfbuddy.yaml; empty means
	// autoModeTargetConfig.
	targetConfig string
	// created holds the options of every trigger the worker built.
	created []*tfc_trigger.TFCTriggerOptions
}

func newAutoModeFixture(t *testing.T, autoModeEnabled bool) *autoModeFixture {
	t.Helper()
	ctrl := gomock.NewController(t)
	f := &autoModeFixture{
		ctrl:         ctrl,
		client:       mocks.NewMockGitClient(ctrl),
		mr:           mocks.NewMockDetailedMR(ctrl),
		trigger:      mocks.NewMockTrigger(ctrl),
		stream:       mocks.NewMockStreamClient(ctrl),
		changedFiles: []string{"services/api/prod/main-us-east-1/tags.auto.tfvars.json"},
	}
	cfg := config.C
	cfg.AutoModeEnabled = autoModeEnabled
	cfg.RunnerEnabled = true
	cfg.GitlabProjectAllowList = []string{"zapier/"}
	f.worker = &GitlabEventWorker{
		cfg:       cfg,
		gl:        f.client,
		tfc:       &hookRunner{MockApiClient: mocks.NewMockApiClient(ctrl)},
		runstream: f.stream,
		triggerCreation: func(_ config.Config, _ vcs.GitClient, _ tfc_api.ApiClient, _ runstream.StreamClient, opts *tfc_trigger.TFCTriggerOptions) tfc_trigger.Trigger {
			f.created = append(f.created, opts)
			return f.trigger
		},
	}
	return f
}

// applies is the apply triggers the worker built. The MR event handler builds
// a plan trigger for every GitLab action before it looks at the action, so a
// built trigger alone does not mean anything ran.
func (f *autoModeFixture) applies() []*tfc_trigger.TFCTriggerOptions {
	var applies []*tfc_trigger.TFCTriggerOptions
	for _, opts := range f.created {
		if opts.Action == tfc_trigger.ApplyAction {
			applies = append(applies, opts)
		}
	}
	return applies
}

// expectMR makes the API's MR an open, mergeable one by author, with the
// Auto Mode config on its target branch.
func (f *autoModeFixture) expectMR(author string) {
	a := mocks.NewMockMRAuthor(f.ctrl)
	a.EXPECT().GetUsername().Return(author).AnyTimes()
	f.mr.EXPECT().GetAuthor().Return(a).AnyTimes()
	f.mr.EXPECT().GetTargetBranch().Return("main").AnyTimes()
	f.mr.EXPECT().GetSourceBranch().Return("tags-bot/tags").AnyTimes()
	f.mr.EXPECT().GetInternalID().Return(gateMRIID).AnyTimes()
	f.mr.EXPECT().GetState().Return("opened").AnyTimes()
	f.mr.EXPECT().IsDraft().Return(false).AnyTimes()
	f.mr.EXPECT().HasConflicts().Return(false).AnyTimes()
	f.mr.EXPECT().GetHeadSHA().Return(gateCommitSHA).AnyTimes()
	f.client.EXPECT().GetMergeRequest(gomock.Any(), gateMRIID, gateProject).Return(f.mr, nil)
	// An MR that fits no class says so in TFR/class.
	f.client.EXPECT().SetClassStatus(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	f.client.EXPECT().GetProjectSettings(gomock.Any(), gateProject).Return(fakeProjectSettings{}, nil).AnyTimes()
	target := f.targetConfig
	if target == "" {
		target = autoModeTargetConfig
	}
	f.client.EXPECT().GetRepoFile(gomock.Any(), gateProject, ".tfbuddy.yaml", "main").Return([]byte(target), nil).AnyTimes()
	f.client.EXPECT().GetRepoFile(gomock.Any(), gateProject, ".tfbuddy.yaml", "tags-bot/tags").Return([]byte(autoModeSourceConfig), nil).AnyTimes()
	f.client.EXPECT().GetMergeRequestModifiedFiles(gomock.Any(), gateMRIID, gateProject).Return(f.changedFiles, nil).AnyTimes()
	// The diff GitLab serves is the head's: an Auto Mode author's MR finds
	// its workspaces and class from it.
	changes := &vcs.MRChanges{BaseSHA: "base1", HeadSHA: gateCommitSHA}
	for _, file := range f.changedFiles {
		changes.Files = append(changes.Files, vcs.ChangedFile{OldPath: file, NewPath: file})
	}
	f.client.EXPECT().GetMergeRequestChanges(gomock.Any(), gateMRIID, gateProject).Return(changes, nil).AnyTimes()
	// Not in Manual Mode yet, and a fallback finds it already marked, unless
	// a test registered other answers first.
	f.stream.EXPECT().IsAutoModeManual(gomock.Any()).Return(false, "", nil).AnyTimes()
	f.stream.EXPECT().MarkAutoModeManual(gomock.Any(), gomock.Any()).Return(false, nil).AnyTimes()
	f.client.EXPECT().GetMergeRequestCommits(gomock.Any(), gateMRIID, gateProject).Return([]vcs.MRCommit{
		{SHA: gateCommitSHA, AuthorEmail: "tags-bot@example.com", CommitterEmail: "tags-bot@example.com"},
	}, nil).AnyTimes()
}

// passedClassPlans are the recorded class plans of a head commit whose tags
// class passed.
func passedClassPlans() *runstream.ClassPlanState {
	return &runstream.ClassPlanState{
		VcsProvider: "gitlab", Project: gateProject, MergeRequest: gateMRIID, CommitSHA: gateCommitSHA,
		Class: "tags", Finished: true, Reported: true,
		Workspaces: map[string]*runstream.ClassPlanWorkspace{"svc-a": {RunID: "run-a", Outcome: runstream.ClassPlanPassed}},
	}
}

// expectGates answers every gate the approval checks. The head commit's
// recorded class plans passed, unless a test registered other ones first.
func (f *autoModeFixture) expectGates(approved bool, buildStatus string) {
	f.stream.EXPECT().GetClassPlans(runstream.ClassPlanRef{VcsProvider: "gitlab", Project: gateProject, MergeRequest: gateMRIID, CommitSHA: gateCommitSHA}).
		Return(passedClassPlans(), nil).AnyTimes()
	f.client.EXPECT().GetAuthenticatedUsername(gomock.Any()).Return(tfbuddyUsername, nil).AnyTimes()
	approvals := mocks.NewMockMRApproved(f.ctrl)
	approvals.EXPECT().IsApproved().Return(approved).AnyTimes()
	f.client.EXPECT().GetMergeRequestApprovals(gomock.Any(), gateMRIID, gateProject).Return(approvals, nil)
	f.client.EXPECT().GetCommitJobStatuses(gomock.Any(), gateProject, gateCommitSHA).Return([]vcs.CommitJobStatus{
		fakeJobStatus{name: "TFR/plan/svc-a", status: "success", pipelineID: 900},
		fakeJobStatus{name: vcs.ClassStatusName, status: "success", pipelineID: 900},
		fakeJobStatus{name: "aa:code-review", status: buildStatus, pipelineID: 900},
	}, nil).AnyTimes()
	f.client.EXPECT().GetPipelinesForCommit(gomock.Any(), gateProject, gateCommitSHA).Return([]vcs.ProjectPipeline{
		fakePipeline{id: 900, source: vcs.PipelineSourceMergeRequestEvent, status: "running", ref: fmt.Sprintf("refs/merge-requests/%d/head", gateMRIID)},
	}, nil).AnyTimes()
}

func mergeEventMsg(action string) *MergeRequestEventMsg {
	event := &gogitlab.MergeEvent{}
	event.Project.PathWithNamespace = gateProject
	event.ObjectAttributes.IID = gateMRIID
	event.ObjectAttributes.Action = action
	event.ObjectAttributes.SourceBranch = "tags-bot/tags"
	event.ObjectAttributes.LastCommit.ID = gateCommitSHA
	event.ObjectAttributes.Source = &gogitlab.Repository{PathWithNamespace: gateProject}
	return &MergeRequestEventMsg{Payload: event, DeliveryID: "delivery-1", Context: context.Background()}
}

// An approval whose MR diff GitLab has not updated for the head yet decides
// nothing and starts nothing: the event is handled again later.
func TestAutoModeApproval_StaleDiffStartsNothing(t *testing.T) {
	f := newAutoModeFixture(t, true)
	f.client.EXPECT().GetMergeRequestChanges(gomock.Any(), gateMRIID, gateProject).
		Return(&vcs.MRChanges{BaseSHA: "base1", HeadSHA: "older-sha", Files: []vcs.ChangedFile{{OldPath: f.changedFiles[0], NewPath: f.changedFiles[0]}}}, nil).
		MinTimes(2)
	f.expectMR("tags-bot")

	_, err := f.worker.processMergeRequestEvent(mergeEventMsg("approved"))
	if err == nil || errors.Is(err, utils.ErrPermanent) || !strings.Contains(err.Error(), "the MR's diff is for commit older-s") {
		t.Fatalf("expected an error that is not permanent, got %v", err)
	}
	if applies := f.applies(); len(applies) != 0 {
		t.Fatalf("expected no apply, but an apply trigger was built: %+v", applies[0])
	}
}

func TestAutoModeApproval_StartsApplyForAutoModeMR(t *testing.T) {
	f := newAutoModeFixture(t, true)
	f.expectMR("tags-bot")
	f.expectGates(true, "success")
	f.trigger.EXPECT().TriggerTFCEvents(gomock.Any()).Return(&tfc_trigger.TriggeredTFCWorkspaces{Executed: []string{"svc-a"}}, nil)

	if _, err := f.worker.processMergeRequestEvent(mergeEventMsg("approved")); err != nil {
		t.Fatal(err)
	}
	if len(f.created) != 1 {
		t.Fatalf("expected one trigger, got %d", len(f.created))
	}
	opts := f.created[0]
	if opts.Action != tfc_trigger.ApplyAction || opts.CommitSHA != gateCommitSHA || opts.DeliveryID != "delivery-1" ||
		opts.MergeRequestIID != gateMRIID || opts.VcsProvider != "gitlab" || !opts.AutoModeApproval {
		t.Errorf("unexpected trigger options: %+v", opts)
	}
}

func TestAutoModeApproval_DoesNotApply(t *testing.T) {
	tests := []struct {
		name            string
		autoModeEnabled bool
		action          string
		// setup registers the only GitLab calls the case may make.
		setup       func(f *autoModeFixture)
		wantComment string
	}{
		{
			name:            "Auto Mode is off",
			autoModeEnabled: false,
			action:          "approved",
			setup:           func(f *autoModeFixture) {},
		},
		{
			name:            "runner mode is off",
			autoModeEnabled: true,
			action:          "approved",
			setup:           func(f *autoModeFixture) { f.worker.cfg.RunnerEnabled = false },
		},
		{
			name:            "an MR whose workspace does not run in runner mode",
			autoModeEnabled: true,
			action:          "approved",
			setup: func(f *autoModeFixture) {
				f.worker.tfc.(*hookRunner).notRunner = true
				f.expectMR("tags-bot")
			},
		},
		{
			name:            "a person's MR",
			autoModeEnabled: true,
			action:          "approved",
			setup:           func(f *autoModeFixture) { f.expectMR("a-person") },
		},
		{
			name:            "an MR that fits no class falls back to Manual Mode",
			autoModeEnabled: true,
			action:          "approved",
			setup: func(f *autoModeFixture) {
				f.changedFiles = []string{"services/api/prod/main-us-east-1/main.tf"}
				f.expectMR("tags-bot")
			},
		},
		{
			name:            "a single approval, not the MR's full approval",
			autoModeEnabled: true,
			action:          "approval",
			setup:           func(f *autoModeFixture) {},
		},
		{
			name:            "no longer approved when the event is handled",
			autoModeEnabled: true,
			action:          "approved",
			setup: func(f *autoModeFixture) {
				f.expectMR("tags-bot")
				f.expectGates(false, "success")
			},
			wantComment: "the MR is not approved",
		},
		{
			name:            "the pipeline has not succeeded",
			autoModeEnabled: true,
			action:          "approved",
			setup: func(f *autoModeFixture) {
				f.expectMR("tags-bot")
				f.expectGates(true, "running")
			},
			wantComment: "still waiting on: aa:code-review (running)",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newAutoModeFixture(t, tt.autoModeEnabled)
			tt.setup(f)
			if tt.wantComment != "" {
				f.client.EXPECT().CreateMergeRequestComment(gomock.Any(), gateMRIID, gateProject, gomock.Any()).
					DoAndReturn(func(_ context.Context, _ int, _ string, msg string) error {
						if !strings.Contains(msg, tt.wantComment) {
							t.Errorf("comment = %q, want it to mention %q", msg, tt.wantComment)
						}
						return nil
					})
			}

			if _, err := f.worker.processMergeRequestEvent(mergeEventMsg(tt.action)); err != nil {
				t.Fatal(err)
			}
			if applies := f.applies(); len(applies) != 0 {
				t.Fatalf("expected no apply, but an apply trigger was built: %+v", applies[0])
			}
		})
	}
}

// A green TFR/class is only what TFBuddy last wrote to GitLab: a failed write,
// or a late one from plans begun again since, can leave it green. The gate
// also needs the head's recorded class plans to have passed, with the class
// the apply would use.
func TestAutoModeApproval_RecordedClassPlansDecide(t *testing.T) {
	unfinished := passedClassPlans()
	unfinished.Finished = false
	unfinished.Workspaces["svc-a"].Outcome = runstream.ClassPlanPending
	failed := passedClassPlans()
	failed.Workspaces["svc-a"].Outcome = runstream.ClassPlanFailed
	otherClass := passedClassPlans()
	otherClass.Class = "renovate-safe-plan"
	for _, tt := range []struct {
		name        string
		state       *runstream.ClassPlanState
		err         error
		wantComment string
	}{
		{name: "no recorded plans", err: runstream.ErrClassPlansNotFound, wantComment: "no recorded class plans"},
		{name: "unreadable plans", err: errors.New("nats: timeout"), wantComment: "could not read the head commit's class plans"},
		{name: "plans still running", state: unfinished, wantComment: "have not all finished"},
		{name: "a plan failed", state: failed, wantComment: "the class plan for svc-a did not pass"},
		{name: "planned with another class", state: otherClass, wantComment: "planned with class renovate-safe-plan, not tags"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newAutoModeFixture(t, true)
			f.expectMR("tags-bot")
			f.stream.EXPECT().GetClassPlans(gomock.Any()).Return(tt.state, tt.err)
			f.expectGates(true, "success")
			f.client.EXPECT().CreateMergeRequestComment(gomock.Any(), gateMRIID, gateProject, gomock.Any()).
				DoAndReturn(func(_ context.Context, _ int, _ string, msg string) error {
					if !strings.Contains(msg, tt.wantComment) {
						t.Errorf("comment = %q, want it to mention %q", msg, tt.wantComment)
					}
					return nil
				})

			if _, err := f.worker.processMergeRequestEvent(mergeEventMsg("approved")); err != nil {
				t.Fatal(err)
			}
			if applies := f.applies(); len(applies) != 0 {
				t.Fatalf("expected no apply, but an apply trigger was built: %+v", applies[0])
			}
		})
	}
}

// A delayed approval event for a commit the MR has moved past starts nothing,
// and says nothing: the head's approval sends its own event.
func TestAutoModeApproval_StaleEventDoesNotApply(t *testing.T) {
	f := newAutoModeFixture(t, true)
	f.mr.EXPECT().GetHeadSHA().Return("newer-sha").AnyTimes()
	f.expectMR("tags-bot")
	// No approval, status, pipeline or comment expectation: the event is
	// dropped before any gate.

	if _, err := f.worker.processMergeRequestEvent(mergeEventMsg("approved")); err != nil {
		t.Fatal(err)
	}
	if applies := f.applies(); len(applies) != 0 {
		t.Fatalf("expected no apply, but an apply trigger was built: %+v", applies[0])
	}
}

// A workspace of the class plans whose TFR/plan status is missing blocks the
// approval, even though its outcome was recorded and TFR/class passed: both
// writes of its status can fail while the class is reported.
func TestAutoModeApproval_MissingPlanStatusDoesNotApply(t *testing.T) {
	f := newAutoModeFixture(t, true)
	f.expectMR("tags-bot")
	plans := passedClassPlans()
	plans.Workspaces["svc-b"] = &runstream.ClassPlanWorkspace{RunID: "run-b", Outcome: runstream.ClassPlanPassed}
	f.stream.EXPECT().GetClassPlans(gomock.Any()).Return(plans, nil).AnyTimes()
	// Only TFR/plan/svc-a is on the head commit.
	f.expectGates(true, "success")
	var comments []string
	f.client.EXPECT().CreateMergeRequestComment(gomock.Any(), gateMRIID, gateProject, gomock.Any()).
		DoAndReturn(func(_ context.Context, _ int, _ string, msg string) error {
			comments = append(comments, msg)
			return nil
		})

	if _, err := f.worker.processMergeRequestEvent(mergeEventMsg("approved")); err != nil {
		t.Fatal(err)
	}
	if applies := f.applies(); len(applies) != 0 {
		t.Fatalf("expected no apply, but an apply trigger was built: %+v", applies[0])
	}
	if len(comments) != 1 || !strings.Contains(comments[0], "TFR/plan/svc-b is not set on the head commit") {
		t.Errorf("comments = %q, want one that says TFR/plan/svc-b is not set", comments)
	}
}

// Green TFR/* statuses that someone other than TFBuddy posted do not start an
// apply.
func TestAutoModeApproval_ForeignStatusesDoNotApply(t *testing.T) {
	f := newAutoModeFixture(t, true)
	f.expectMR("tags-bot")
	// The gate reads the recorded plans to know which workspaces need a
	// plan status of their own.
	f.stream.EXPECT().GetClassPlans(gomock.Any()).Return(passedClassPlans(), nil).AnyTimes()
	approvals := mocks.NewMockMRApproved(f.ctrl)
	approvals.EXPECT().IsApproved().Return(true).AnyTimes()
	f.client.EXPECT().GetMergeRequestApprovals(gomock.Any(), gateMRIID, gateProject).Return(approvals, nil)
	f.client.EXPECT().GetAuthenticatedUsername(gomock.Any()).Return(tfbuddyUsername, nil)
	f.client.EXPECT().GetCommitJobStatuses(gomock.Any(), gateProject, gateCommitSHA).Return([]vcs.CommitJobStatus{
		fakeJobStatus{name: "TFR/plan/svc-a", status: "success", pipelineID: 900, author: "a-developer"},
		fakeJobStatus{name: vcs.ClassStatusName, status: "success", pipelineID: 900, author: "a-developer"},
		fakeJobStatus{name: "aa:code-review", status: "success", pipelineID: 900, author: "a-developer"},
	}, nil)
	f.client.EXPECT().GetPipelinesForCommit(gomock.Any(), gateProject, gateCommitSHA).Return([]vcs.ProjectPipeline{
		fakePipeline{id: 900, source: vcs.PipelineSourceMergeRequestEvent, status: "success", ref: fmt.Sprintf("refs/merge-requests/%d/head", gateMRIID)},
	}, nil)
	f.client.EXPECT().CreateMergeRequestComment(gomock.Any(), gateMRIID, gateProject, gomock.Any()).
		DoAndReturn(func(_ context.Context, _ int, _ string, msg string) error {
			if !strings.Contains(msg, "was not posted by TFBuddy") {
				t.Errorf("comment = %q, want it to say the statuses are not TFBuddy's", msg)
			}
			return nil
		})

	if _, err := f.worker.processMergeRequestEvent(mergeEventMsg("approved")); err != nil {
		t.Fatal(err)
	}
	if applies := f.applies(); len(applies) != 0 {
		t.Fatalf("expected no apply, but an apply trigger was built: %+v", applies[0])
	}
}

// A re-plan TFBuddy asked for arrives as an MR event, and the MR event worker
// plans the head commit, in Manual Mode, like a push.
func TestManualModeReplanEvent(t *testing.T) {
	for _, tt := range []struct {
		name, state, head string
		wantPlan          bool
	}{
		{name: "the head commit is planned", state: "opened", head: gateCommitSHA, wantPlan: true},
		// Its push may have decided the mode before the fallback, even if it
		// is still planning.
		{name: "an old commit plans the head instead", state: "opened", head: "newer-sha", wantPlan: true},
		{name: "a merged MR is not", state: "merged", head: gateCommitSHA},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newAutoModeFixture(t, true)
			f.mr.EXPECT().GetState().Return(tt.state).AnyTimes()
			f.mr.EXPECT().GetHeadSHA().Return(tt.head).AnyTimes()
			f.mr.EXPECT().GetSourceBranch().Return("tags-bot/tags").AnyTimes()
			f.client.EXPECT().GetMergeRequest(gomock.Any(), gateMRIID, gateProject).Return(f.mr, nil)
			if tt.wantPlan {
				f.trigger.EXPECT().TriggerTFCEvents(gomock.Any()).Return(&tfc_trigger.TriggeredTFCWorkspaces{}, nil)
			}

			msg := manualModeReplanMsg(gateProject, gateMRIID, gateCommitSHA)
			msg.Context = context.Background()
			if id := msg.GetId(context.Background()); !strings.Contains(id, gateCommitSHA) || !strings.Contains(id, gateProject) {
				t.Errorf("message ID %q must name the project and commit, so only a duplicate request is dropped", id)
			}
			other := manualModeReplanMsg("zapier/other", gateMRIID, gateCommitSHA)
			if other.GetId(context.Background()) == msg.GetId(context.Background()) {
				t.Errorf("two projects' re-plans of the same IID and commit share the message ID %q", msg.GetId(context.Background()))
			}
			if _, err := f.worker.processMergeRequestEvent(msg); err != nil {
				t.Fatal(err)
			}
			if !tt.wantPlan {
				if len(f.created) != 0 {
					t.Fatalf("expected no plan, got %+v", f.created[0])
				}
				return
			}
			opts := f.created[0]
			if opts.Action != tfc_trigger.PlanAction || opts.CommitSHA != tt.head || opts.Branch != "tags-bot/tags" ||
				opts.DeliveryID != "tfbuddy-manual-mode-replan/"+gateCommitSHA || opts.AutoModeApproval {
				t.Errorf("unexpected plan options %+v", opts)
			}
		})
	}
}

// The gate no longer reads named CI jobs: the approval bot requires the
// review jobs. A default branch that still sets requiredJobs is an invalid
// config, so an approval decides no class, starts nothing, posts nothing and
// puts nothing in Manual Mode, rather than apply without the jobs it names.
func TestAutoModeApproval_RemovedRequiredJobsStartsNothing(t *testing.T) {
	f := newAutoModeFixture(t, true)
	f.targetConfig = strings.Replace(autoModeTargetConfig, "  classes:", "  requiredJobs: [\"aa:code-review\"]\n  classes:", 1)
	f.stream.EXPECT().MarkAutoModeManual(gomock.Any(), gomock.Any()).DoAndReturn(func(runstream.AutoModeMRRef, string) (bool, error) {
		t.Error("an invalid config must not put the MR in Manual Mode")
		return false, nil
	}).AnyTimes()
	f.expectMR("tags-bot")

	_, err := f.worker.processMergeRequestEvent(mergeEventMsg("approved"))
	if err == nil || !errors.Is(err, utils.ErrPermanent) || !strings.Contains(err.Error(), "requiredJobs is no longer supported") {
		t.Fatalf("expected a permanent error that names requiredJobs, got %v", err)
	}
	if applies := f.applies(); len(applies) != 0 {
		t.Fatalf("expected no apply, but an apply trigger was built: %+v", applies[0])
	}
}

// A failed or canceled pipeline does not pass, even when none of its job
// statuses blocks, and neither does a pipeline with no job statuses yet, such
// as one GitLab created after the statuses were read.
func TestAutoModePipelineBlocker(t *testing.T) {
	w := &GitlabEventWorker{cfg: config.C}
	w.cfg.RunnerEnabled = true
	pipeline := func(status string) vcs.ProjectPipeline {
		return fakePipeline{id: 900, source: vcs.PipelineSourceMergeRequestEvent, status: status}
	}
	ours := []vcs.CommitJobStatus{
		fakeJobStatus{name: "TFR/plan/svc-a", status: "success", pipelineID: 900},
		fakeJobStatus{name: "TFR/apply/svc-a", status: "pending", pipelineID: 900},
		fakeJobStatus{name: vcs.ClassStatusName, status: "success", pipelineID: 900},
	}
	withJob := func(status string, allowFailure bool) []vcs.CommitJobStatus {
		return append(slices.Clone(ours), fakeJobStatus{name: "build", status: status, pipelineID: 900, allowFailure: allowFailure})
	}
	for _, tt := range []struct {
		name     string
		pipeline vcs.ProjectPipeline
		statuses []vcs.CommitJobStatus
		want     string
	}{
		{name: "green jobs, pending apply status", pipeline: pipeline("running"), statuses: withJob("success", false)},
		{name: "a failed job", pipeline: pipeline("failed"), statuses: withJob("failed", false), want: "still waiting on: build (failed)"},
		{name: "a failed pipeline whose jobs do not block", pipeline: pipeline("failed"), statuses: withJob("failed", true), want: "pipeline 900 is failed"},
		{name: "a canceled pipeline", pipeline: pipeline("canceled"), statuses: withJob("manual", false), want: "pipeline 900 is canceled"},
		{name: "no job statuses yet", pipeline: pipeline("running"), statuses: ours, want: "pipeline 900 has no job statuses yet"},
		{name: "job statuses of another pipeline only", pipeline: pipeline("running"),
			statuses: append(slices.Clone(ours), fakeJobStatus{name: "build", status: "success", pipelineID: 899}), want: "has no job statuses yet"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := w.autoModePipelineBlocker(tt.pipeline, tt.statuses)
			if (tt.want == "") != (got == "") || !strings.Contains(got, tt.want) {
				t.Fatalf("blocker = %q, want %q", got, tt.want)
			}
		})
	}
}

// The gate judges only a pipeline GitLab ran for this MR's own changes. The
// same commit can have a pipeline of another MR, which anyone with Developer
// access can open to have different changes reviewed, or one a person ran by
// hand with variables of their own; neither counts.
func TestAutoModeApproval_OnlyThisMRsPipelineCounts(t *testing.T) {
	thisMR := fmt.Sprintf("refs/merge-requests/%d/head", gateMRIID)
	otherMR := fakePipeline{id: 901, source: vcs.PipelineSourceMergeRequestEvent, status: "success", ref: "refs/merge-requests/999/head"}
	byHand := fakePipeline{id: 902, source: "web", status: "success", ref: "tags-bot/tags"}
	otherBranch := fakePipeline{id: 903, source: vcs.PipelineSourcePush, status: "success", ref: "someone/else"}
	for _, tt := range []struct {
		name        string
		pipelines   []vcs.ProjectPipeline
		wantComment string
	}{
		{
			// The review job failed in this MR's pipeline, so the gate blocks:
			// the newer, green pipelines are not this MR's.
			name:        "this MR's pipeline is judged",
			pipelines:   []vcs.ProjectPipeline{otherMR, byHand, otherBranch, fakePipeline{id: 900, source: vcs.PipelineSourceMergeRequestEvent, status: "failed", ref: thisMR}},
			wantComment: "still waiting on: aa:code-review (failed)",
		},
		{
			name:        "only pipelines of other changes",
			pipelines:   []vcs.ProjectPipeline{otherMR, byHand, otherBranch},
			wantComment: "has no CI pipeline of this MR or its source branch",
		},
		{
			name:        "a push pipeline of the source branch",
			pipelines:   []vcs.ProjectPipeline{otherBranch, fakePipeline{id: 900, source: vcs.PipelineSourcePush, status: "failed", ref: "tags-bot/tags"}},
			wantComment: "still waiting on: aa:code-review (failed)",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newAutoModeFixture(t, true)
			f.expectMR("tags-bot")
			f.client.EXPECT().GetPipelinesForCommit(gomock.Any(), gateProject, gateCommitSHA).Return(tt.pipelines, nil).AnyTimes()
			f.expectGates(true, "failed")
			f.client.EXPECT().CreateMergeRequestComment(gomock.Any(), gateMRIID, gateProject, gomock.Any()).
				DoAndReturn(func(_ context.Context, _ int, _ string, msg string) error {
					if !strings.Contains(msg, tt.wantComment) {
						t.Errorf("comment = %q, want it to mention %q", msg, tt.wantComment)
					}
					return nil
				})

			if _, err := f.worker.processMergeRequestEvent(mergeEventMsg("approved")); err != nil {
				t.Fatal(err)
			}
			if applies := f.applies(); len(applies) != 0 {
				t.Fatalf("expected no apply, but an apply trigger was built: %+v", applies[0])
			}
		})
	}
}

// Auto Mode's own events start applies and plans, so in a repository that is
// not on the run allow list they do nothing: no Auto Mode decision, gate,
// status or comment, like a push there.
func TestAutoModeEvents_RepoNotOnTheRunAllowList(t *testing.T) {
	for _, msg := range []*MergeRequestEventMsg{mergeEventMsg("approved"), manualModeReplanMsg(gateProject, gateMRIID, gateCommitSHA)} {
		t.Run(msg.Payload.ObjectAttributes.Action, func(t *testing.T) {
			f := newAutoModeFixture(t, true)
			f.worker.cfg.RunRepoAllowList = []string{"zapier/other"}
			msg.Context = context.Background()
			// No expectation at all: any GitLab, NATS or trigger call fails
			// the test.

			if _, err := f.worker.processMergeRequestEvent(msg); err != nil {
				t.Fatal(err)
			}
			if len(f.created) != 0 {
				t.Fatalf("expected nothing to run, got %+v", f.created[0])
			}
		})
	}
}
