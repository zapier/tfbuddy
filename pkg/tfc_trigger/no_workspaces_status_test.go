package tfc_trigger_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/hashicorp/go-tfe"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/zapier/tfbuddy/internal/config"
	"github.com/zapier/tfbuddy/pkg/mocks"
	"github.com/zapier/tfbuddy/pkg/runner"
	"github.com/zapier/tfbuddy/pkg/runstream"
	"github.com/zapier/tfbuddy/pkg/tfc_trigger"
)

const noWorkspacesSHA = "abcd12233"

// deletedServiceSuite is a merge request that only deletes a service: its
// files match a discover rule, but the directories are gone on the source
// branch, so discovery finds no workspace. Expectations added before the
// returned suite's InitTestSuite take precedence over its defaults.
func deletedServiceSuite(t *testing.T) *mocks.TestSuite {
	t.Helper()
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: discoverProjectConfig()}, t)
	ts.MockGitClient.EXPECT().GetMergeRequestModifiedFiles(gomock.Any(), ts.MetaData.MRIID, ts.MetaData.ProjectNameNS).
		Return([]string{"services/gone/staging/main-us-west-2/main.tf", "services/gone/staging/services.json"}, nil).AnyTimes()
	// Nothing to plan, so nothing is cloned.
	ts.MockGitClient.EXPECT().CloneMergeRequest(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
	return ts
}

func noWorkspacesTrigger(ts *mocks.TestSuite, source tfc_trigger.TriggerSource, action tfc_trigger.TriggerAction) tfc_trigger.Trigger {
	tCfg, _ := tfc_trigger.NewTFCTriggerConfig(&tfc_trigger.TFCTriggerOptions{
		Action:                   action,
		Branch:                   ts.MetaData.SourceBranch,
		CommitSHA:                noWorkspacesSHA,
		ProjectNameWithNamespace: ts.MetaData.ProjectNameNS,
		MergeRequestIID:          ts.MetaData.MRIID,
		TriggerSource:            source,
	})
	return tfc_trigger.NewTFCTrigger(config.C, ts.MockGitClient, ts.MockApiClient, ts.MockStreamClient, tCfg)
}

// headIs has the merge request's head read as before, when it is fetched for
// discovery, and as after on every later read.
func headIs(ts *mocks.TestSuite, before, after string) {
	gomock.InOrder(
		ts.MockGitMR.EXPECT().GetHeadSHA().Return(before).Times(1),
		ts.MockGitMR.EXPECT().GetHeadSHA().Return(after).AnyTimes(),
	)
}

// stateIs has the merge request's state read as before, when it is fetched
// for discovery, and as after on every later read.
func stateIs(ts *mocks.TestSuite, before, after string) {
	gomock.InOrder(
		ts.MockGitMR.EXPECT().GetState().Return(before).Times(1),
		ts.MockGitMR.EXPECT().GetState().Return(after).AnyTimes(),
	)
}

func listNoDirectories(ts *mocks.TestSuite) {
	ts.MockGitClient.EXPECT().ListRepoDirectories(gomock.Any(), ts.MetaData.ProjectNameNS, gomock.Any(), ts.MetaData.SourceBranch).
		Return(nil, nil).AnyTimes()
}

// A push that changes no workspace gets one success status, so a CI job that
// waits for a TFBuddy status does not fail it as a missed webhook.
func TestTriggerTFCEvents_NoWorkspacesPostsStatus(t *testing.T) {
	for name, skip := range map[string]bool{"plan": false, "skip-auto-plan label": true} {
		t.Run(name, func(t *testing.T) {
			ts := deletedServiceSuite(t)
			listNoDirectories(ts)
			stateIs(ts, "opened", "opened")
			headIs(ts, noWorkspacesSHA, noWorkspacesSHA)
			ts.MockGitClient.EXPECT().SetNoWorkspacesStatus(gomock.Any(), ts.MetaData.ProjectNameNS, noWorkspacesSHA, ts.MetaData.MRIID).Return(nil).Times(1)
			ts.InitTestSuite()

			trigger := noWorkspacesTrigger(ts, tfc_trigger.MergeRequestEventTrigger, tfc_trigger.PlanAction)
			var result *tfc_trigger.TriggeredTFCWorkspaces
			var err error
			if skip {
				result, err = trigger.SkipTFCEvents(context.Background(), skipPlanTestReason)
			} else {
				result, err = trigger.TriggerTFCEvents(context.Background())
			}
			require.NoError(t, err)
			assert.Empty(t, result.Executed)
			assert.Empty(t, result.Errored)
		})
	}
}

// A failed status write is logged: the event itself was handled.
func TestTriggerTFCEvents_NoWorkspacesStatusFailureIsNotAnError(t *testing.T) {
	ts := deletedServiceSuite(t)
	listNoDirectories(ts)
	stateIs(ts, "opened", "opened")
	headIs(ts, noWorkspacesSHA, noWorkspacesSHA)
	ts.MockGitClient.EXPECT().SetNoWorkspacesStatus(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		Return(errors.New("the commit has no CI pipeline"))
	ts.InitTestSuite()

	_, err := noWorkspacesTrigger(ts, tfc_trigger.MergeRequestEventTrigger, tfc_trigger.PlanAction).TriggerTFCEvents(context.Background())
	require.NoError(t, err)
}

// A merge request that is closed or merged is not waiting on anything.
func TestTriggerTFCEvents_NoWorkspacesStatusOnlyForOpenMergeRequests(t *testing.T) {
	for _, state := range []string{"closed", "merged", "locked"} {
		t.Run(state, func(t *testing.T) {
			ts := deletedServiceSuite(t)
			listNoDirectories(ts)
			ts.MockGitMR.EXPECT().GetState().Return(state)
			ts.MockGitClient.EXPECT().SetNoWorkspacesStatus(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
			ts.InitTestSuite()

			_, err := noWorkspacesTrigger(ts, tfc_trigger.MergeRequestEventTrigger, tfc_trigger.PlanAction).TriggerTFCEvents(context.Background())
			require.NoError(t, err)
		})
	}
}

// Closing, merging or locking the merge request during discovery leaves its
// head where it was, so the fresh read must also show it still open.
func TestTriggerTFCEvents_NoWorkspacesStatusOnlyIfStillOpen(t *testing.T) {
	for _, after := range []string{"opened", "closed", "merged", "locked"} {
		for kind, skip := range map[string]bool{"plan": false, "skip-auto-plan label": true} {
			t.Run(after+"/"+kind, func(t *testing.T) {
				ts := deletedServiceSuite(t)
				listNoDirectories(ts)
				stateIs(ts, "opened", after)
				headIs(ts, noWorkspacesSHA, noWorkspacesSHA)
				posts := 0
				if after == "opened" {
					posts = 1
				}
				ts.MockGitClient.EXPECT().SetNoWorkspacesStatus(gomock.Any(), ts.MetaData.ProjectNameNS, noWorkspacesSHA, ts.MetaData.MRIID).
					Return(nil).Times(posts)
				ts.InitTestSuite()

				trigger := noWorkspacesTrigger(ts, tfc_trigger.MergeRequestEventTrigger, tfc_trigger.PlanAction)
				var err error
				if skip {
					_, err = trigger.SkipTFCEvents(context.Background(), skipPlanTestReason)
				} else {
					_, err = trigger.TriggerTFCEvents(context.Background())
				}
				require.NoError(t, err)
			})
		}
	}
}

// Discovery reads the merge request's current diff and source branch. When a
// later push moved the head, discovery read that push, not this commit, so
// this commit gets no status and a missed plan still fails the CI job.
func TestTriggerTFCEvents_NoStatusWhenTheHeadMoved(t *testing.T) {
	const newer = "ffff99999"
	for name, head := range map[string]struct{ before, after string }{
		"before discovery":           {before: newer, after: newer},
		"before discovery, and back": {before: newer, after: noWorkspacesSHA},
		"during discovery":           {before: noWorkspacesSHA, after: newer},
		"unknown":                    {before: "", after: ""},
	} {
		for kind, skip := range map[string]bool{"plan": false, "skip-auto-plan label": true} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				ts := deletedServiceSuite(t)
				listNoDirectories(ts)
				ts.MockGitMR.EXPECT().GetState().Return("opened").AnyTimes()
				headIs(ts, head.before, head.after)
				ts.MockGitClient.EXPECT().SetNoWorkspacesStatus(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
				ts.InitTestSuite()

				trigger := noWorkspacesTrigger(ts, tfc_trigger.MergeRequestEventTrigger, tfc_trigger.PlanAction)
				var result *tfc_trigger.TriggeredTFCWorkspaces
				var err error
				if skip {
					result, err = trigger.SkipTFCEvents(context.Background(), skipPlanTestReason)
				} else {
					result, err = trigger.TriggerTFCEvents(context.Background())
				}
				require.NoError(t, err)
				assert.Empty(t, result.Executed)
			})
		}
	}
}

// If the merge request can't be read again after discovery, whether the head
// moved is unknown, so nothing is posted.
func TestTriggerTFCEvents_NoStatusWhenTheHeadCannotBeReadAgain(t *testing.T) {
	ts := deletedServiceSuite(t)
	listNoDirectories(ts)
	ts.MockGitMR.EXPECT().GetState().Return("opened")
	headIs(ts, noWorkspacesSHA, noWorkspacesSHA)
	gomock.InOrder(
		ts.MockGitClient.EXPECT().GetMergeRequest(gomock.Any(), ts.MetaData.MRIID, ts.MetaData.ProjectNameNS).Return(ts.MockGitMR, nil).Times(1),
		ts.MockGitClient.EXPECT().GetMergeRequest(gomock.Any(), ts.MetaData.MRIID, ts.MetaData.ProjectNameNS).Return(nil, errors.New("502 Bad Gateway")).Times(1),
	)
	ts.MockGitClient.EXPECT().SetNoWorkspacesStatus(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
	ts.InitTestSuite()

	_, err := noWorkspacesTrigger(ts, tfc_trigger.MergeRequestEventTrigger, tfc_trigger.PlanAction).TriggerTFCEvents(context.Background())
	require.NoError(t, err)
}

// No workspace found because discovery failed is not "nothing to plan".
func TestTriggerTFCEvents_NoStatusWhenDiscoveryFails(t *testing.T) {
	for name, skip := range map[string]bool{"plan": false, "skip-auto-plan label": true} {
		t.Run(name, func(t *testing.T) {
			ts := deletedServiceSuite(t)
			ts.MockGitClient.EXPECT().ListRepoDirectories(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
				Return(nil, errors.New("502 Bad Gateway")).AnyTimes()
			ts.MockGitClient.EXPECT().SetNoWorkspacesStatus(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
			ts.InitTestSuite()

			trigger := noWorkspacesTrigger(ts, tfc_trigger.MergeRequestEventTrigger, tfc_trigger.PlanAction)
			var err error
			if skip {
				_, err = trigger.SkipTFCEvents(context.Background(), skipPlanTestReason)
			} else {
				_, err = trigger.TriggerTFCEvents(context.Background())
			}
			require.ErrorContains(t, err, "502 Bad Gateway")
		})
	}
}

// Discovery returns no workspace, and no error, for an automatic event in a
// project whose .tfbuddy.yaml is missing or can't be parsed. Neither is
// "nothing to plan".
func TestTriggerTFCEvents_NoStatusWithoutAReadableProjectConfig(t *testing.T) {
	for name, file := range map[string]struct {
		body []byte
		err  error
	}{
		"missing":     {err: errors.New("404 File Not Found")},
		"unparseable": {body: []byte("workspaces: [")},
	} {
		t.Run(name, func(t *testing.T) {
			ts := deletedServiceSuite(t)
			ts.MockGitClient.EXPECT().GetRepoFile(gomock.Any(), ts.MetaData.ProjectNameNS, ".tfbuddy.yaml", gomock.Any()).
				Return(file.body, file.err).AnyTimes()
			ts.MockGitClient.EXPECT().SetNoWorkspacesStatus(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
			ts.InitTestSuite()

			result, err := noWorkspacesTrigger(ts, tfc_trigger.MergeRequestEventTrigger, tfc_trigger.PlanAction).TriggerTFCEvents(context.Background())
			require.NoError(t, err)
			assert.Empty(t, result.Executed)
		})
	}
}

// `tfc plan` with nothing to plan keeps its reply, and only push events get
// the status.
func TestTriggerTFCEvents_NoStatusForCommands(t *testing.T) {
	ts := deletedServiceSuite(t)
	listNoDirectories(ts)
	ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), ts.MetaData.MRIID, ts.MetaData.ProjectNameNS, tfc_trigger.ErrNoChangesDetected.Error()).Return(nil)
	ts.MockGitClient.EXPECT().SetNoWorkspacesStatus(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
	ts.InitTestSuite()

	trigger := noWorkspacesTrigger(ts, tfc_trigger.CommentTrigger, tfc_trigger.PlanAction)
	_, err := trigger.TriggerTFCEvents(context.Background())
	require.NoError(t, err)
	_, err = trigger.SkipTFCEvents(context.Background(), skipPlanTestReason)
	require.NoError(t, err)
}

// A push that changes a workspace is planned as before and gets no
// no-workspaces status.
func TestTriggerTFCEvents_NoStatusWhenWorkspacesAreFound(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: &tfc_trigger.ProjectConfig{
		Workspaces: []*tfc_trigger.TFCWorkspace{{Name: "service-tfbuddy", Organization: "zapier-test", Mode: "apply-before-merge"}},
	}}, t)
	ts.MockGitClient.EXPECT().SetNoWorkspacesStatus(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
	ts.MockGitClient.EXPECT().CreateMergeRequestDiscussion(gomock.Any(), ts.MetaData.MRIID, ts.MetaData.ProjectNameNS,
		"Starting TFC plan for Workspace: `zapier-test/service-tfbuddy`.\n<!-- tfbuddy:ws=service-tfbuddy:action=plan -->").Return(ts.MockGitDisc, nil)
	ts.MockApiClient.EXPECT().CreateRunFromSource(gomock.Any(), gomock.Any()).Return(&tfe.Run{
		ID:                   "101",
		Workspace:            &tfe.Workspace{Name: "service-tfbuddy", Organization: &tfe.Organization{Name: "zapier-test"}},
		ConfigurationVersion: &tfe.ConfigurationVersion{Speculative: true},
	}, nil)
	polling := mocks.NewMockRunPollingTask(ctrl)
	polling.EXPECT().Schedule(gomock.Any())
	ts.MockStreamClient.EXPECT().NewTFRunPollingTask(gomock.Any(), gomock.Any()).Return(polling)
	ts.InitTestSuite()

	result, err := noWorkspacesTrigger(ts, tfc_trigger.MergeRequestEventTrigger, tfc_trigger.PlanAction).TriggerTFCEvents(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{"service-tfbuddy"}, result.Executed)
}

// A refused runner plan is not "nothing to plan": refusals need a workspace,
// and the refused workspace keeps its failed TFR/ status. Both refusals come
// from the same check: the code owner gate on runner files, and the approval
// guard of TFBUDDY_RUNNER_GUARDED_REPOS.
func TestTriggerTFCEvents_NoStatusWhenRunnerPlansAreRefused(t *testing.T) {
	for name, refusal := range map[string]error{
		"runner files not approved by code owners": runnerFilesRefusal(),
		"guarded repo, merge request not approved": refused{fmt.Errorf("merge request !101 is %w at 01234567", runner.ErrNotApproved)},
	} {
		t.Run(name, func(t *testing.T) {
			rt := newRunnerTest(t)
			rt.noTFC()
			rt.fake.filesErr = refusal
			rt.suite.MockStreamClient.EXPECT().ClaimMergeRequestNotice(gomock.Any()).Return(runstream.MergeRequestNoticeLease{}, true, nil)
			rt.suite.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)
			rt.suite.MockStreamClient.EXPECT().ConfirmMergeRequestNotice(gomock.Any()).Return(nil)
			rt.suite.MockGitClient.EXPECT().SetNoWorkspacesStatus(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

			result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.MergeRequestEventTrigger}).
				TriggerTFCEvents(context.Background())
			require.NoError(t, err)
			require.Len(t, result.Errored, 1)
			tfr, _ := rt.runnerStatuses()
			require.Len(t, tfr, 1)
		})
	}
}
