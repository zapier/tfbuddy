package tfc_trigger_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/go-tfe"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/zapier/tfbuddy/internal/config"
	"github.com/zapier/tfbuddy/pkg/mocks"
	"github.com/zapier/tfbuddy/pkg/runner"
	"github.com/zapier/tfbuddy/pkg/runstream"
	"github.com/zapier/tfbuddy/pkg/tfc_trigger"
	"github.com/zapier/tfbuddy/pkg/vcs"
)

const (
	runnerSHA   = "0123456789abcdef0123456789abcdef01234567"
	runnerDir   = "services/example/staging/us-east-1"
	runnerRunID = "tfr-123-456"
)

type fakeRunner struct {
	*mocks.MockApiClient
	listed    bool
	settings  *runner.Settings // when set, decides instead of listed
	detection runner.Detection
	detectErr error
	startErr  error
	applyErr  error
	filesErr  error
	locks     *memLocks

	mu          sync.Mutex
	detected    []string
	started     []runner.PipelineRequest
	filesChecks []string
}

func (f *fakeRunner) CheckRunnerFiles(_ context.Context, project string, iid int, sha string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.filesChecks = append(f.filesChecks, fmt.Sprintf("%s!%d@%s", project, iid, sha))
	return f.filesErr
}

func (f *fakeRunner) IsRunnerWorkspace(org, name string) bool {
	if f.settings != nil {
		return f.settings.IsRunnerWorkspace(org, name)
	}
	return f.listed
}

func (f *fakeRunner) DetectBackend(_ context.Context, project, dir, sha string) (runner.Detection, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.detected = append(f.detected, project+" "+dir+" "+sha)
	return f.detection, f.detectErr
}

func (f *fakeRunner) CanApply() error { return f.applyErr }

func (f *fakeRunner) StartPipeline(_ context.Context, req runner.PipelineRequest) (*tfe.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started = append(f.started, req)
	if err := req.Validate(); err != nil {
		return nil, err
	}
	if f.startErr != nil {
		return nil, f.startErr
	}
	return &tfe.Run{
		ID:                   runnerRunID,
		Status:               tfe.RunPlanQueued,
		Workspace:            &tfe.Workspace{Name: req.Workspace, Organization: &tfe.Organization{Name: req.Organization}},
		ConfigurationVersion: &tfe.ConfigurationVersion{Speculative: req.Action == runner.ActionPlan},
	}, nil
}

func (f *fakeRunner) Locks() runner.LockStore { return f.locks }

var _ runner.Backend = (*fakeRunner)(nil)

type memLocks struct {
	mu    sync.Mutex
	locks map[string]runner.Lock
	revs  map[string]uint64
	next  uint64
	err   error
}

func newMemLocks() *memLocks {
	return &memLocks{locks: map[string]runner.Lock{}, revs: map[string]uint64{}}
}

func (m *memLocks) Get(org, ws string) (*runner.Lock, uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return nil, 0, m.err
	}
	l, ok := m.locks[org+"/"+ws]
	if !ok {
		return nil, 0, nil
	}
	return &l, m.revs[org+"/"+ws], nil
}

func (m *memLocks) Create(org, ws string, l runner.Lock) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.locks[org+"/"+ws]; ok {
		return false, nil
	}
	m.next++
	m.locks[org+"/"+ws] = l
	m.revs[org+"/"+ws] = m.next
	return true, nil
}

func (m *memLocks) Delete(org, ws string, rev uint64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.revs[org+"/"+ws] != rev {
		return errors.New("wrong last sequence")
	}
	delete(m.locks, org+"/"+ws)
	delete(m.revs, org+"/"+ws)
	return nil
}

func (m *memLocks) holder(org, ws string) string {
	l, _, _ := m.Get(org, ws)
	if l == nil {
		return ""
	}
	return l.Holder
}

type runnerTest struct {
	t        *testing.T
	ctrl     *gomock.Controller
	suite    *mocks.TestSuite
	fake     *fakeRunner
	statuses []vcs.WorkspaceStatus
	mu       sync.Mutex
}

func newRunnerTest(t *testing.T) *runnerTest {
	return newRunnerTestWorkspaces(t, "service-tfbuddy")
}

// runnerModeOn turns runner mode on for one test. It is the setting the server
// reads, not the router it wires either way.
func runnerModeOn(t *testing.T) {
	t.Helper()
	viper.Reset()
	config.Init()
	viper.Set(config.KeyRunnerEnabled, true)
	config.Reload()
	t.Cleanup(func() { viper.Reset(); config.Init(); config.Reload() })
}

// runnerModeOff is the same for a TFBuddy with no runner, whose client is still
// a router.
func runnerModeOff(t *testing.T) {
	t.Helper()
	viper.Reset()
	config.Init()
	config.Reload()
	t.Cleanup(func() { viper.Reset(); config.Init(); config.Reload() })
}

// newRunnerTestWorkspaces configures one changed workspace per name; the
// first is in runnerDir.
func newRunnerTestWorkspaces(t *testing.T, names ...string) *runnerTest {
	runnerModeOn(t)
	ws := &tfc_trigger.ProjectConfig{}
	var modified []string
	for i, name := range names {
		dir := runnerDir
		if i > 0 {
			dir = fmt.Sprintf("%s-%d", runnerDir, i)
		}
		modified = append(modified, dir+"/main.tf")
		ws.Workspaces = append(ws.Workspaces, &tfc_trigger.TFCWorkspace{
			Name:         name,
			Organization: "zapier-test",
			Mode:         "apply-before-merge",
			Dir:          dir,
			AutoMerge:    true,
		})
	}
	ctrl := gomock.NewController(t)
	suite := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: ws}, t)
	rt := &runnerTest{
		t:     t,
		ctrl:  ctrl,
		suite: suite,
		fake: &fakeRunner{
			MockApiClient: suite.MockApiClient,
			listed:        true,
			detection:     runner.Detection{Backend: runner.BackendS3, File: "terraform.tf"},
			locks:         newMemLocks(),
		},
	}
	suite.MockGitClient.EXPECT().GetMergeRequestModifiedFiles(gomock.Any(), suite.MetaData.MRIID, suite.MetaData.ProjectNameNS).
		Return(modified, nil).AnyTimes()
	suite.MockGitClient.EXPECT().SetWorkspaceStatus(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, s vcs.WorkspaceStatus) error {
			rt.mu.Lock()
			defer rt.mu.Unlock()
			rt.statuses = append(rt.statuses, s)
			return nil
		}).AnyTimes()
	return rt
}

func (rt *runnerTest) noTFC() {
	rt.suite.MockApiClient.EXPECT().GetWorkspaceByName(gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(context.Context, string, string) (*tfe.Workspace, error) {
			rt.t.Error("a runner workspace must not be looked up in Terraform Cloud")
			return nil, errors.New("TFC is down")
		}).AnyTimes()
}

func (rt *runnerTest) expectStart(action string) {
	rt.suite.MockGitClient.EXPECT().CreateMergeRequestDiscussion(gomock.Any(), rt.suite.MetaData.MRIID, rt.suite.MetaData.ProjectNameNS,
		"Starting runner "+action+" (GitLab CI) for Workspace: `zapier-test/service-tfbuddy`.\n<!-- tfbuddy:ws=service-tfbuddy:action="+action+" -->").
		Return(rt.suite.MockGitDisc, nil)
}

func (rt *runnerTest) trigger(opts tfc_trigger.TFCTriggerOptions) tfc_trigger.Trigger {
	rt.suite.InitTestSuite()
	opts.Branch = rt.suite.MetaData.SourceBranch
	opts.ProjectNameWithNamespace = rt.suite.MetaData.ProjectNameNS
	opts.MergeRequestIID = rt.suite.MetaData.MRIID
	opts.VcsProvider = "gitlab"
	if opts.CommitSHA == "" {
		opts.CommitSHA = runnerSHA
	}
	cfg, err := tfc_trigger.NewTFCTriggerConfig(&opts)
	require.NoError(rt.t, err)
	return tfc_trigger.NewTFCTrigger(config.C, rt.suite.MockGitClient, rt.fake, rt.suite.MockStreamClient, cfg)
}

// triggerWithoutRunner runs a plan on a TFBuddy with runner mode off: the
// Terraform Cloud client is the plain one, so nothing can read a workspace
// backend through the runner.
func (rt *runnerTest) triggerWithoutRunner(t *testing.T, action tfc_trigger.TriggerAction) *tfc_trigger.TriggeredTFCWorkspaces {
	t.Helper()
	runnerModeOff(t)
	rt.suite.InitTestSuite()
	cfg, err := tfc_trigger.NewTFCTriggerConfig(&tfc_trigger.TFCTriggerOptions{
		Action:                   action,
		TriggerSource:            tfc_trigger.CommentTrigger,
		VcsProvider:              "gitlab",
		Branch:                   rt.suite.MetaData.SourceBranch,
		ProjectNameWithNamespace: "zapier/tfbuddy",
		MergeRequestIID:          101,
		CommitSHA:                runnerSHA,
	})
	require.NoError(t, err)
	trigger := tfc_trigger.NewTFCTrigger(config.C, rt.suite.MockGitClient, rt.suite.MockApiClient, rt.suite.MockStreamClient, cfg)
	result, err := trigger.TriggerTFCEvents(context.Background())
	require.NoError(t, err)
	require.NotNil(t, result)
	return result
}

func (rt *runnerTest) runnerStatuses() (tfr, tfc []vcs.WorkspaceStatus) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	for _, s := range rt.statuses {
		if s.StatusPrefix == runner.StatusPrefix {
			tfr = append(tfr, s)
		} else {
			tfc = append(tfc, s)
		}
	}
	return tfr, tfc
}

func TestRunnerMode_PlanS3RootRunsPipeline(t *testing.T) {
	rt := newRunnerTest(t)
	rt.noTFC()
	rt.expectStart("plan")
	var rmd runstream.RunMetadata
	rt.suite.MockStreamClient.EXPECT().AddRunMeta(gomock.Any()).DoAndReturn(func(m runstream.RunMetadata) error {
		rmd = m
		return nil
	})
	task := mocks.NewMockRunPollingTask(rt.ctrl)
	task.EXPECT().Schedule(gomock.Any()).Return(nil)
	rt.suite.MockStreamClient.EXPECT().NewTFRunPollingTask(gomock.Any(), time.Second).Return(task)

	result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.CommentTrigger}).
		TriggerTFCEvents(context.Background())
	require.NoError(t, err)
	assert.Empty(t, result.Errored)
	assert.Equal(t, []string{"service-tfbuddy"}, result.Executed)

	assert.Equal(t, []string{"zapier/tfbuddy " + runnerDir + " " + runnerSHA}, rt.fake.detected, "the backend is read at the trigger's commit")
	assert.Equal(t, []string{"zapier/tfbuddy!101@" + runnerSHA}, rt.fake.filesChecks, "runner files are checked at the trigger's commit")
	require.Len(t, rt.fake.started, 1)
	assert.Equal(t, runner.PipelineRequest{
		Project:         "zapier/tfbuddy",
		Ref:             rt.suite.MetaData.SourceBranch,
		Action:          "plan",
		Dir:             runnerDir,
		Organization:    "zapier-test",
		Workspace:       "service-tfbuddy",
		MergeRequestIID: 101,
		SHA:             runnerSHA,
	}, rt.fake.started[0])

	require.NotNil(t, rmd)
	assert.Equal(t, runnerRunID, rmd.GetRunID())
	assert.Equal(t, "plan", rmd.GetAction())
	assert.Equal(t, runnerSHA, rmd.GetCommitSHA())
	assert.Empty(t, rt.fake.locks.holder("zapier-test", "service-tfbuddy"), "a plan takes no lock")
}

// A workspace on Terraform Cloud, in a merge request that also changes a
// runner workspace, is not run by the pipeline. Its status list entry says the run
// is skipped, instead of the workspace staying absent until Terraform Cloud
// reports on the run it created.
func TestRunnerMode_TFCWorkspaceIsPending(t *testing.T) {
	rt := newRunnerTestWorkspaces(t, "service-tfbuddy", "service-tfbuddy-staging")
	rt.fake.settings = &runner.Settings{Enabled: true, Workspaces: []string{"zapier-test/service-tfbuddy"}}
	rt.expectStart("plan")

	rt.suite.MockGitClient.EXPECT().CreateMergeRequestDiscussion(gomock.Any(), rt.suite.MetaData.MRIID, rt.suite.MetaData.ProjectNameNS,
		"Skipping the runner plan for Workspace: `zapier-test/service-tfbuddy-staging`; Terraform Cloud runs it.\n<!-- tfbuddy:ws=service-tfbuddy-staging:action=plan -->").
		Return(rt.suite.MockGitDisc, nil)
	rt.suite.MockApiClient.EXPECT().GetWorkspaceByName(gomock.Any(), "zapier-test", "service-tfbuddy-staging").
		Return(&tfe.Workspace{Name: "service-tfbuddy-staging", Organization: &tfe.Organization{Name: "zapier-test"}}, nil)
	rt.suite.MockApiClient.EXPECT().CreateRunFromSource(gomock.Any(), gomock.Any()).Return(&tfe.Run{
		ID:                   "run-abcdefghijklmnop",
		Workspace:            &tfe.Workspace{Name: "service-tfbuddy-staging", Organization: &tfe.Organization{Name: "zapier-test"}},
		ConfigurationVersion: &tfe.ConfigurationVersion{Speculative: true},
	}, nil)
	task := mocks.NewMockRunPollingTask(rt.ctrl)
	task.EXPECT().Schedule(gomock.Any()).Return(nil).AnyTimes()
	rt.suite.MockStreamClient.EXPECT().NewTFRunPollingTask(gomock.Any(), time.Second).Return(task).AnyTimes()
	rt.suite.MockStreamClient.EXPECT().AddRunMeta(gomock.Any()).Return(nil).AnyTimes()

	result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.CommentTrigger}).
		TriggerTFCEvents(context.Background())
	require.NoError(t, err)
	assert.Empty(t, result.Errored)
	assert.ElementsMatch(t, []string{"service-tfbuddy", "service-tfbuddy-staging"}, result.Executed,
		"discovery order is not stable")

	require.Len(t, rt.fake.started, 1, "only the runner workspace gets a pipeline")
	assert.Equal(t, "service-tfbuddy", rt.fake.started[0].Workspace)

	tfr, tfc := rt.runnerStatuses()
	assert.Empty(t, tfr, "the runner workspace's statuses come from its run events")
	require.Len(t, tfc, 1)
	assert.Equal(t, "service-tfbuddy-staging", tfc[0].Workspace)
	assert.Equal(t, "plan", tfc[0].Action)
	assert.Equal(t, vcs.CommitStatePending, tfc[0].State, "pending holds a merge gate; skipped would open it")
	assert.Equal(t, "queued in Terraform Cloud", tfc[0].Description)
}

func TestRunnerMode_ApplyTakesLockAndPollsForAutoMerge(t *testing.T) {
	rt := newRunnerTest(t)
	rt.noTFC()
	rt.expectStart("apply")
	rt.suite.MockStreamClient.EXPECT().RegisterAutoMergeRun(gomock.Any()).DoAndReturn(func(ref runstream.AutoMergeRef) error {
		assert.Equal(t, runnerRunID, ref.RunID)
		return nil
	})
	task := mocks.NewMockRunPollingTask(rt.ctrl)
	task.EXPECT().Schedule(gomock.Any()).Return(nil)
	rt.suite.MockStreamClient.EXPECT().NewTFRunPollingTask(gomock.Any(), time.Second).Return(task)

	result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{
		Action: tfc_trigger.ApplyAction, TriggerSource: tfc_trigger.CommentTrigger, DeliveryID: "delivery-1",
	}).TriggerTFCEvents(context.Background())
	require.NoError(t, err)
	assert.Empty(t, result.Errored)
	require.Len(t, rt.fake.started, 1)
	assert.Equal(t, "apply", rt.fake.started[0].Action)
	assert.Equal(t, "mr:zapier/tfbuddy!101", rt.fake.locks.holder("zapier-test", "service-tfbuddy"))
}

func TestRunnerMode_ApplyRefusedWhileOpenMRHoldsLock(t *testing.T) {
	rt := newRunnerTest(t)
	rt.noTFC()
	_, _ = rt.fake.locks.Create("zapier-test", "service-tfbuddy", runner.Lock{
		Holder: runner.MRHolder("zapier/tfbuddy", 99), Project: "zapier/tfbuddy", MergeRequestIID: 99,
	})
	other := mocks.NewMockDetailedMR(rt.ctrl)
	other.EXPECT().GetState().Return("opened")
	other.EXPECT().GetWebURL().Return("https://gitlab.com/zapier/tfbuddy/-/merge_requests/99")
	rt.suite.MockGitClient.EXPECT().GetMergeRequest(gomock.Any(), 99, "zapier/tfbuddy").Return(other, nil)

	result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.ApplyAction, TriggerSource: tfc_trigger.CommentTrigger}).
		TriggerTFCEvents(context.Background())
	require.NoError(t, err)
	require.Len(t, result.Errored, 1)
	assert.Contains(t, result.Errored[0].Error, "workspace is locked by another MR! https://gitlab.com/zapier/tfbuddy/-/merge_requests/99")
	assert.Empty(t, rt.fake.started, "no pipeline while another MR holds the workspace")
	assert.Equal(t, "mr:zapier/tfbuddy!99", rt.fake.locks.holder("zapier-test", "service-tfbuddy"))

	tfr, tfc := rt.runnerStatuses()
	assert.Empty(t, tfc, "no TFC/ status for a runner workspace")
	require.Len(t, tfr, 1)
	assert.Equal(t, vcs.CommitStateFailed, tfr[0].State)
	assert.Equal(t, "apply", tfr[0].Action)
}

func TestRunnerMode_ApplyReleasesStaleLock(t *testing.T) {
	rt := newRunnerTest(t)
	rt.noTFC()
	rt.expectStart("apply")
	_, _ = rt.fake.locks.Create("zapier-test", "service-tfbuddy", runner.Lock{
		Holder: runner.MRHolder("zapier/tfbuddy", 99), Project: "zapier/tfbuddy", MergeRequestIID: 99,
	})
	other := mocks.NewMockDetailedMR(rt.ctrl)
	other.EXPECT().GetState().Return("merged")
	rt.suite.MockGitClient.EXPECT().GetMergeRequest(gomock.Any(), 99, "zapier/tfbuddy").Return(other, nil)
	task := mocks.NewMockRunPollingTask(rt.ctrl)
	task.EXPECT().Schedule(gomock.Any()).Return(nil)
	rt.suite.MockStreamClient.EXPECT().NewTFRunPollingTask(gomock.Any(), time.Second).Return(task)

	result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.ApplyAction, TriggerSource: tfc_trigger.CommentTrigger}).
		TriggerTFCEvents(context.Background())
	require.NoError(t, err)
	assert.Empty(t, result.Errored)
	assert.Len(t, rt.fake.started, 1)
	assert.Equal(t, "mr:zapier/tfbuddy!101", rt.fake.locks.holder("zapier-test", "service-tfbuddy"))
}

func TestRunnerMode_PipelineCreateFailureIsANote(t *testing.T) {
	rt := newRunnerTest(t)
	rt.noTFC()
	rt.expectStart("plan")
	rt.fake.startErr = errors.New("400 {message: {base: [Reference not found]}}")
	var reply string
	rt.suite.MockGitClient.EXPECT().AddMergeRequestDiscussionReply(gomock.Any(), 101, "zapier/tfbuddy", "201", gomock.Any()).
		DoAndReturn(func(_ context.Context, _ int, _, _, body string) (vcs.MRNote, error) {
			reply = body
			return nil, nil
		})

	result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.MergeRequestEventTrigger}).
		TriggerTFCEvents(context.Background())
	require.NoError(t, err)
	require.Len(t, result.Errored, 1)
	assert.Contains(t, reply, ":no_entry: could not create the runner pipeline")
	assert.Contains(t, reply, "Reference not found")

	tfr, tfc := rt.runnerStatuses()
	assert.Empty(t, tfc)
	require.Len(t, tfr, 1)
	assert.Equal(t, vcs.CommitStateFailed, tfr[0].State)
	assert.Contains(t, tfr[0].Description, "could not create the runner pipeline")
}

func TestRunnerMode_ApplyWithoutApplyIdentityIsRefused(t *testing.T) {
	rt := newRunnerTest(t)
	rt.noTFC()
	rt.fake.applyErr = runner.ErrNoApplyIdentity

	result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.ApplyAction, TriggerSource: tfc_trigger.CommentTrigger}).
		TriggerTFCEvents(context.Background())
	require.NoError(t, err)
	require.Len(t, result.Errored, 1)
	assert.Contains(t, result.Errored[0].Error, "refusing to Apply changes to runner workspace service-tfbuddy")
	assert.Contains(t, result.Errored[0].Error, "TFBUDDY_RUNNER_APPLY_GITLAB_TOKEN")
	assert.Empty(t, rt.fake.started)
	assert.Empty(t, rt.fake.locks.holder("zapier-test", "service-tfbuddy"), "refused before the lock")

	tfr, tfc := rt.runnerStatuses()
	assert.Empty(t, tfc)
	require.Len(t, tfr, 1)
	assert.Equal(t, vcs.CommitStateFailed, tfr[0].State)
	assert.Equal(t, "apply", tfr[0].Action)
}

func TestRunnerMode_PlanWithoutApplyIdentityStillRuns(t *testing.T) {
	rt := newRunnerTest(t)
	rt.noTFC()
	rt.fake.applyErr = runner.ErrNoApplyIdentity
	rt.expectStart("plan")
	rt.suite.MockStreamClient.EXPECT().AddRunMeta(gomock.Any()).Return(nil)
	task := mocks.NewMockRunPollingTask(rt.ctrl)
	task.EXPECT().Schedule(gomock.Any()).Return(nil)
	rt.suite.MockStreamClient.EXPECT().NewTFRunPollingTask(gomock.Any(), time.Second).Return(task)

	result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.CommentTrigger}).
		TriggerTFCEvents(context.Background())
	require.NoError(t, err)
	assert.Empty(t, result.Errored)
	require.Len(t, rt.fake.started, 1)
	assert.Equal(t, "plan", rt.fake.started[0].Action)
}

func TestRunnerMode_SkippedPlanPostsRunnerStatuses(t *testing.T) {
	rt := newRunnerTest(t)
	rt.noTFC()

	result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.MergeRequestEventTrigger}).
		SkipTFCEvents(context.Background(), "skipped: label")
	require.NoError(t, err)
	assert.Equal(t, []string{"service-tfbuddy"}, result.Executed)
	assert.Empty(t, rt.fake.started)

	tfr, tfc := rt.runnerStatuses()
	assert.Empty(t, tfc, "no TFC/ statuses that a runner run would never clear")
	require.Len(t, tfr, 1, "no apply placeholder that a runner plan without changes would never clear")
	assert.Equal(t, "plan", tfr[0].Action)
	assert.Equal(t, vcs.CommitStatePending, tfr[0].State)
}

func TestRunnerMode_SkippedPlanDetectionErrorFailsClosed(t *testing.T) {
	rt := newRunnerTest(t)
	rt.noTFC()
	rt.fake.detectErr = errors.New("could not parse terraform.tf")

	result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.MergeRequestEventTrigger}).
		SkipTFCEvents(context.Background(), "skipped: label")
	require.NoError(t, err)
	require.Len(t, result.Errored, 1)
	tfr, tfc := rt.runnerStatuses()
	assert.Empty(t, tfc)
	require.Len(t, tfr, 1)
	assert.Equal(t, vcs.CommitStateFailed, tfr[0].State)
}

func TestRunnerMode_CloneFailurePostsRunnerStatus(t *testing.T) {
	rt := newRunnerTest(t)
	rt.noTFC()
	rt.suite.MockGitClient.EXPECT().CloneMergeRequest(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		Return(nil, errors.New("clone failed"))

	_, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.CommentTrigger}).
		TriggerTFCEvents(context.Background())
	require.Error(t, err)

	tfr, tfc := rt.runnerStatuses()
	assert.Empty(t, tfc, "a TFC/ failure would outlive a successful runner retry")
	require.Len(t, tfr, 1)
	assert.Equal(t, vcs.CommitStateFailed, tfr[0].State)
	assert.Contains(t, tfr[0].Description, "could not clone the repository")
}

func TestRunnerMode_DetectionErrorOnPushPostsOneNote(t *testing.T) {
	for name, claimed := range map[string]bool{"first event": true, "redelivered event": false} {
		t.Run(name, func(t *testing.T) {
			rt := newRunnerTest(t)
			rt.noTFC()
			rt.fake.detectErr = errors.New("could not parse terraform.tf")
			want := runstream.MergeRequestNotice{
				VcsProvider: "gitlab", Project: "zapier/tfbuddy", MergeRequest: 101,
				Kind: "runner-detection:zapier-test/service-tfbuddy@" + runnerSHA,
			}
			rt.suite.MockStreamClient.EXPECT().ClaimMergeRequestNotice(want).Return(runstream.MergeRequestNoticeLease{Notice: want, Revision: 1}, claimed, nil)
			if claimed {
				rt.suite.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), 101, "zapier/tfbuddy",
					":no_entry: service-tfbuddy could not be run because: could not tell whether workspace service-tfbuddy runs in runner mode: could not parse terraform.tf").Return(nil)
				rt.suite.MockStreamClient.EXPECT().ConfirmMergeRequestNotice(want).Return(nil)
			}

			result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.MergeRequestEventTrigger}).
				TriggerTFCEvents(context.Background())
			require.NoError(t, err)
			require.Len(t, result.Errored, 1)
		})
	}
}

func TestRunnerMode_DetectionErrorFailsClosed(t *testing.T) {
	rt := newRunnerTest(t)
	rt.noTFC()
	rt.fake.detectErr = errors.New("could not parse terraform.tf")

	result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.CommentTrigger}).
		TriggerTFCEvents(context.Background())
	require.NoError(t, err)
	require.Len(t, result.Errored, 1)
	assert.Contains(t, result.Errored[0].Error, "could not tell whether workspace service-tfbuddy runs in runner mode")
	assert.Empty(t, rt.fake.started)
	tfr, tfc := rt.runnerStatuses()
	assert.Empty(t, tfc, "never falls back to Terraform Cloud")
	require.Len(t, tfr, 1)
	assert.Equal(t, vcs.CommitStateFailed, tfr[0].State)
}

func TestRunnerMode_TargetAndVersionRefused(t *testing.T) {
	rt := newRunnerTest(t)
	rt.noTFC()

	result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{
		Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.CommentTrigger, Target: "aws_s3_bucket.x",
	}).TriggerTFCEvents(context.Background())
	require.NoError(t, err)
	require.Len(t, result.Errored, 1)
	assert.Contains(t, result.Errored[0].Error, "`-t` and `-v` are not supported")
	assert.Empty(t, rt.fake.started)
}

func expectTFCPlan(rt *runnerTest) {
	expectTFCPlanNote(rt, "Starting TFC plan for Workspace: `zapier-test/service-tfbuddy`.\n<!-- tfbuddy:ws=service-tfbuddy:action=plan -->")
}

// expectSkippedTFCPlan is expectTFCPlan for a Terraform Cloud backend while runner
// mode is on: the note says the runner does not run it.
func expectSkippedTFCPlan(rt *runnerTest) {
	expectTFCPlanNote(rt, "Skipping the runner plan for Workspace: `zapier-test/service-tfbuddy`; Terraform Cloud runs it.\n<!-- tfbuddy:ws=service-tfbuddy:action=plan -->")
}

func expectTFCPlanNote(rt *runnerTest, note string) {
	rt.suite.MockGitClient.EXPECT().CreateMergeRequestDiscussion(gomock.Any(), 101, "zapier/tfbuddy", note).
		Return(rt.suite.MockGitDisc, nil)
	rt.suite.MockApiClient.EXPECT().CreateRunFromSource(gomock.Any(), gomock.Any()).Return(&tfe.Run{
		ID:                   "run-abcdefghijklmnop",
		Workspace:            &tfe.Workspace{Name: "service-tfbuddy", Organization: &tfe.Organization{Name: "zapier-test"}},
		ConfigurationVersion: &tfe.ConfigurationVersion{Speculative: true},
	}, nil)
	task := mocks.NewMockRunPollingTask(rt.ctrl)
	task.EXPECT().Schedule(gomock.Any()).Return(nil)
	rt.suite.MockStreamClient.EXPECT().NewTFRunPollingTask(gomock.Any(), time.Second).Return(task)
}

func TestRunnerMode_TFCApplyRefusedWhileOpenMRHoldsRunnerLock(t *testing.T) {
	rt := newRunnerTest(t)
	rt.fake.detection = runner.Detection{Backend: runner.BackendCloud, File: "terraform.tf"}
	rt.noTFC()
	_, _ = rt.fake.locks.Create("zapier-test", "service-tfbuddy", runner.Lock{
		Holder: runner.MRHolder("zapier/tfbuddy", 99), Project: "zapier/tfbuddy", MergeRequestIID: 99,
	})
	other := mocks.NewMockDetailedMR(rt.ctrl)
	other.EXPECT().GetState().Return("opened")
	other.EXPECT().GetWebURL().Return("https://gitlab.com/zapier/tfbuddy/-/merge_requests/99")
	rt.suite.MockGitClient.EXPECT().GetMergeRequest(gomock.Any(), 99, "zapier/tfbuddy").Return(other, nil)

	result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.ApplyAction, TriggerSource: tfc_trigger.CommentTrigger}).
		TriggerTFCEvents(context.Background())
	require.NoError(t, err)
	require.Len(t, result.Errored, 1)
	assert.Contains(t, result.Errored[0].Error, "workspace is locked in runner mode by another MR! https://gitlab.com/zapier/tfbuddy/-/merge_requests/99")
	assert.Equal(t, "mr:zapier/tfbuddy!99", rt.fake.locks.holder("zapier-test", "service-tfbuddy"), "the other MR keeps its lock")
}

func TestRunnerMode_TFCApplyGoesOnWhenTheRunnerLockAllowsIt(t *testing.T) {
	tests := map[string]struct {
		lock     *runner.Lock
		state    string
		lockErr  error
		wantLock string
	}{
		"no runner lock":            {},
		"runner lock of this MR":    {lock: &runner.Lock{Holder: runner.MRHolder("zapier/tfbuddy", 101), Project: "zapier/tfbuddy", MergeRequestIID: 101}, wantLock: "mr:zapier/tfbuddy!101"},
		"stale lock of a merged MR": {lock: &runner.Lock{Holder: runner.MRHolder("zapier/tfbuddy", 99), Project: "zapier/tfbuddy", MergeRequestIID: 99}, state: "merged", wantLock: "mr:zapier/tfbuddy!99"},
		"runner mode off":           {lockErr: runner.ErrRunnerOff},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			rt := newRunnerTest(t)
			rt.fake.detection = runner.Detection{Backend: runner.BackendCloud, File: "terraform.tf"}
			if tt.lock != nil {
				_, _ = rt.fake.locks.Create("zapier-test", "service-tfbuddy", *tt.lock)
			}
			rt.fake.locks.err = tt.lockErr
			if tt.state != "" {
				other := mocks.NewMockDetailedMR(rt.ctrl)
				other.EXPECT().GetState().Return(tt.state)
				rt.suite.MockGitClient.EXPECT().GetMergeRequest(gomock.Any(), tt.lock.MergeRequestIID, tt.lock.Project).Return(other, nil)
			}
			rt.suite.MockApiClient.EXPECT().GetWorkspaceByName(gomock.Any(), "zapier-test", "service-tfbuddy").
				Return(nil, errors.New("reached Terraform Cloud"))

			result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.ApplyAction, TriggerSource: tfc_trigger.CommentTrigger}).
				TriggerTFCEvents(context.Background())
			require.NoError(t, err)
			require.Len(t, result.Errored, 1)
			assert.Contains(t, result.Errored[0].Error, "reached Terraform Cloud", "the apply goes on to Terraform Cloud")
			rt.fake.locks.err = nil
			assert.Equal(t, tt.wantLock, rt.fake.locks.holder("zapier-test", "service-tfbuddy"), "a Terraform Cloud apply neither takes nor releases the runner lock")
		})
	}
}

func TestRunnerMode_TFCApplyRefusedWhenTheRunnerLockCantBeRead(t *testing.T) {
	rt := newRunnerTest(t)
	rt.fake.detection = runner.Detection{Backend: runner.BackendCloud, File: "terraform.tf"}
	rt.noTFC()
	rt.fake.locks.err = errors.New("nats: timeout")

	result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.ApplyAction, TriggerSource: tfc_trigger.CommentTrigger}).
		TriggerTFCEvents(context.Background())
	require.NoError(t, err)
	require.Len(t, result.Errored, 1)
	assert.Contains(t, result.Errored[0].Error, "could not read the runner lock, so not applying")
}

func TestRunnerMode_CloudBackendStaysOnTFC(t *testing.T) {
	for name, d := range map[string]runner.Detection{
		"cloud block":    {Backend: runner.BackendCloud, File: "terraform.tf"},
		"remote backend": {Backend: "remote", File: "terraform.tf"},
		"no backend":     {},
	} {
		t.Run(name, func(t *testing.T) {
			rt := newRunnerTest(t)
			rt.fake.detection = d
			expectSkippedTFCPlan(rt)

			result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.CommentTrigger}).
				TriggerTFCEvents(context.Background())
			require.NoError(t, err)
			assert.Empty(t, result.Errored)
			assert.Len(t, rt.fake.detected, 1)
			assert.Empty(t, rt.fake.started, "only backend \"s3\" goes to the runner")
		})
	}
}

// A workspace off the runner list is Terraform Cloud's: the runner reads no
// backend for it and posts nothing of its own in front of the run.
func TestRunnerMode_UnlistedWorkspaceIsNotRead(t *testing.T) {
	rt := newRunnerTest(t)
	rt.fake.listed = false
	expectSkippedTFCPlan(rt)

	result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.CommentTrigger}).
		TriggerTFCEvents(context.Background())
	require.NoError(t, err)
	assert.Empty(t, result.Errored)
	assert.Empty(t, rt.fake.detected, "no GitLab reads for a workspace off the runner list")
	assert.Empty(t, rt.fake.started)
}

// A Terraform Cloud workspace is untouched by the check, runner mode or not.
func TestRunnerMode_OffLeavesTFCWorkspacesAlone(t *testing.T) {
	rt := newRunnerTest(t)
	expectTFCPlan(rt)

	result := rt.triggerWithoutRunner(t, tfc_trigger.PlanAction)
	assert.Empty(t, result.Errored)
	assert.Equal(t, []string{"service-tfbuddy"}, result.Executed)
	_, tfc := rt.runnerStatuses()
	assert.Empty(t, tfc, "no status of ours for a workspace Terraform Cloud runs")
}

// A router without the setting means runner mode is off: Terraform Cloud runs
// the workspace, with no status of ours in front of it.
func TestRunnerMode_RouterWithoutTheSettingIsOff(t *testing.T) {
	rt := newRunnerTest(t)
	runnerModeOff(t)
	rt.fake.listed = true
	expectTFCPlan(rt)

	result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.CommentTrigger}).
		TriggerTFCEvents(context.Background())
	require.NoError(t, err)
	assert.Empty(t, result.Errored)
	assert.Equal(t, []string{"service-tfbuddy"}, result.Executed)
	_, tfc := rt.runnerStatuses()
	assert.Empty(t, tfc, "no status of ours: the run updater reports it")
}

func TestRunnerMode_WorkspaceList(t *testing.T) {
	lists := map[string]config.Config{
		"empty list":             {RunnerEnabled: true},
		"*":                      {RunnerEnabled: true, RunnerWorkspaces: []string{"*"}},
		"listed":                 {RunnerEnabled: true, RunnerWorkspaces: []string{"zapier-test/service-tfbuddy"}},
		"other workspace listed": {RunnerEnabled: true, RunnerWorkspaces: []string{"zapier-test/other"}},
		"disabled":               {},
		"disabled with *":        {RunnerWorkspaces: []string{"*"}},
	}
	eligible := map[string]bool{"empty list": true, "*": true, "listed": true}
	backends := map[string]runner.Detection{
		"s3":     {Backend: runner.BackendS3, File: "terraform.tf"},
		"remote": {Backend: "remote", File: "terraform.tf"},
		"cloud":  {Backend: runner.BackendCloud, File: "terraform.tf"},
	}
	for listName, cfg := range lists {
		for backendName, d := range backends {
			t.Run(listName+"/"+backendName, func(t *testing.T) {
				rt := newRunnerTest(t)
				settings := runner.NewSettings(cfg)
				rt.fake.settings = &settings
				rt.fake.detection = d
				toRunner := eligible[listName] && d.S3()
				if toRunner {
					rt.noTFC()
					rt.expectStart("plan")
					rt.suite.MockStreamClient.EXPECT().AddRunMeta(gomock.Any()).Return(nil)
					task := mocks.NewMockRunPollingTask(rt.ctrl)
					task.EXPECT().Schedule(gomock.Any()).Return(nil)
					rt.suite.MockStreamClient.EXPECT().NewTFRunPollingTask(gomock.Any(), time.Second).Return(task)
				} else {
					expectSkippedTFCPlan(rt)
				}

				result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.CommentTrigger}).
					TriggerTFCEvents(context.Background())
				require.NoError(t, err)
				assert.Empty(t, result.Errored)
				if eligible[listName] {
					assert.Len(t, rt.fake.detected, 1)
				} else {
					assert.Empty(t, rt.fake.detected, "no GitLab reads for a workspace runner mode can't take")
				}
				if toRunner {
					assert.Len(t, rt.fake.started, 1)
				} else {
					assert.Empty(t, rt.fake.started)
				}
			})
		}
	}
}

func TestRunnerMode_GitHubNeverUsesRunner(t *testing.T) {
	rt := newRunnerTest(t)
	runnerModeOff(t)
	expectTFCPlan(rt)
	rt.suite.InitTestSuite()
	cfg, err := tfc_trigger.NewTFCTriggerConfig(&tfc_trigger.TFCTriggerOptions{
		Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.CommentTrigger, VcsProvider: "github",
		Branch: rt.suite.MetaData.SourceBranch, ProjectNameWithNamespace: "zapier/tfbuddy", MergeRequestIID: 101, CommitSHA: runnerSHA,
	})
	require.NoError(t, err)
	trigger := tfc_trigger.NewTFCTrigger(config.C, rt.suite.MockGitClient, rt.fake, rt.suite.MockStreamClient, cfg)
	rt.suite.MockStreamClient.EXPECT().ClaimWorkspaceDispatch(gomock.Any()).Return(true, nil).AnyTimes()
	_, err = trigger.TriggerTFCEvents(context.Background())
	require.NoError(t, err)
	assert.Empty(t, rt.fake.detected)
}

func TestRunnerMode_UnlockReleasesAnyHolder(t *testing.T) {
	rt := newRunnerTest(t)
	rt.noTFC()
	_, _ = rt.fake.locks.Create("zapier-test", "service-tfbuddy", runner.Lock{Holder: runner.MRHolder("zapier/tfbuddy", 99)})
	rt.suite.MockGitClient.EXPECT().CreateMergeRequestDiscussion(gomock.Any(), 101, "zapier/tfbuddy",
		"Successfully unlocked runner workspace `zapier-test/service-tfbuddy` (it was locked by mr:zapier/tfbuddy!99).").
		Return(rt.suite.MockGitDisc, nil)

	result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.UnlockAction, TriggerSource: tfc_trigger.CommentTrigger}).
		TriggerTFCEvents(context.Background())
	require.NoError(t, err)
	assert.Empty(t, result.Errored)
	assert.Empty(t, rt.fake.locks.holder("zapier-test", "service-tfbuddy"))
}

func TestRunnerMode_LockIsNotSupported(t *testing.T) {
	rt := newRunnerTest(t)
	rt.noTFC()

	result, err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.LockAction, TriggerSource: tfc_trigger.CommentTrigger}).
		TriggerTFCEvents(context.Background())
	require.NoError(t, err)
	require.Len(t, result.Errored, 1)
	assert.Contains(t, result.Errored[0].Error, "`tfc lock` is not supported")
}

func TestRunnerMode_CleanupReleasesThisMRsLock(t *testing.T) {
	rt := newRunnerTest(t)
	rt.noTFC()
	_, _ = rt.fake.locks.Create("zapier-test", "service-tfbuddy", runner.Lock{
		Holder: runner.MRHolder("zapier/tfbuddy", 101), Project: "zapier/tfbuddy", MergeRequestIID: 101,
	})
	rt.suite.MockGitClient.EXPECT().CreateMergeRequestDiscussion(gomock.Any(), 101, "zapier/tfbuddy",
		"Released locks for workspaces: service-tfbuddy").Return(rt.suite.MockGitDisc, nil)

	rt.suite.MockGitMR.EXPECT().GetState().Return("merged").AnyTimes()
	err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.MergeRequestEventTrigger}).
		TriggerCleanupEvent(context.Background())
	require.NoError(t, err)
	assert.Empty(t, rt.fake.locks.holder("zapier-test", "service-tfbuddy"))
	assert.Len(t, rt.fake.detected, 1, "the backend is still s3, so there is no TFC lock to release")
}

func TestRunnerMode_CleanupReleasesBothLocksAfterMovingBackToTFC(t *testing.T) {
	rt := newRunnerTest(t)
	rt.fake.detection = runner.Detection{Backend: "remote", File: "terraform.tf"}
	_, _ = rt.fake.locks.Create("zapier-test", "service-tfbuddy", runner.Lock{
		Holder: runner.MRHolder("zapier/tfbuddy", 101), Project: "zapier/tfbuddy", MergeRequestIID: 101,
	})
	rt.suite.MockApiClient.EXPECT().GetWorkspaceByName(gomock.Any(), "zapier-test", "service-tfbuddy").
		Return(&tfe.Workspace{ID: "ws-1"}, nil)
	rt.suite.MockApiClient.EXPECT().GetTagsByQuery(gomock.Any(), "ws-1", "tfbuddylock-101").Return([]string{"tfbuddylock-101"}, nil)
	rt.suite.MockApiClient.EXPECT().RemoveTagsByName(gomock.Any(), "ws-1", []string{"tfbuddylock-101"}).Return(nil)
	rt.suite.MockGitClient.EXPECT().CreateMergeRequestDiscussion(gomock.Any(), 101, "zapier/tfbuddy",
		"Released locks for workspaces: service-tfbuddy").Return(rt.suite.MockGitDisc, nil)

	rt.suite.MockGitMR.EXPECT().GetState().Return("merged").AnyTimes()
	err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.MergeRequestEventTrigger}).
		TriggerCleanupEvent(context.Background())
	require.NoError(t, err)
	assert.Empty(t, rt.fake.locks.holder("zapier-test", "service-tfbuddy"), "the runner lock is released")
}

func TestRunnerMode_CleanupLeavesOtherMRsLock(t *testing.T) {
	rt := newRunnerTest(t)
	rt.noTFC()
	_, _ = rt.fake.locks.Create("zapier-test", "service-tfbuddy", runner.Lock{
		Holder: runner.MRHolder("zapier/tfbuddy", 1010), Project: "zapier/tfbuddy", MergeRequestIID: 1010,
	})

	rt.suite.MockGitMR.EXPECT().GetState().Return("merged").AnyTimes()
	err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.MergeRequestEventTrigger}).
		TriggerCleanupEvent(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "mr:zapier/tfbuddy!1010", rt.fake.locks.holder("zapier-test", "service-tfbuddy"))
	assert.Len(t, rt.fake.detected, 1, "the backend is still s3, so the TFC cleanup is skipped")
}

func TestRunnerMode_CleanupOfTFCRootUsesTags(t *testing.T) {
	rt := newRunnerTest(t)
	rt.fake.detection = runner.Detection{Backend: "remote", File: "terraform.tf"}
	rt.suite.MockApiClient.EXPECT().GetWorkspaceByName(gomock.Any(), "zapier-test", "service-tfbuddy").
		Return(&tfe.Workspace{ID: "ws-1"}, nil)
	rt.suite.MockApiClient.EXPECT().GetTagsByQuery(gomock.Any(), "ws-1", "tfbuddylock-101").Return(nil, nil)

	rt.suite.MockGitMR.EXPECT().GetState().Return("merged").AnyTimes()
	err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.MergeRequestEventTrigger}).
		TriggerCleanupEvent(context.Background())
	require.NoError(t, err)
}

func TestRunnerMode_CleanupOfTFCRootWithLocksDown(t *testing.T) {
	rt := newRunnerTest(t)
	rt.fake.detection = runner.Detection{Backend: runner.BackendCloud, File: "terraform.tf"}
	rt.fake.locks.err = errors.New("RUNNER_LOCKS unavailable")
	rt.suite.MockApiClient.EXPECT().GetWorkspaceByName(gomock.Any(), "zapier-test", "service-tfbuddy").
		Return(&tfe.Workspace{ID: "ws-1"}, nil)
	rt.suite.MockApiClient.EXPECT().GetTagsByQuery(gomock.Any(), "ws-1", "tfbuddylock-101").Return(nil, nil)

	rt.suite.MockGitMR.EXPECT().GetState().Return("merged").AnyTimes()
	err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.MergeRequestEventTrigger}).
		TriggerCleanupEvent(context.Background())
	require.NoError(t, err, "a workspace on Terraform Cloud is cleaned up there even when the runner locks can't be read")
	assert.Len(t, rt.fake.detected, 1)
}

func TestRunnerMode_CleanupOfS3RootWithLocksDownReportsError(t *testing.T) {
	rt := newRunnerTest(t)
	rt.noTFC()
	rt.fake.locks.err = errors.New("RUNNER_LOCKS unavailable")
	var comment string
	rt.suite.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), 101, "zapier/tfbuddy", gomock.Any()).
		DoAndReturn(func(_ context.Context, _ int, _, body string) error {
			comment = body
			return nil
		})

	rt.suite.MockGitMR.EXPECT().GetState().Return("merged").AnyTimes()
	err := rt.trigger(tfc_trigger.TFCTriggerOptions{Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.MergeRequestEventTrigger}).
		TriggerCleanupEvent(context.Background())
	require.NoError(t, err)
	assert.Contains(t, comment, "could not release the runner lock on service-tfbuddy")
}

// Runner mode runs pipelines in the merge request's project, which only GitLab
// offers. A shared configuration that turns it on for the GitHub hooks must fail
// the workspace, not skip it or plan it on the wrong backend.
func TestRunnerMode_GitHubWithTheSettingOnFails(t *testing.T) {
	rt := newRunnerTest(t)
	runnerModeOn(t)
	rt.suite.InitTestSuite()
	cfg, err := tfc_trigger.NewTFCTriggerConfig(&tfc_trigger.TFCTriggerOptions{
		Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.CommentTrigger, VcsProvider: "github",
		Branch: rt.suite.MetaData.SourceBranch, ProjectNameWithNamespace: "zapier/tfbuddy", MergeRequestIID: 101, CommitSHA: runnerSHA,
	})
	require.NoError(t, err)
	trigger := tfc_trigger.NewTFCTrigger(config.C, rt.suite.MockGitClient, rt.suite.MockApiClient, rt.suite.MockStreamClient, cfg)

	result, err := trigger.TriggerTFCEvents(context.Background())
	require.NoError(t, err)
	require.Len(t, result.Errored, 1, "the workspace fails instead of running")
	assert.Contains(t, result.Errored[0].Error, "runner mode is not implemented for github")
	assert.Empty(t, result.Executed)
	assert.Empty(t, rt.fake.started)
}

func TestRunnerMode_PlainTFCClientIsUnchanged(t *testing.T) {
	rt := newRunnerTest(t)
	runnerModeOff(t)
	expectTFCPlan(rt)
	rt.suite.InitTestSuite()
	cfg, err := tfc_trigger.NewTFCTriggerConfig(&tfc_trigger.TFCTriggerOptions{
		Action: tfc_trigger.PlanAction, TriggerSource: tfc_trigger.CommentTrigger, VcsProvider: "gitlab",
		Branch: rt.suite.MetaData.SourceBranch, ProjectNameWithNamespace: "zapier/tfbuddy", MergeRequestIID: 101, CommitSHA: runnerSHA,
	})
	require.NoError(t, err)
	trigger := tfc_trigger.NewTFCTrigger(config.C, rt.suite.MockGitClient, rt.suite.MockApiClient, rt.suite.MockStreamClient, cfg)
	result, err := trigger.TriggerTFCEvents(context.Background())
	require.NoError(t, err)
	assert.Empty(t, result.Errored)
	assert.Empty(t, rt.fake.detected)
	_, tfc := rt.runnerStatuses()
	for _, s := range tfc {
		assert.False(t, strings.HasPrefix(s.StatusPrefix, "TFR"))
	}
}
