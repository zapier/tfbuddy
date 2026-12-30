package tfc_trigger_test

import (
	"context"
	"errors"
	"testing"
	"time"

	natstest "github.com/nats-io/nats-server/v2/test"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/zapier/tfbuddy/pkg/mocks"
	"github.com/zapier/tfbuddy/pkg/runner"
	"github.com/zapier/tfbuddy/pkg/runstream"
	"github.com/zapier/tfbuddy/pkg/tfc_trigger"
	"github.com/zapier/tfbuddy/pkg/utils"
	"github.com/zapier/tfbuddy/pkg/vcs"
)

// Workers share only the real JetStream bucket. GitLab and runner pipelines
// stay local to each trigger; the embedded server has no listening socket.
func reservationStores(t *testing.T) (runner.LockStore, runner.LockStore) {
	t.Helper()
	opts := natstest.DefaultTestOptions
	opts.DontListen, opts.JetStream, opts.StoreDir = true, true, t.TempDir()
	srv := natstest.RunServer(&opts)
	t.Cleanup(srv.Shutdown)
	connect := func() runner.LockStore {
		nc, err := nats.Connect("", nats.InProcessServer(srv))
		require.NoError(t, err)
		t.Cleanup(nc.Close)
		js, err := nc.JetStream()
		require.NoError(t, err)
		locks, err := runner.NewNATSLockStore(js)
		require.NoError(t, err)
		return locks
	}
	return connect(), connect()
}

type reservationRunner struct {
	*fakeRunner
	store runner.LockStore
}

func (r reservationRunner) Locks() runner.LockStore { return r.store }

func reservationTrigger(t *testing.T, store runner.LockStore, opts tfc_trigger.TFCTriggerOptions, setup func(*gomock.Controller, *mocks.TestSuite)) tfc_trigger.Trigger {
	t.Helper()
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
	ts.MockGitRepo.EXPECT().GetLocalDirectory().Return(t.TempDir()).AnyTimes()
	if opts.AutoModeApproval {
		ts.MockStreamClient.EXPECT().GetClassPlans(headClassPlanRef(ts)).Return(classPlans(ts, false), nil)
	}
	setup(ctrl, ts)
	expectMR(ctrl, ts, "tags-bot", autoModeTargetConfig, []string{autoModeTagsFile}, tagsBotCommits)
	ts.InitTestSuite()
	return tfc_trigger.NewTFCTrigger(autoModeAppConfig(), ts.MockGitClient, reservationRunner{runnerFor(ts), store}, ts.MockStreamClient, triggerOpts(ts, opts))
}

func approvalOptions(id string) tfc_trigger.TFCTriggerOptions {
	return tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.ApplyAction, TriggerSource: tfc_trigger.MergeRequestEventTrigger, DeliveryID: id, AutoModeApproval: true}
}

func applyOptions(note int64) tfc_trigger.TFCTriggerOptions {
	return tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.ApplyAction, TriggerSource: tfc_trigger.CommentTrigger, AutoMergeSequence: note}
}

func expectContention(t *testing.T, locks runner.LockStore, opts tfc_trigger.TFCTriggerOptions, reason string) {
	t.Helper()
	before, rev, err := locks.Get(mocks.TF_ORGANIZATION_NAME, mocks.TF_WORKSPACE_NAME)
	require.NoError(t, err)
	require.NotNil(t, before)
	var contender *mocks.TestSuite
	trigger := reservationTrigger(t, locks, opts, func(_ *gomock.Controller, ts *mocks.TestSuite) {
		contender = ts
		ts.MockGitClient.EXPECT().SetWorkspaceStatus(gomock.Any(), gomock.Any()).Times(0)
		ts.MockStreamClient.EXPECT().MarkAutoModeManual(gomock.Any(), gomock.Any()).Times(0)
	})
	_, err = trigger.TriggerTFCEvents(t.Context())
	require.Empty(t, started(contender))
	require.ErrorIs(t, err, utils.ErrPermanent)
	require.ErrorContains(t, err, reason)
	after, newRev, err := locks.Get(mocks.TF_ORGANIZATION_NAME, mocks.TF_WORKSPACE_NAME)
	require.NoError(t, err)
	require.Equal(t, before, after)
	require.Equal(t, rev, newRev, "the competing trigger must not even rewrite ownership")
}

func TestAutoModeMergeCannotAdoptAnApplyBeforeItsFirstStatus(t *testing.T) {
	first, second := reservationStores(t)
	apply := reservationTrigger(t, first, applyOptions(1), func(ctrl *gomock.Controller, ts *mocks.TestSuite) {
		captureRunnerRun(ctrl, ts, runner.ActionApply)
		// The pipeline exists but its first status has not arrived yet.
		ts.MockStreamClient.EXPECT().RegisterAutoMergeRun(gomock.Any()).DoAndReturn(func(runstream.AutoMergeRef) error {
			expectContention(t, second, approvalOptions("approval"), "an apply of this MR")
			return nil
		})
	})
	result, err := apply.TriggerTFCEvents(t.Context())
	require.NoError(t, err)
	require.Len(t, result.Executed, 1)

	// Ordinary apply retries may still reuse the apply lock.
	retry := reservationTrigger(t, second, applyOptions(2), func(ctrl *gomock.Controller, ts *mocks.TestSuite) {
		captureRunnerRun(ctrl, ts, runner.ActionApply)
	})
	result, err = retry.TriggerTFCEvents(t.Context())
	require.NoError(t, err)
	require.Len(t, result.Executed, 1)
}

type interceptedCreate struct {
	runner.LockStore
	create func(string, string, runner.Lock) (bool, error)
}

func (s interceptedCreate) Create(org, workspace string, lock runner.Lock) (bool, error) {
	return s.create(org, workspace, lock)
}

func TestMergeRollsBackReservationWhenCreateReplyWasLost(t *testing.T) {
	first, second := reservationStores(t)
	store := interceptedCreate{first, func(org, ws string, lock runner.Lock) (bool, error) {
		created, err := first.Create(org, ws, lock)
		require.NoError(t, err)
		require.True(t, created)
		return false, errors.New("lost Create reply")
	}}
	merge := reservationTrigger(t, store, approvalOptions("approval"), func(_ *gomock.Controller, ts *mocks.TestSuite) {
		noApplyStatus(t, ts)
	})
	_, err := merge.TriggerTFCEvents(t.Context())
	require.ErrorContains(t, err, "lost Create reply")
	held, _, err := second.Get(mocks.TF_ORGANIZATION_NAME, mocks.TF_WORKSPACE_NAME)
	require.NoError(t, err)
	require.Nil(t, held)
}

// Force another worker to reserve between Get and Create. The apply must
// re-read after losing Create, not adopt the new reservation on its retry.
func TestRunnerApplyLosesCreateToOlderHeadMerge(t *testing.T) {
	first, second := reservationStores(t)
	var project string
	interleaved := interceptedCreate{first, func(org, ws string, lock runner.Lock) (bool, error) {
		created, err := second.Create(mocks.TF_ORGANIZATION_NAME, mocks.TF_WORKSPACE_NAME, runner.Lock{
			Holder: runner.MergeHolder(project, 101), Project: project, MergeRequestIID: 101, CommitSHA: amOldSHA, Attempt: "previous-head",
		})
		require.NoError(t, err)
		require.True(t, created)
		return first.Create(org, ws, lock)
	}}
	apply := reservationTrigger(t, interleaved, applyOptions(1), func(_ *gomock.Controller, ts *mocks.TestSuite) {
		project = ts.MetaData.ProjectNameNS
		ts.MockGitClient.EXPECT().SetWorkspaceStatus(gomock.Any(), gomock.Any()).Times(0)
	})
	_, err := apply.TriggerTFCEvents(t.Context())
	require.ErrorContains(t, err, "merge reservation")
	held, _, err := second.Get(mocks.TF_ORGANIZATION_NAME, mocks.TF_WORKSPACE_NAME)
	require.NoError(t, err)
	require.NotNil(t, held)
	require.Equal(t, "previous-head", held.Attempt)
}

func TestAutoModeMergeReservationThroughGitLabOutcome(t *testing.T) {
	for _, tc := range []struct {
		name     string
		reply    error
		terminal string
	}{
		{"auto-merge scheduled", nil, "merged"},
		{"response lost", errors.New("connection reset"), "closed"},
		{"explicit refusal", utils.CreatePermanentError(errors.New("405 Method Not Allowed")), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, second := reservationStores(t)
			inStatus, statusDone := make(chan struct{}), make(chan struct{})
			inMerge, respond := make(chan struct{}), make(chan struct{})
			winner := reservationTrigger(t, first, approvalOptions("approval-1"), func(_ *gomock.Controller, ts *mocks.TestSuite) {
				ts.MockGitClient.EXPECT().SetWorkspaceStatus(gomock.Any(), gomock.Cond(func(s vcs.WorkspaceStatus) bool {
					return s.State == vcs.CommitStateSkipped && s.Action == runner.ActionApply
				})).DoAndReturn(func(context.Context, vcs.WorkspaceStatus) error {
					close(inStatus)
					<-statusDone
					return nil
				})
				ts.MockGitClient.EXPECT().MergeMRAtSHA(gomock.Any(), ts.MetaData.MRIID, ts.MetaData.ProjectNameNS, amSHA).
					DoAndReturn(func(context.Context, int, string, string) error {
						close(inMerge) // past the final lock check
						<-respond
						return tc.reply
					})
				if tc.reply == nil {
					ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)
				}
			})
			finished := make(chan error, 1)
			go func() {
				defer close(finished)
				_, err := winner.TriggerTFCEvents(t.Context())
				finished <- err
			}()
			compete := func(entered, release chan struct{}, opts tfc_trigger.TFCTriggerOptions) {
				t.Helper()
				defer close(release)
				select {
				case <-entered:
				case err := <-finished:
					t.Fatalf("merge returned before GitLab: %v", err)
				case <-time.After(5 * time.Second):
					t.Fatal("did not reach GitLab merge")
				}
				expectContention(t, second, opts, "merge reservation")
			}
			compete(inStatus, statusDone, approvalOptions("approval-2"))
			compete(inMerge, respond, applyOptions(1))
			err := <-finished
			if tc.reply == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, utils.ErrPermanent)
			}
			if tc.terminal != "" {
				// Auto-merge may now run asynchronously. Even a delayed cleanup
				// event must not free the reservation while the MR is open.
				for _, state := range []string{"opened", tc.terminal} {
					cleanup := reservationTrigger(t, second, tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.PlanAction}, func(_ *gomock.Controller, ts *mocks.TestSuite) {
						ts.MockGitMR.EXPECT().GetState().Return(state).AnyTimes()
						if state == "merged" {
							ts.MockStreamClient.EXPECT().DeleteAutoModeMRState(gomock.Any()).Return(nil)
						}
						if state != "opened" {
							ts.MockGitClient.EXPECT().CreateMergeRequestDiscussion(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(ts.MockGitDisc, nil)
						}
					})
					require.NoError(t, cleanup.TriggerCleanupEvent(t.Context()))
					if state == "opened" {
						expectContention(t, second, applyOptions(2), "merge reservation")
					}
				}
			}
			held, _, err := first.Get(mocks.TF_ORGANIZATION_NAME, mocks.TF_WORKSPACE_NAME)
			require.NoError(t, err)
			require.Nil(t, held, "only definitive refusal or terminal MR cleanup releases the reservation")
		})
	}
}
