package tfc_trigger_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zapier/tfbuddy/internal/config"
	"github.com/zapier/tfbuddy/pkg/mocks"
	"github.com/zapier/tfbuddy/pkg/runstream"
	"github.com/zapier/tfbuddy/pkg/tfc_trigger"
	"github.com/zapier/tfbuddy/pkg/vcs"
	"go.uber.org/mock/gomock"
)

const (
	declineSHA    = "abcd12233"
	declineStatus = "skipped: repository is not on the TFBuddy run allow list"
)

type declineJobStatus struct{ name, status string }

func (s declineJobStatus) GetID() int            { return 1 }
func (s declineJobStatus) GetName() string       { return s.name }
func (s declineJobStatus) GetStatus() string     { return s.status }
func (s declineJobStatus) GetPipelineID() int    { return 900 }
func (s declineJobStatus) GetAllowFailure() bool { return false }
func (s declineJobStatus) GetAuthor() string     { return "tfbuddy" }

// declineSuite sets up only what workspace discovery reads, unlike
// InitTestSuite. Any clone, TFC call or other VCS write the test doesn't
// expect fails it.
func declineSuite(t *testing.T, ctrl *gomock.Controller) *mocks.TestSuite {
	t.Helper()
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{}, t)
	ts.MockGitMR.EXPECT().GetInternalID().Return(ts.MetaData.MRIID).AnyTimes()
	ts.MockGitMR.EXPECT().GetSourceBranch().Return(ts.MetaData.SourceBranch).AnyTimes()
	ts.MockGitMR.EXPECT().GetTargetBranch().Return(ts.MetaData.TargetBranch).AnyTimes()
	ts.MockGitClient.EXPECT().GetMergeRequest(gomock.Any(), ts.MetaData.MRIID, ts.MetaData.ProjectNameNS).Return(ts.MockGitMR, nil).AnyTimes()
	ts.MockGitClient.EXPECT().GetRepoFile(gomock.Any(), ts.MetaData.ProjectNameNS, ".tfbuddy.yaml", ts.MetaData.SourceBranch).Return(ts.MetaData.TFBuddyConfig, nil).AnyTimes()
	return ts
}

func declineTrigger(t *testing.T, ts *mocks.TestSuite, appCfg config.Config, source tfc_trigger.TriggerSource) tfc_trigger.Trigger {
	t.Helper()
	opts, err := tfc_trigger.NewTFCTriggerConfig(&tfc_trigger.TFCTriggerOptions{
		Action:                   tfc_trigger.PlanAction,
		Branch:                   ts.MetaData.SourceBranch,
		CommitSHA:                declineSHA,
		ProjectNameWithNamespace: ts.MetaData.ProjectNameNS,
		MergeRequestIID:          ts.MetaData.MRIID,
		TriggerSource:            source,
		VcsProvider:              "gitlab",
	})
	require.NoError(t, err)
	return tfc_trigger.NewTFCTrigger(appCfg, ts.MockGitClient, ts.MockApiClient, ts.MockStreamClient, opts)
}

// notAllowedConfig keeps the test suite's project (zapier/tfbuddy) off the
// run allow list.
func notAllowedConfig() config.Config {
	cfg := config.C
	cfg.RunRepoAllowList = []string{"zapier/other-repo"}
	cfg.RepoNotAllowedMessage = "TFBuddy won't run {repo}. Ask for help."
	return cfg
}

func expectNotice(ts *mocks.TestSuite) runstream.MergeRequestNotice {
	return runstream.MergeRequestNotice{
		VcsProvider:  "gitlab",
		Project:      ts.MetaData.ProjectNameNS,
		MergeRequest: ts.MetaData.MRIID,
		Kind:         runstream.NoticeRepoNotAllowed,
	}
}

// leaseFor is the lease the claim store hands out in these tests; a release
// must pass it back unchanged.
func leaseFor(ts *mocks.TestSuite) runstream.MergeRequestNoticeLease {
	return runstream.MergeRequestNoticeLease{Notice: expectNotice(ts), Revision: 42}
}

// A push to a merge request in a declined repository must leave a visible,
// non-blocking status for every workspace it changes, and the comment that
// explains why, only the first time.
func TestDeclineTFCEvents_MergeRequestEventSkipsWorkspacesAndCommentsOnce(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := declineSuite(t, ctrl)
	ts.MockGitClient.EXPECT().GetMergeRequestModifiedFiles(gomock.Any(), ts.MetaData.MRIID, ts.MetaData.ProjectNameNS).Return([]string{"main.tf"}, nil).Times(2)
	ts.MockGitClient.EXPECT().GetCommitJobStatuses(gomock.Any(), ts.MetaData.ProjectNameNS, declineSHA).Return(nil, nil).Times(2)
	var statuses []vcs.WorkspaceStatus
	ts.MockGitClient.EXPECT().SetWorkspaceStatus(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, s vcs.WorkspaceStatus) error {
		statuses = append(statuses, s)
		return nil
	}).Times(2)
	gomock.InOrder(
		ts.MockStreamClient.EXPECT().ClaimMergeRequestNotice(expectNotice(ts)).Return(leaseFor(ts), true, nil),
		ts.MockStreamClient.EXPECT().ClaimMergeRequestNotice(expectNotice(ts)).Return(runstream.MergeRequestNoticeLease{}, false, nil),
	)
	ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), ts.MetaData.MRIID, ts.MetaData.ProjectNameNS, "TFBuddy won't run zapier/tfbuddy. Ask for help.").Return(nil).Times(1)
	ts.MockStreamClient.EXPECT().ConfirmMergeRequestNotice(expectNotice(ts)).Return(nil).Times(1)

	trigger := declineTrigger(t, ts, notAllowedConfig(), tfc_trigger.MergeRequestEventTrigger)
	require.NoError(t, trigger.DeclineTFCEvents(context.Background()), "first push")
	require.NoError(t, trigger.DeclineTFCEvents(context.Background()), "second push")

	for _, s := range statuses {
		assert.Equal(t, mocks.TF_WORKSPACE_NAME, s.Workspace)
		assert.Equal(t, "plan", s.Action)
		assert.Equal(t, vcs.CommitStateSkipped, s.State, "a declined workspace must not be left pending")
		assert.Equal(t, declineStatus, s.Description)
	}
}

// A merge request event that changes no workspace would not have made TFBuddy
// do anything, so it must not get a comment either: otherwise every merge
// request in a declined repository would. A pending status left by an
// earlier `tfc plan -w` must still be marked skipped, or it blocks the merge.
func TestDeclineTFCEvents_MergeRequestEventWithoutTerraformChangesStaysQuiet(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := declineSuite(t, ctrl)
	ts.MockGitClient.EXPECT().GetMergeRequestModifiedFiles(gomock.Any(), ts.MetaData.MRIID, ts.MetaData.ProjectNameNS).Return([]string{"docs/README.md"}, nil)
	ts.MockGitClient.EXPECT().GetCommitJobStatuses(gomock.Any(), ts.MetaData.ProjectNameNS, declineSHA).Return([]vcs.CommitJobStatus{
		declineJobStatus{name: "TFC/apply/service-a", status: "pending"},
	}, nil)
	ts.MockGitClient.EXPECT().SetWorkspaceStatus(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, s vcs.WorkspaceStatus) error {
		assert.Equal(t, "service-a", s.Workspace)
		assert.Equal(t, "apply", s.Action)
		assert.Equal(t, vcs.CommitStateSkipped, s.State)
		return nil
	})

	trigger := declineTrigger(t, ts, notAllowedConfig(), tfc_trigger.MergeRequestEventTrigger)
	require.NoError(t, trigger.DeclineTFCEvents(context.Background()))
}

// A tfc command gets the comment even when the merge request changes no
// workspace, since someone asked TFBuddy to act, and it must not be read as
// a workspace change.
func TestDeclineTFCEvents_CommandCommentsWithoutDiscovery(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{}, t)
	ts.MockGitClient.EXPECT().GetCommitJobStatuses(gomock.Any(), ts.MetaData.ProjectNameNS, declineSHA).Return(nil, nil)
	ts.MockStreamClient.EXPECT().ClaimMergeRequestNotice(expectNotice(ts)).Return(leaseFor(ts), true, nil)
	ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), ts.MetaData.MRIID, ts.MetaData.ProjectNameNS, "TFBuddy won't run zapier/tfbuddy. Ask for help.").Return(nil)
	ts.MockStreamClient.EXPECT().ConfirmMergeRequestNotice(expectNotice(ts)).Return(nil)

	trigger := declineTrigger(t, ts, notAllowedConfig(), tfc_trigger.CommentTrigger)
	require.NoError(t, trigger.DeclineTFCEvents(context.Background()))
}

// A TFC/apply status left pending from before the repository was taken off
// the list would block the merge forever, since TFBuddy will never apply it.
func TestDeclineTFCEvents_MarksLeftoverPendingStatusesSkipped(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{}, t)
	ts.MockGitClient.EXPECT().GetCommitJobStatuses(gomock.Any(), ts.MetaData.ProjectNameNS, declineSHA).Return([]vcs.CommitJobStatus{
		declineJobStatus{name: "TFC/apply/service-a", status: "pending"},
		declineJobStatus{name: "TFC/plan/service-a", status: "success"},
		declineJobStatus{name: "TFC/plan/service-b", status: "running"},
		declineJobStatus{name: "build", status: "pending"},
		declineJobStatus{name: "TFC/malformed", status: "pending"},
	}, nil)
	ts.MockGitClient.EXPECT().SetWorkspaceStatus(gomock.Any(), vcs.WorkspaceStatus{
		Project:         ts.MetaData.ProjectNameNS,
		CommitSHA:       declineSHA,
		MergeRequestIID: ts.MetaData.MRIID,
		Workspace:       "service-a",
		Action:          "apply",
		State:           vcs.CommitStateSkipped,
		Description:     declineStatus,
	}).Return(nil)
	ts.MockStreamClient.EXPECT().ClaimMergeRequestNotice(gomock.Any()).Return(runstream.MergeRequestNoticeLease{}, false, nil)

	trigger := declineTrigger(t, ts, notAllowedConfig(), tfc_trigger.CommentTrigger)
	require.NoError(t, trigger.DeclineTFCEvents(context.Background()))
}

func TestDeclineTFCEvents_MarksLeftoverRunnerStatusSkipped(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{}, t)
	ts.MockGitClient.EXPECT().GetCommitJobStatuses(gomock.Any(), ts.MetaData.ProjectNameNS, declineSHA).Return([]vcs.CommitJobStatus{
		declineJobStatus{name: "TFR/apply/service-a", status: "pending"},
		declineJobStatus{name: "TFR/plan/service-a", status: "success"},
	}, nil)
	ts.MockGitClient.EXPECT().SetWorkspaceStatus(gomock.Any(), vcs.WorkspaceStatus{
		Project:         ts.MetaData.ProjectNameNS,
		CommitSHA:       declineSHA,
		MergeRequestIID: ts.MetaData.MRIID,
		Workspace:       "service-a",
		Action:          "apply",
		State:           vcs.CommitStateSkipped,
		Description:     declineStatus,
		StatusPrefix:    vcs.RunnerCommitStatusPrefix,
	}).Return(nil)
	ts.MockStreamClient.EXPECT().ClaimMergeRequestNotice(gomock.Any()).Return(runstream.MergeRequestNoticeLease{}, false, nil)

	trigger := declineTrigger(t, ts, notAllowedConfig(), tfc_trigger.CommentTrigger)
	require.NoError(t, trigger.DeclineTFCEvents(context.Background()))
}

// When the claim store can't be reached, a command still gets its answer,
// while a push does not risk a comment every time.
func TestDeclineTFCEvents_ClaimStoreUnavailable(t *testing.T) {
	for _, tt := range []struct {
		name        string
		source      tfc_trigger.TriggerSource
		wantComment bool
	}{
		{name: "tfc command still gets the comment", source: tfc_trigger.CommentTrigger, wantComment: true},
		{name: "merge request event does not comment", source: tfc_trigger.MergeRequestEventTrigger},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			ts := declineSuite(t, ctrl)
			ts.MockGitClient.EXPECT().GetMergeRequestModifiedFiles(gomock.Any(), gomock.Any(), gomock.Any()).Return([]string{"main.tf"}, nil).AnyTimes()
			ts.MockGitClient.EXPECT().SetWorkspaceStatus(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
			ts.MockGitClient.EXPECT().GetCommitJobStatuses(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil, nil)
			ts.MockStreamClient.EXPECT().ClaimMergeRequestNotice(gomock.Any()).Return(runstream.MergeRequestNoticeLease{}, false, errors.New("nats down"))
			if tt.wantComment {
				ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), ts.MetaData.MRIID, ts.MetaData.ProjectNameNS, gomock.Any()).Return(nil)
			}

			trigger := declineTrigger(t, ts, notAllowedConfig(), tt.source)
			require.NoError(t, trigger.DeclineTFCEvents(context.Background()))
		})
	}
}

// A notice that was posted but could not be confirmed is only logged: the
// comment is on the merge request, so the event must not be retried.
func TestDeclineTFCEvents_ConfirmFailureIsNotAnError(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{}, t)
	ts.MockGitClient.EXPECT().GetCommitJobStatuses(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil, nil)
	ts.MockStreamClient.EXPECT().ClaimMergeRequestNotice(expectNotice(ts)).Return(leaseFor(ts), true, nil)
	ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), ts.MetaData.MRIID, ts.MetaData.ProjectNameNS, gomock.Any()).Return(nil)
	ts.MockStreamClient.EXPECT().ConfirmMergeRequestNotice(expectNotice(ts)).Return(errors.New("nats down"))

	trigger := declineTrigger(t, ts, notAllowedConfig(), tfc_trigger.CommentTrigger)
	require.NoError(t, trigger.DeclineTFCEvents(context.Background()))
}

// A comment that could not be posted gives its claim back, so the next event
// posts it, and the error is returned so the event is retried.
func TestDeclineTFCEvents_ReleasesClaimWhenCommentFails(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{}, t)
	ts.MockGitClient.EXPECT().GetCommitJobStatuses(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil, nil)
	ts.MockStreamClient.EXPECT().ClaimMergeRequestNotice(expectNotice(ts)).Return(leaseFor(ts), true, nil)
	ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), ts.MetaData.MRIID, ts.MetaData.ProjectNameNS, gomock.Any()).Return(errors.New("gitlab 502"))
	ts.MockStreamClient.EXPECT().ReleaseMergeRequestNotice(leaseFor(ts)).Return(nil)

	trigger := declineTrigger(t, ts, notAllowedConfig(), tfc_trigger.CommentTrigger)
	require.Error(t, trigger.DeclineTFCEvents(context.Background()))
}

// TriggerTFCEvents itself refuses a declined repository, so no caller can
// create a run for one: it never clones the repository or calls Terraform
// Cloud (neither has an expectation here).
func TestTriggerTFCEvents_DeclinesRepositoryNotOnRunAllowList(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := declineSuite(t, ctrl)
	ts.MockGitClient.EXPECT().GetMergeRequestModifiedFiles(gomock.Any(), ts.MetaData.MRIID, ts.MetaData.ProjectNameNS).Return([]string{"main.tf"}, nil)
	ts.MockGitClient.EXPECT().SetWorkspaceStatus(gomock.Any(), gomock.Any()).Return(nil)
	ts.MockGitClient.EXPECT().GetCommitJobStatuses(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil, nil)
	ts.MockStreamClient.EXPECT().ClaimMergeRequestNotice(gomock.Any()).Return(leaseFor(ts), true, nil)
	ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), ts.MetaData.MRIID, ts.MetaData.ProjectNameNS, gomock.Any()).Return(nil)
	ts.MockStreamClient.EXPECT().ConfirmMergeRequestNotice(gomock.Any()).Return(nil)

	trigger := declineTrigger(t, ts, notAllowedConfig(), tfc_trigger.MergeRequestEventTrigger)
	result, err := trigger.TriggerTFCEvents(context.Background())
	require.NoError(t, err)
	assert.Empty(t, result.Executed)
	assert.Empty(t, result.Errored)
}

func TestRepoNotAllowedMessage(t *testing.T) {
	tests := []struct {
		name    string
		message string
		want    string
	}{
		{
			name: "default names the repository",
			want: ":no_entry: TFBuddy won't plan or apply group/legacy, because this repository is not on its list of repositories to run Terraform for. Ask the team that runs TFBuddy for help.",
		},
		{
			name:    "blank falls back to the default",
			message: "   ",
			want:    ":no_entry: TFBuddy won't plan or apply group/legacy, because this repository is not on its list of repositories to run Terraform for. Ask the team that runs TFBuddy for help.",
		},
		{
			name:    "custom message replaces every placeholder",
			message: "**{repo}** is legacy.\n\nMove {repo} to the [supported repositories](https://example.com).",
			want:    "**group/legacy** is legacy.\n\nMove group/legacy to the [supported repositories](https://example.com).",
		},
		{
			name:    "custom message without a placeholder is posted as is",
			message: "Not supported here.",
			want:    "Not supported here.",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.Config{RepoNotAllowedMessage: tt.message}
			assert.Equal(t, tt.want, tfc_trigger.RepoNotAllowedMessage(cfg, "group/legacy"))
		})
	}
}
