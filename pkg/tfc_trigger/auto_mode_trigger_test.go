package tfc_trigger_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/go-tfe"
	"github.com/zapier/tfbuddy/internal/config"
	"github.com/zapier/tfbuddy/pkg/mocks"
	"github.com/zapier/tfbuddy/pkg/runner"
	"github.com/zapier/tfbuddy/pkg/runstream"
	"github.com/zapier/tfbuddy/pkg/tfc_api"
	"github.com/zapier/tfbuddy/pkg/tfc_trigger"
	"github.com/zapier/tfbuddy/pkg/utils"
	"github.com/zapier/tfbuddy/pkg/vcs"
	"go.uber.org/mock/gomock"
)

// autoModeTargetConfig is the target branch's .tfbuddy.yaml in these tests.
const autoModeTargetConfig = `
workspaces:
  - name: service-tfbuddy
    organization: zapier-test
autoMode:
  authors:
    - username: tags-bot
      commitEmails: [tags-bot@example.com]
  classes:
    - name: tags
      authors: [tags-bot]
      paths: ["**/tags.auto.tfvars.json"]
      workspaces: ["service-*"]
`

const (
	// amSHA is the MR's head commit, and amOldSHA a commit before it.
	amSHA    = "abcd122330000000000000000000000000000000"
	amOldSHA = "ef567890a0000000000000000000000000000000"
	// amDir is the workspace's root, which declares backend "s3".
	amDir = "services/api/prod/main-us-east-1"
)

const autoModeTagsFile = amDir + "/tags.auto.tfvars.json"

// autoModeAppConfig turns on Auto Mode and runner mode, which Auto Mode runs
// on.
func autoModeAppConfig() config.Config {
	cfg := config.C
	cfg.AutoModeEnabled = true
	cfg.RunnerEnabled = true
	return cfg
}

// autoModeWorkspaces is the source branch's config: one workspace that every
// change triggers, opted into auto-merge.
func autoModeWorkspaces() *tfc_trigger.ProjectConfig {
	return &tfc_trigger.ProjectConfig{Workspaces: []*tfc_trigger.TFCWorkspace{{
		Name:         "service-tfbuddy",
		Organization: "zapier-test",
		Mode:         "apply-before-merge",
		AutoMerge:    true,
		Dir:          amDir,
		TriggerDirs:  []string{"**"},
	}}}
}

// autoModeRunners holds the runner each test suite's triggers run on.
var autoModeRunners sync.Map

// runnerFor is the runner the suite's Auto Mode triggers run on: every
// workspace is a runner workspace whose root declares backend "s3", unless a
// test changes it.
func runnerFor(ts *mocks.TestSuite) *fakeRunner {
	f, _ := autoModeRunners.LoadOrStore(ts, &fakeRunner{
		MockApiClient: ts.MockApiClient,
		listed:        true,
		detection:     runner.Detection{Backend: runner.BackendS3, File: "terraform.tf"},
		locks:         newMemLocks(),
	})
	return f.(*fakeRunner)
}

// started returns the runner pipelines the suite's triggers asked for.
func started(ts *mocks.TestSuite) []runner.PipelineRequest {
	f := runnerFor(ts)
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.started)
}

// classVariable returns the TFR_CLASS variable of req's pipeline, and whether
// it has one.
func classVariable(req runner.PipelineRequest) (string, bool) {
	for _, v := range req.Variables() {
		if v.Key == runner.ClassVariable {
			return v.Value, true
		}
	}
	return "", false
}

// defaultBranch makes branch the default branch of every project gl reads.
func defaultBranch(ctrl *gomock.Controller, gl *mocks.MockGitClient, branch string) {
	settings := mocks.NewMockProjectSettings(ctrl)
	settings.EXPECT().GetDefaultBranch().Return(branch).AnyTimes()
	gl.EXPECT().GetProjectSettings(gomock.Any(), gomock.Any()).Return(settings, nil).AnyTimes()
}

// expectMR makes the suite's MR one by author that changes files in commits,
// with targetConfig as the target branch's .tfbuddy.yaml and the target branch
// as the project's default branch. It must run before InitTestSuite, whose
// catch-all expectations would otherwise match first.
func expectMR(ctrl *gomock.Controller, ts *mocks.TestSuite, author, targetConfig string, files []string, commits []vcs.MRCommit) {
	a := mocks.NewMockMRAuthor(ctrl)
	a.EXPECT().GetUsername().Return(author).AnyTimes()
	ts.MockGitMR.EXPECT().GetAuthor().Return(a).AnyTimes()
	ts.MockGitMR.EXPECT().GetHeadSHA().Return(amSHA).AnyTimes()
	defaultBranch(ctrl, ts.MockGitClient, ts.MetaData.TargetBranch)
	// The MR has not fallen back to Manual Mode, and a fallback finds it
	// already marked, unless a test registered other answers first.
	ts.MockStreamClient.EXPECT().IsAutoModeManual(gomock.Any()).Return(false, "", nil).AnyTimes()
	ts.MockStreamClient.EXPECT().MarkAutoModeManual(gomock.Any(), gomock.Any()).Return(false, nil).AnyTimes()
	ts.MockStreamClient.EXPECT().BeginClassPlans(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(true, nil).AnyTimes()
	ts.MockStreamClient.EXPECT().MarkClassPlansReported(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	ts.MockStreamClient.EXPECT().RegisterClassPlanRun(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	ts.MockStreamClient.EXPECT().GetClassPlans(gomock.Any()).Return(nil, runstream.ErrClassPlansNotFound).AnyTimes()
	ts.MockStreamClient.EXPECT().RecordClassPlanResult(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		Return(nil, false, nil).AnyTimes()
	ts.MockGitClient.EXPECT().GetRepoFile(gomock.Any(), ts.MetaData.ProjectNameNS, ".tfbuddy.yaml", ts.MetaData.TargetBranch).
		Return([]byte(targetConfig), nil).AnyTimes()
	ts.MockGitClient.EXPECT().GetMergeRequestModifiedFiles(gomock.Any(), ts.MetaData.MRIID, ts.MetaData.ProjectNameNS).
		Return(files, nil).AnyTimes()
	// The diff GitLab serves is the head's, unless a test registered
	// another one first.
	ts.MockGitClient.EXPECT().GetMergeRequestChanges(gomock.Any(), ts.MetaData.MRIID, ts.MetaData.ProjectNameNS).
		Return(headChanges(files), nil).AnyTimes()
	if commits != nil {
		ts.MockGitClient.EXPECT().GetMergeRequestCommits(gomock.Any(), ts.MetaData.MRIID, ts.MetaData.ProjectNameNS).
			Return(commits, nil).AnyTimes()
	}
}

// headChanges is a diff of files whose head is the MR's head commit.
func headChanges(files []string) *vcs.MRChanges {
	changes := &vcs.MRChanges{BaseSHA: "base1", HeadSHA: amSHA}
	for _, file := range files {
		changes.Files = append(changes.Files, vcs.ChangedFile{OldPath: file, NewPath: file})
	}
	return changes
}

var tagsBotCommits = []vcs.MRCommit{{SHA: "c1", AuthorEmail: "tags-bot@example.com", CommitterEmail: "tags-bot@example.com"}}

// expectManualModeClass expects TFR/class to be skipped on the head commit,
// with a description that contains reason.
func expectManualModeClass(t *testing.T, ts *mocks.TestSuite, reason string) {
	t.Helper()
	ts.MockGitClient.EXPECT().SetClassStatus(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, s vcs.ClassStatus) error {
		if s.State != vcs.CommitStateSkipped || s.CommitSHA != amSHA || !strings.HasPrefix(s.Description, "Manual Mode: ") ||
			!strings.Contains(s.Description, reason) {
			t.Errorf("TFR/class = %+v, want skipped for Manual Mode because %s", s, reason)
		}
		return nil
	})
}

// expectPolling expects the runner run to be polled, as every runner run is.
func expectPolling(ctrl *gomock.Controller, ts *mocks.TestSuite) {
	task := mocks.NewMockRunPollingTask(ctrl)
	task.EXPECT().Schedule(gomock.Any()).Return(nil)
	ts.MockStreamClient.EXPECT().NewTFRunPollingTask(gomock.Any(), time.Second).Return(task)
}

// captureRunnerRun expects one runner pipeline for action, and returns the
// metadata the run gets. The pipeline request itself is in started(ts).
func captureRunnerRun(ctrl *gomock.Controller, ts *mocks.TestSuite, action string) *runstream.TFRunMetadata {
	rmd := &runstream.TFRunMetadata{}
	ts.MockGitClient.EXPECT().CreateMergeRequestDiscussion(gomock.Any(), ts.MetaData.MRIID, ts.MetaData.ProjectNameNS,
		"Starting runner "+action+" (GitLab CI) for Workspace: `zapier-test/service-tfbuddy`.\n<!-- tfbuddy:ws=service-tfbuddy:action="+action+" -->").
		Return(ts.MockGitDisc, nil)
	ts.MockStreamClient.EXPECT().AddRunMeta(gomock.Any()).DoAndReturn(func(r runstream.RunMetadata) error {
		*rmd = *r.(*runstream.TFRunMetadata)
		return nil
	})
	expectPolling(ctrl, ts)
	return rmd
}

// capturePlanRun expects one runner plan pipeline.
func capturePlanRun(ctrl *gomock.Controller, ts *mocks.TestSuite) *runstream.TFRunMetadata {
	return captureRunnerRun(ctrl, ts, runner.ActionPlan)
}

// onlyPipeline returns the one runner pipeline the suite's triggers asked
// for.
func onlyPipeline(t *testing.T, ts *mocks.TestSuite) runner.PipelineRequest {
	t.Helper()
	reqs := started(ts)
	if len(reqs) != 1 {
		t.Fatalf("expected one runner pipeline, got %+v", reqs)
	}
	return reqs[0]
}

// expectManualModePipeline fails unless the suite's one runner pipeline is a
// Manual Mode one: no class, and no TFR_CLASS variable.
func expectManualModePipeline(t *testing.T, ts *mocks.TestSuite, rmd *runstream.TFRunMetadata) {
	t.Helper()
	req := onlyPipeline(t, ts)
	if class, ok := classVariable(req); ok || req.AutoMode || req.Class != "" {
		t.Errorf("a Manual Mode pipeline gets no TFR_CLASS, got %q (%+v)", class, req)
	}
	if rmd != nil && rmd.ChangeClass != "" {
		t.Errorf("a Manual Mode run has no class, got %q", rmd.ChangeClass)
	}
}

// triggerOpts fills in the suite's MR and the head commit.
func triggerOpts(ts *mocks.TestSuite, opts tfc_trigger.TFCTriggerOptions) *tfc_trigger.TFCTriggerOptions {
	opts.Branch = ts.MetaData.SourceBranch
	if opts.CommitSHA == "" {
		opts.CommitSHA = amSHA
	}
	opts.ProjectNameWithNamespace = ts.MetaData.ProjectNameNS
	opts.MergeRequestIID = ts.MetaData.MRIID
	opts.VcsProvider = "gitlab"
	cfg, _ := tfc_trigger.NewTFCTriggerConfig(&opts)
	return cfg
}

// newRunnerTrigger builds a trigger on the suite's runner.
func newRunnerTrigger(appCfg config.Config, ts *mocks.TestSuite, opts tfc_trigger.TFCTriggerOptions) tfc_trigger.Trigger {
	return tfc_trigger.NewTFCTrigger(appCfg, ts.MockGitClient, runnerFor(ts), ts.MockStreamClient, triggerOpts(ts, opts))
}

// newAutoModeTrigger builds the trigger of an MR event for action.
func newAutoModeTrigger(appCfg config.Config, ts *mocks.TestSuite, action tfc_trigger.TriggerAction) tfc_trigger.Trigger {
	return newRunnerTrigger(appCfg, ts, tfc_trigger.TFCTriggerOptions{
		Action:        action,
		TriggerSource: tfc_trigger.MergeRequestEventTrigger,
		DeliveryID:    "delivery-1",
	})
}

// newApprovalTrigger builds the apply trigger an Auto Mode approval starts.
func newApprovalTrigger(appCfg config.Config, ts *mocks.TestSuite, sha string) tfc_trigger.Trigger {
	return newRunnerTrigger(appCfg, ts, tfc_trigger.TFCTriggerOptions{
		Action:           tfc_trigger.ApplyAction,
		CommitSHA:        sha,
		TriggerSource:    tfc_trigger.MergeRequestEventTrigger,
		DeliveryID:       "delivery-1",
		AutoModeApproval: true,
	})
}

// newApplyCommentTrigger builds the trigger of a `tfc apply` comment.
func newApplyCommentTrigger(appCfg config.Config, ts *mocks.TestSuite, sha string) tfc_trigger.Trigger {
	return newRunnerTrigger(appCfg, ts, tfc_trigger.TFCTriggerOptions{
		Action:            tfc_trigger.ApplyAction,
		CommitSHA:         sha,
		TriggerSource:     tfc_trigger.CommentTrigger,
		AutoMergeSequence: 5,
	})
}

func TestLoadAutoModeConfig_ReadsDefaultBranchOnly(t *testing.T) {
	ctrl := gomock.NewController(t)
	gl := mocks.NewMockGitClient(ctrl)
	defaultBranch(ctrl, gl, "main")
	// Only the default branch is expected; a read of any other branch fails.
	gl.EXPECT().GetRepoFile(gomock.Any(), "zapier/tfbuddy", ".tfbuddy.yaml", "main").Return([]byte(autoModeTargetConfig), nil)

	cfg, err := tfc_trigger.LoadAutoModeConfig(context.Background(), gl, "zapier/tfbuddy", "main")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Author("tags-bot") == nil {
		t.Fatal("expected tags-bot to be an Auto Mode author")
	}
}

// An MR into any branch but the default one has no Auto Mode, whatever that
// branch's .tfbuddy.yaml says: TFBuddy does not even read it.
func TestLoadAutoModeConfig_NonDefaultTargetIsNotAutoMode(t *testing.T) {
	ctrl := gomock.NewController(t)
	gl := mocks.NewMockGitClient(ctrl)
	defaultBranch(ctrl, gl, "main")

	cfg, err := tfc_trigger.LoadAutoModeConfig(context.Background(), gl, "zapier/tfbuddy", "release-1")
	if err != nil || cfg != nil {
		t.Fatalf("an MR into a non-default branch has no Auto Mode config, got %+v, %v", cfg, err)
	}
}

func TestLoadAutoModeConfig_UnreadableDefaultBranchFails(t *testing.T) {
	ctrl := gomock.NewController(t)
	gl := mocks.NewMockGitClient(ctrl)
	gl.EXPECT().GetProjectSettings(gomock.Any(), "zapier/tfbuddy").Return(nil, errors.New("502 Bad Gateway"))

	if _, err := tfc_trigger.LoadAutoModeConfig(context.Background(), gl, "zapier/tfbuddy", "main"); err == nil {
		t.Fatal("a default branch GitLab did not answer must not decide that the MR is not in Auto Mode")
	}
}

func TestLoadAutoModeConfig_MissingFileIsNotAutoMode(t *testing.T) {
	ctrl := gomock.NewController(t)
	gl := mocks.NewMockGitClient(ctrl)
	defaultBranch(ctrl, gl, "main")
	gl.EXPECT().GetRepoFile(gomock.Any(), "zapier/tfbuddy", ".tfbuddy.yaml", "main").
		Return(nil, utils.CreatePermanentError(errors.New("404 File Not Found")))

	cfg, err := tfc_trigger.LoadAutoModeConfig(context.Background(), gl, "zapier/tfbuddy", "main")
	if err != nil || cfg != nil {
		t.Fatalf("a branch without the file has no Auto Mode config, got %+v, %v", cfg, err)
	}
}

func TestLoadAutoModeConfig_TransientErrorFails(t *testing.T) {
	ctrl := gomock.NewController(t)
	gl := mocks.NewMockGitClient(ctrl)
	defaultBranch(ctrl, gl, "main")
	gl.EXPECT().GetRepoFile(gomock.Any(), "zapier/tfbuddy", ".tfbuddy.yaml", "main").Return(nil, errors.New("502 Bad Gateway"))

	if _, err := tfc_trigger.LoadAutoModeConfig(context.Background(), gl, "zapier/tfbuddy", "main"); err == nil {
		t.Fatal("a read GitLab did not answer must not decide that the MR is not in Auto Mode")
	}
}

// Every plan pipeline of an Auto Mode MR gets its class as TFR_CLASS, the
// class plans begin before any pipeline, and each pipeline is registered.
func TestTFCEvents_AutoModePlanCarriesClass(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
	ref := runstream.ClassPlanRef{VcsProvider: "gitlab", Project: ts.MetaData.ProjectNameNS, MergeRequest: 101, CommitSHA: amSHA}
	gomock.InOrder(
		ts.MockStreamClient.EXPECT().BeginClassPlans(ref, "tags", []string{"service-tfbuddy"}, "delivery:delivery-1").Return(true, nil),
		ts.MockStreamClient.EXPECT().RegisterClassPlanRun(ref, "service-tfbuddy", runnerRunID, "delivery:delivery-1").Return(nil),
	)
	// Every workspace planned, so none is recorded as failed.
	ts.MockStreamClient.EXPECT().RecordClassPlanResult(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
	expectMR(ctrl, ts, "tags-bot", autoModeTargetConfig, []string{autoModeTagsFile}, tagsBotCommits)
	rmd := capturePlanRun(ctrl, ts)
	var classStatuses []vcs.ClassStatus
	ts.MockGitClient.EXPECT().SetClassStatus(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, s vcs.ClassStatus) error {
			classStatuses = append(classStatuses, s)
			return nil
		}).AnyTimes()
	ts.InitTestSuite()

	triggered, err := newAutoModeTrigger(autoModeAppConfig(), ts, tfc_trigger.PlanAction).TriggerTFCEvents(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(triggered.Errored) != 0 {
		t.Fatalf("unexpected failed workspaces: %v", triggered.Errored)
	}
	req := onlyPipeline(t, ts)
	if class, ok := classVariable(req); !ok || class != "tags" || !req.AutoMode || req.Action != runner.ActionPlan || req.SHA != amSHA {
		t.Errorf("plan pipeline = %+v with TFR_CLASS %q, want an Auto Mode plan of the head with TFR_CLASS=tags", req, class)
	}
	if rmd.ChangeClass != "tags" || !slices.Equal(rmd.ClassWorkspaces, []string{"service-tfbuddy"}) || rmd.ClassTrigger != "delivery:delivery-1" {
		t.Errorf("run metadata class = %q over %v for %q, want tags over [service-tfbuddy] for delivery:delivery-1", rmd.ChangeClass, rmd.ClassWorkspaces, rmd.ClassTrigger)
	}
	if len(classStatuses) != 1 || classStatuses[0].State != vcs.CommitStatePending || classStatuses[0].CommitSHA != amSHA {
		t.Errorf("expected one pending TFR/class status on the head commit, got %+v", classStatuses)
	}
}

func TestTFCEvents_AutoModeAuthorWithNoClassFallsBackToManualMode(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
	// tags-bot is listed, but main.tf is outside every class it is on.
	expectMR(ctrl, ts, "tags-bot", autoModeTargetConfig, []string{amDir + "/main.tf"}, tagsBotCommits)
	rmd := capturePlanRun(ctrl, ts)
	expectManualModeClass(t, ts, "fit none of tags-bot's Auto Mode classes")
	ts.InitTestSuite()

	if _, err := newAutoModeTrigger(autoModeAppConfig(), ts, tfc_trigger.PlanAction).TriggerTFCEvents(context.Background()); err != nil {
		t.Fatal(err)
	}
	expectManualModePipeline(t, ts, rmd)
}

// A person's MR is never in Auto Mode, whatever its title says.
func TestTFCEvents_PersonMRHasNoClass(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
	ts.MockGitMR.EXPECT().GetTitle().Return("Add bucket TFR_CLASS=tags").AnyTimes()
	// A person is not on the list, so their commits are never read.
	expectMR(ctrl, ts, "a-person", autoModeTargetConfig, []string{autoModeTagsFile}, nil)
	rmd := capturePlanRun(ctrl, ts)
	ts.InitTestSuite()

	if _, err := newAutoModeTrigger(autoModeAppConfig(), ts, tfc_trigger.PlanAction).TriggerTFCEvents(context.Background()); err != nil {
		t.Fatal(err)
	}
	expectManualModePipeline(t, ts, rmd)
}

// An Auto Mode author's MR into a branch other than the default one is a
// Manual Mode MR.
func TestTFCEvents_AutoModeNeedsTheDefaultBranch(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
	a := mocks.NewMockMRAuthor(ctrl)
	a.EXPECT().GetUsername().Return("tags-bot").AnyTimes()
	ts.MockGitMR.EXPECT().GetAuthor().Return(a).AnyTimes()
	// The suite's MR targets main; the default branch is another one. Its
	// config is read only to find a fallback recorded before a retarget.
	defaultBranch(ctrl, ts.MockGitClient, "trunk")
	ts.MockGitClient.EXPECT().GetRepoFile(gomock.Any(), ts.MetaData.ProjectNameNS, ".tfbuddy.yaml", "trunk").
		Return([]byte(autoModeTargetConfig), nil).AnyTimes()
	ts.MockStreamClient.EXPECT().IsAutoModeManual(gomock.Any()).Return(false, "", nil).AnyTimes()
	ts.MockGitClient.EXPECT().GetMergeRequestModifiedFiles(gomock.Any(), ts.MetaData.MRIID, ts.MetaData.ProjectNameNS).
		Return([]string{autoModeTagsFile}, nil).AnyTimes()
	rmd := capturePlanRun(ctrl, ts)
	ts.InitTestSuite()

	if _, err := newAutoModeTrigger(autoModeAppConfig(), ts, tfc_trigger.PlanAction).TriggerTFCEvents(context.Background()); err != nil {
		t.Fatal(err)
	}
	expectManualModePipeline(t, ts, rmd)
}

// The source branch is the MR's own: an Auto Mode section there must not put its
// author in Auto Mode.
func TestTFCEvents_AutoModeConfigOnSourceBranchIsIgnored(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
	sourceConfig := `
workspaces:
  - name: service-tfbuddy
    organization: zapier-test
    dir: ` + amDir + `
    triggerDirs: ["**"]
autoMode:
  authors: [{username: a-person, commitEmails: [person@example.com]}]
  classes: [{name: tags, authors: [a-person], paths: ["**"], workspaces: ["**"]}]
`
	ts.MockGitClient.EXPECT().GetRepoFile(gomock.Any(), ts.MetaData.ProjectNameNS, ".tfbuddy.yaml", ts.MetaData.SourceBranch).
		Return([]byte(sourceConfig), nil).AnyTimes()
	expectMR(ctrl, ts, "a-person", "workspaces:\n  - name: service-tfbuddy\n", []string{autoModeTagsFile}, nil)
	rmd := capturePlanRun(ctrl, ts)
	ts.InitTestSuite()

	if _, err := newAutoModeTrigger(autoModeAppConfig(), ts, tfc_trigger.PlanAction).TriggerTFCEvents(context.Background()); err != nil {
		t.Fatal(err)
	}
	expectManualModePipeline(t, ts, rmd)
}

// With Auto Mode off, or runner mode off, TFBuddy does not even look at the
// author: the MR takes the normal flow, and nothing marks it as Manual Mode,
// so turning both on again brings Auto Mode back.
func TestTFCEvents_AutoModeOrRunnerModeOffIsManualMode(t *testing.T) {
	runnerOff := autoModeAppConfig()
	runnerOff.RunnerEnabled = false
	for name, appCfg := range map[string]config.Config{"Auto Mode off": config.C, "runner mode off": runnerOff} {
		t.Run(name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
			// No GetAuthor, target-branch or Manual Mode expectations: with
			// either flag off, TFBuddy must not even look.
			ts.MockGitClient.EXPECT().GetMergeRequestModifiedFiles(gomock.Any(), ts.MetaData.MRIID, ts.MetaData.ProjectNameNS).
				Return([]string{autoModeTagsFile}, nil).AnyTimes()
			rmd := capturePlanRun(ctrl, ts)
			ts.InitTestSuite()

			if _, err := newAutoModeTrigger(appCfg, ts, tfc_trigger.PlanAction).TriggerTFCEvents(context.Background()); err != nil {
				t.Fatal(err)
			}
			expectManualModePipeline(t, ts, rmd)
		})
	}
}

// Auto Mode runs only in runner mode. An MR that fits a class but affects a
// workspace runner mode does not take over, or whose root has no S3 backend,
// falls back to Manual Mode, and its plan runs where it always would.
func TestTFCEvents_AutoModeNeedsRunnerWorkspaces(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
	runnerFor(ts).listed = false
	expectMR(ctrl, ts, "tags-bot", autoModeTargetConfig, []string{autoModeTagsFile}, tagsBotCommits)
	expectManualModeClass(t, ts, "workspace service-tfbuddy does not run in runner mode")
	ts.MockStreamClient.EXPECT().BeginClassPlans(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
	ts.MockGitClient.EXPECT().CreateMergeRequestDiscussion(gomock.Any(), ts.MetaData.MRIID, ts.MetaData.ProjectNameNS,
		"Starting TFC plan for Workspace: `zapier-test/service-tfbuddy`.\n<!-- tfbuddy:ws=service-tfbuddy:action=plan -->").
		Return(ts.MockGitDisc, nil)
	var message string
	ts.MockApiClient.EXPECT().CreateRunFromSource(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, o *tfc_api.ApiRunOptions) (*tfe.Run, error) {
			message = o.Message
			return &tfe.Run{
				ID:                   "run-1",
				Workspace:            &tfe.Workspace{Name: "service-tfbuddy", Organization: &tfe.Organization{Name: "zapier-test"}},
				ConfigurationVersion: &tfe.ConfigurationVersion{Speculative: true},
			}, nil
		})
	rmd := &runstream.TFRunMetadata{}
	ts.MockStreamClient.EXPECT().AddRunMeta(gomock.Any()).DoAndReturn(func(r runstream.RunMetadata) error {
		*rmd = *r.(*runstream.TFRunMetadata)
		return nil
	})
	expectPolling(ctrl, ts)
	ts.InitTestSuite()

	if _, err := newAutoModeTrigger(autoModeAppConfig(), ts, tfc_trigger.PlanAction).TriggerTFCEvents(context.Background()); err != nil {
		t.Fatal(err)
	}
	if message != "MR [!101]: MR Title" || rmd.ChangeClass != "" {
		t.Errorf("run message = %q, class = %q, want a Manual Mode plan", message, rmd.ChangeClass)
	}
	if reqs := started(ts); len(reqs) != 0 {
		t.Errorf("expected no runner pipeline, got %+v", reqs)
	}
}

// No class takes a change to the runner's own files: the class check runs in
// the MR's own pipeline.
func TestTFCEvents_AutoModeNeverChangesTheRunner(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
	wide := strings.Replace(autoModeTargetConfig, `paths: ["**/tags.auto.tfvars.json"]`, `paths: ["**"]`, 1)
	expectMR(ctrl, ts, "tags-bot", wide, []string{autoModeTagsFile, "scripts/tfr/plan.sh"}, tagsBotCommits)
	rmd := capturePlanRun(ctrl, ts)
	expectManualModeClass(t, ts, "it changes `scripts/tfr/plan.sh`, which decides what runner pipelines run")
	ts.InitTestSuite()

	if _, err := newAutoModeTrigger(autoModeAppConfig(), ts, tfc_trigger.PlanAction).TriggerTFCEvents(context.Background()); err != nil {
		t.Fatal(err)
	}
	expectManualModePipeline(t, ts, rmd)
}

// A divergence check that cannot run blocks every workspace and puts the MR
// in Manual Mode: for a plan that is a failed class check, and an apply that
// never starts sends no run event to fall back on.
func TestTFCEvents_AutoModeDivergenceCheckFailsClosed(t *testing.T) {
	for _, action := range []tfc_trigger.TriggerAction{tfc_trigger.PlanAction, tfc_trigger.ApplyAction} {
		t.Run(action.String(), func(t *testing.T) {
			const reason = "TFBuddy could not check the target branch for changes to workspace paths"
			ctrl := gomock.NewController(t)
			ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
			ts.MockStreamClient.EXPECT().MarkAutoModeManual(
				runstream.AutoModeMRRef{VcsProvider: "gitlab", Project: ts.MetaData.ProjectNameNS, MergeRequest: 101}, reason).Return(true, nil)
			ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), 101, ts.MetaData.ProjectNameNS, gomock.Any()).Return(nil)
			expectManualModeClass(t, ts, reason)
			expectMR(ctrl, ts, "tags-bot", autoModeTargetConfig, []string{autoModeTagsFile}, tagsBotCommits)
			ts.MockGitRepo.EXPECT().GetModifiedFileNamesBetweenCommits(ts.MetaData.CommonSHA, ts.MetaData.TargetBranch).
				Return(nil, errors.New("could not diff"))
			var statuses []vcs.WorkspaceStatus
			ts.MockGitClient.EXPECT().SetWorkspaceStatus(gomock.Any(), gomock.Any()).
				DoAndReturn(func(_ context.Context, s vcs.WorkspaceStatus) error {
					statuses = append(statuses, s)
					return nil
				}).AnyTimes()
			ts.InitTestSuite()

			replanner := &fakeReplanner{}
			trigger := newAutoModeTrigger(autoModeAppConfig(), ts, action)
			trigger.SetManualModeReplanner(replanner)
			_, err := trigger.TriggerTFCEvents(context.Background())
			if !errors.Is(err, utils.ErrPermanent) {
				t.Fatalf("expected a permanent error, got %v", err)
			}
			if len(statuses) != 1 || statuses[0].State != vcs.CommitStateFailed || statuses[0].StatusPrefix != runner.StatusPrefix ||
				!strings.Contains(statuses[0].Description, "could not check the target branch") {
				t.Errorf("expected the workspace's TFR status to be blocked, got %+v", statuses)
			}
			if reqs := started(ts); len(reqs) != 0 {
				t.Errorf("nothing may run, got %+v", reqs)
			}
			if len(replanner.requests) != 1 {
				t.Errorf("re-plan requests = %+v, want one Manual Mode re-plan", replanner.requests)
			}
		})
	}
}

func TestTFCEvents_AutoModeApplyRequiresAutoMerge(t *testing.T) {
	ctrl := gomock.NewController(t)
	workspaces := autoModeWorkspaces()
	workspaces.Workspaces[0].AutoMerge = false
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: workspaces}, t)
	expectMR(ctrl, ts, "tags-bot", autoModeTargetConfig, []string{autoModeTagsFile}, tagsBotCommits)
	ts.InitTestSuite()

	_, err := newAutoModeTrigger(autoModeAppConfig(), ts, tfc_trigger.ApplyAction).TriggerTFCEvents(context.Background())
	if err == nil || !strings.Contains(err.Error(), "auto-merge") {
		t.Fatalf("an Auto Mode apply that cannot auto-merge must be refused, got %v", err)
	}
}

// An apply an approval started runs in Auto Mode or not at all: when the MR no
// longer fits a class by the time the apply decides, nothing runs.
func TestTFCEvents_AutoModeApprovalRefusesManualModeMR(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
	expectMR(ctrl, ts, "tags-bot", autoModeTargetConfig, []string{amDir + "/main.tf"}, tagsBotCommits)
	expectManualModeClass(t, ts, "fit none of tags-bot's Auto Mode classes")
	ts.InitTestSuite()

	_, err := newApprovalTrigger(autoModeAppConfig(), ts, amSHA).TriggerTFCEvents(context.Background())
	if !errors.Is(err, utils.ErrPermanent) || !strings.Contains(err.Error(), "does not run in Auto Mode") {
		t.Fatalf("expected the approval's apply to be refused, got %v", err)
	}
	if reqs := started(ts); len(reqs) != 0 {
		t.Errorf("nothing may run, got %+v", reqs)
	}
}

func TestAutoModeClassForMR(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
	expectMR(ctrl, ts, "tags-bot", autoModeTargetConfig, []string{autoModeTagsFile}, tagsBotCommits)
	// The MR whose workspace is outside the runner falls back, and TFR/class
	// says so.
	ts.MockGitClient.EXPECT().SetClassStatus(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	ts.InitTestSuite()

	deps := func(appCfg config.Config, tfc tfc_api.ApiClient) tfc_trigger.AutoModeDeps {
		return tfc_trigger.AutoModeDeps{AppCfg: appCfg, GL: ts.MockGitClient, TFC: tfc, RS: ts.MockStreamClient}
	}
	class, _, err := tfc_trigger.AutoModeClassForMR(context.Background(), deps(autoModeAppConfig(), runnerFor(ts)), ts.MetaData.ProjectNameNS, ts.MockGitMR)
	if err != nil || class != "tags" {
		t.Fatalf("AutoModeClassForMR() = %q, %v, want tags", class, err)
	}
	runnerOff := autoModeAppConfig()
	runnerOff.RunnerEnabled = false
	for name, d := range map[string]tfc_trigger.AutoModeDeps{
		"Auto Mode off":                  deps(config.C, runnerFor(ts)),
		"runner mode off":                deps(runnerOff, runnerFor(ts)),
		"no runner wired in":             deps(autoModeAppConfig(), ts.MockApiClient),
		"a workspace outside the runner": deps(autoModeAppConfig(), &fakeRunner{MockApiClient: ts.MockApiClient, locks: newMemLocks()}),
	} {
		class, _, err := tfc_trigger.AutoModeClassForMR(context.Background(), d, ts.MetaData.ProjectNameNS, ts.MockGitMR)
		if err != nil || class != tfc_trigger.ClassNone {
			t.Errorf("%s: AutoModeClassForMR() = %q, %v, want no class", name, class, err)
		}
	}
}

// An MR whose files fit a class, but which affects a workspace the class does
// not list, is a Manual Mode MR.
func TestTFCEvents_AutoModeWorkspaceOutsideClassFallsBackToManualMode(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
	narrow := strings.Replace(autoModeTargetConfig, `workspaces: ["service-*"]`, `workspaces: ["services-*"]`, 1)
	expectMR(ctrl, ts, "tags-bot", narrow, []string{autoModeTagsFile}, tagsBotCommits)
	rmd := capturePlanRun(ctrl, ts)
	expectManualModeClass(t, ts, "fit none of tags-bot's Auto Mode classes")
	ts.InitTestSuite()

	if _, err := newAutoModeTrigger(autoModeAppConfig(), ts, tfc_trigger.PlanAction).TriggerTFCEvents(context.Background()); err != nil {
		t.Fatal(err)
	}
	expectManualModePipeline(t, ts, rmd)
}

// Once an MR has fallen back to Manual Mode, it stays there: a plan that would
// fit a class gets no TFR_CLASS. This is also the plan the Manual Mode re-plan
// event runs after a fallback.
func TestTFCEvents_ManualModeIsSticky(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
	ts.MockStreamClient.EXPECT().IsAutoModeManual(runstream.AutoModeMRRef{VcsProvider: "gitlab", Project: ts.MetaData.ProjectNameNS, MergeRequest: 101}).
		Return(true, "a plan failed", nil)
	ts.MockStreamClient.EXPECT().MarkAutoModeManual(gomock.Any(), gomock.Any()).Times(0)
	ts.MockStreamClient.EXPECT().BeginClassPlans(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
	expectMR(ctrl, ts, "tags-bot", autoModeTargetConfig, []string{autoModeTagsFile}, tagsBotCommits)
	rmd := capturePlanRun(ctrl, ts)
	// A later commit of a fallen-back MR is skipped too, with the first reason.
	expectManualModeClass(t, ts, "a plan failed")
	ts.InitTestSuite()

	trigger := newRunnerTrigger(autoModeAppConfig(), ts, tfc_trigger.TFCTriggerOptions{
		Action:        tfc_trigger.PlanAction,
		TriggerSource: tfc_trigger.MergeRequestEventTrigger,
		DeliveryID:    "tfbuddy-manual-mode-replan/" + amSHA,
	})
	if _, err := trigger.TriggerTFCEvents(context.Background()); err != nil {
		t.Fatal(err)
	}
	expectManualModePipeline(t, ts, rmd)
}

// An Auto Mode author's MR that fits no class, here because of a commit by
// someone else, is marked as Manual Mode, so a force-push that drops the
// commit does not bring Auto Mode back. The first fallback says why.
func TestTFCEvents_FallbackMarksTheMRManual(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
	ts.MockStreamClient.EXPECT().MarkAutoModeManual(runstream.AutoModeMRRef{VcsProvider: "gitlab", Project: ts.MetaData.ProjectNameNS, MergeRequest: 101}, gomock.Any()).
		DoAndReturn(func(_ runstream.AutoModeMRRef, reason string) (bool, error) {
			if !strings.Contains(reason, "commit c2 was not authored and committed by tags-bot") {
				t.Errorf("unexpected reason %q", reason)
			}
			return true, nil
		})
	ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), 101, ts.MetaData.ProjectNameNS, gomock.Any()).
		DoAndReturn(func(_ context.Context, _ int, _, msg string) error {
			if !strings.Contains(msg, "now runs in Manual Mode because commit c2") || strings.Contains(msg, "planning it again") {
				t.Errorf("unexpected comment %q", msg)
			}
			return nil
		})
	commits := append(slices.Clone(tagsBotCommits), vcs.MRCommit{SHA: "c2", AuthorEmail: "someone@example.com", CommitterEmail: "someone@example.com"})
	expectMR(ctrl, ts, "tags-bot", autoModeTargetConfig, []string{autoModeTagsFile}, commits)
	rmd := capturePlanRun(ctrl, ts)
	// This plan already has no class, so nothing is planned again; TFR/class
	// says why, without blocking the merge.
	expectManualModeClass(t, ts, "commit c2 was not authored")
	ts.InitTestSuite()

	if _, err := newAutoModeTrigger(autoModeAppConfig(), ts, tfc_trigger.PlanAction).TriggerTFCEvents(context.Background()); err != nil {
		t.Fatal(err)
	}
	expectManualModePipeline(t, ts, rmd)
}

// fakeReplanner records the Manual Mode re-plans it is asked for.
type fakeReplanner struct {
	mu       sync.Mutex
	requests []string
	err      error
}

func (f *fakeReplanner) RequestManualModeReplan(_ context.Context, project string, mrIID int, commitSHA string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, fmt.Sprintf("%s!%d@%s", project, mrIID, commitSHA))
	return f.err
}

// A class plan pipeline that cannot be started puts the MR in Manual Mode,
// skips TFR/class, and asks for a plan of the head commit without the class.
// The re-plan is only requested here; it never runs inside this trigger.
func TestTFCEvents_ClassFailureAsksForAReplan(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
	runnerFor(ts).startErr = errors.New("GitLab is down")
	ref := runstream.AutoModeMRRef{VcsProvider: "gitlab", Project: ts.MetaData.ProjectNameNS, MergeRequest: 101}
	ts.MockStreamClient.EXPECT().MarkAutoModeManual(ref, "service-tfbuddy did not plan").Return(true, nil)
	// The workspace that did not plan fails its class plan.
	ts.MockStreamClient.EXPECT().RecordClassPlanResult(
		runstream.ClassPlanRef{VcsProvider: "gitlab", Project: ts.MetaData.ProjectNameNS, MergeRequest: 101, CommitSHA: amSHA},
		"service-tfbuddy", "", "delivery:delivery-1", false, false, gomock.Any()).
		DoAndReturn(func(_ runstream.ClassPlanRef, _, _, _ string, _, _ bool, detail string) (*runstream.ClassPlanState, bool, error) {
			if !strings.Contains(detail, "did not plan") || !strings.Contains(detail, "GitLab is down") {
				t.Errorf("unexpected detail %q", detail)
			}
			return nil, false, nil
		})
	expectMR(ctrl, ts, "tags-bot", autoModeTargetConfig, []string{autoModeTagsFile}, tagsBotCommits)
	ts.MockGitClient.EXPECT().CreateMergeRequestDiscussion(gomock.Any(), ts.MetaData.MRIID, ts.MetaData.ProjectNameNS, gomock.Any()).
		Return(ts.MockGitDisc, nil)
	ts.MockGitClient.EXPECT().AddMergeRequestDiscussionReply(gomock.Any(), 101, ts.MetaData.ProjectNameNS, "201", gomock.Any()).Return(nil, nil)
	var classStatuses []vcs.ClassStatus
	ts.MockGitClient.EXPECT().SetClassStatus(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, s vcs.ClassStatus) error {
			classStatuses = append(classStatuses, s)
			return nil
		}).AnyTimes()
	var comments []string
	ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), 101, ts.MetaData.ProjectNameNS, gomock.Any()).
		DoAndReturn(func(_ context.Context, _ int, _, msg string) error {
			comments = append(comments, msg)
			return nil
		}).AnyTimes()
	ts.InitTestSuite()

	replanner := &fakeReplanner{}
	trigger := newAutoModeTrigger(autoModeAppConfig(), ts, tfc_trigger.PlanAction)
	trigger.SetManualModeReplanner(replanner)
	triggered, err := trigger.TriggerTFCEvents(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(triggered.Errored) != 1 {
		t.Fatalf("expected the Auto Mode plan to fail, got %+v", triggered)
	}
	if class, ok := classVariable(onlyPipeline(t, ts)); !ok || class != "tags" {
		t.Errorf("the failed plan was an Auto Mode plan with TFR_CLASS=tags, got %q", class)
	}
	if !slices.Equal(replanner.requests, []string{"zapier/tfbuddy!101@" + amSHA}) {
		t.Errorf("re-plan requests = %q, want one for the head commit", replanner.requests)
	}
	last := classStatuses[len(classStatuses)-1]
	if last.State != vcs.CommitStateSkipped || last.Description != "Manual Mode: service-tfbuddy did not plan" {
		t.Errorf("TFR/class = %+v, want skipped with the Manual Mode reason", last)
	}
	if len(comments) != 1 || !strings.Contains(comments[0], "planning it again without a change class") {
		t.Errorf("expected one Manual Mode comment, got %q", comments)
	}
}

// Without a re-planner, the MR is told to plan it again by hand.
func TestFallBackToManualMode_NoReplanner(t *testing.T) {
	ctrl := gomock.NewController(t)
	gl := mocks.NewMockGitClient(ctrl)
	rs := mocks.NewMockStreamClient(ctrl)
	rs.EXPECT().MarkAutoModeManual(gomock.Any(), gomock.Any()).Return(true, nil)
	gl.EXPECT().SetClassStatus(gomock.Any(), gomock.Any()).Return(nil)
	var comments []string
	gl.EXPECT().CreateMergeRequestComment(gomock.Any(), 7, "zapier/x", gomock.Any()).
		DoAndReturn(func(_ context.Context, _ int, _, msg string) error {
			comments = append(comments, msg)
			return nil
		}).Times(2)

	err := tfc_trigger.FallBackToManualMode(context.Background(), tfc_trigger.AutoModeDeps{GL: gl, RS: rs}, tfc_trigger.ManualModeFallback{
		Project: "zapier/x", MergeRequestIID: 7, CommitSHA: "abc", Class: "tags", Reason: "a plan failed", Replan: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(comments[1], "Comment `tfc plan`") {
		t.Errorf("expected the MR to be told to plan again, got %q", comments)
	}
}

// A merged MR's Auto Mode state is deleted; a closed one keeps it, so that
// reopening it does not bring Auto Mode back.
func TestTriggerCleanupEvent_ForgetsAutoModeStateOnMerge(t *testing.T) {
	for _, state := range []string{"merged", "closed"} {
		t.Run(state, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
			ts.MockGitMR.EXPECT().GetState().Return(state).AnyTimes()
			if state == "merged" {
				ts.MockStreamClient.EXPECT().DeleteAutoModeMRState(runstream.AutoModeMRRef{VcsProvider: "gitlab", Project: ts.MetaData.ProjectNameNS, MergeRequest: 101})
			}
			ts.MockGitClient.EXPECT().GetMergeRequestModifiedFiles(gomock.Any(), ts.MetaData.MRIID, ts.MetaData.ProjectNameNS).
				Return([]string{autoModeTagsFile}, nil).AnyTimes()
			ts.MockGitClient.EXPECT().GetRepoFile(gomock.Any(), ts.MetaData.ProjectNameNS, ".tfbuddy.yaml", gomock.Any()).
				Return(ts.MetaData.TFBuddyConfig, nil).AnyTimes()
			ts.InitTestSuite()

			if err := newAutoModeTrigger(autoModeAppConfig(), ts, tfc_trigger.PlanAction).TriggerCleanupEvent(context.Background()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A class plan whose only workspace never starts finishes the class at once:
// TFR/class fails, and the summary comment names the workspace.
func TestTFCEvents_UnplannedWorkspaceFailsTheClass(t *testing.T) {
	ctrl := gomock.NewController(t)
	cfg := autoModeWorkspaces()
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: cfg}, t)
	ref := runstream.ClassPlanRef{VcsProvider: "gitlab", Project: ts.MetaData.ProjectNameNS, MergeRequest: 101, CommitSHA: amSHA}
	mrRef := ref.MR()
	finished := &runstream.ClassPlanState{
		VcsProvider: "gitlab", Project: ref.Project, MergeRequest: 101, CommitSHA: amSHA, Class: "tags", Finished: true,
		Workspaces: map[string]*runstream.ClassPlanWorkspace{"service-tfbuddy": {Outcome: runstream.ClassPlanFailed, Detail: "did not plan: blocked"}},
	}
	ts.MockStreamClient.EXPECT().RecordClassPlanResult(ref, "service-tfbuddy", "", "delivery:delivery-1", false, false, gomock.Any()).Return(finished, true, nil)
	// Already marked, so no comment and no re-plan: just the report.
	ts.MockStreamClient.EXPECT().IsAutoModeManual(mrRef).Return(false, "", nil).Times(1)
	ts.MockStreamClient.EXPECT().IsAutoModeManual(mrRef).Return(true, "a plan failed", nil).AnyTimes()
	ts.MockStreamClient.EXPECT().GetAutoModeSummaryNote(mrRef).Return(int64(0), nil)
	ts.MockGitClient.EXPECT().CreateMergeRequestCommentWithID(gomock.Any(), 101, ts.MetaData.ProjectNameNS, gomock.Any()).
		DoAndReturn(func(_ context.Context, _ int, _, body string) (int64, error) {
			if !strings.Contains(body, "| `service-tfbuddy` | none | failed: did not plan: blocked |") {
				t.Errorf("unexpected summary %q", body)
			}
			return 9, nil
		})
	ts.MockStreamClient.EXPECT().SetAutoModeSummaryNote(mrRef, int64(9)).Return(nil)
	expectMR(ctrl, ts, "tags-bot", autoModeTargetConfig, []string{autoModeTagsFile}, tagsBotCommits)
	// The target branch changed the workspace's paths, so it is blocked.
	ts.MockGitRepo.EXPECT().GetModifiedFileNamesBetweenCommits(ts.MetaData.CommonSHA, ts.MetaData.TargetBranch).
		Return([]string{amDir + "/main.tf"}, nil)
	var classStatuses []vcs.ClassStatus
	ts.MockGitClient.EXPECT().SetClassStatus(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, s vcs.ClassStatus) error {
			classStatuses = append(classStatuses, s)
			return nil
		}).AnyTimes()
	ts.InitTestSuite()

	triggered, err := newAutoModeTrigger(autoModeAppConfig(), ts, tfc_trigger.PlanAction).TriggerTFCEvents(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(triggered.Errored) != 1 {
		t.Fatalf("expected the workspace to be blocked, got %+v", triggered)
	}
	last := classStatuses[len(classStatuses)-1]
	if last.State != vcs.CommitStateSkipped || last.Description != "Manual Mode: a plan failed" {
		t.Errorf("TFR/class = %+v, want skipped for the Manual Mode MR", last)
	}
}

// An MR that stops fitting a class while TFBuddy decides an apply asks for a
// Manual Mode plan: the commit's plans so far carried TFR_CLASS.
func TestTFCEvents_FallbackDuringApplyAsksForAReplan(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
	ts.MockStreamClient.EXPECT().MarkAutoModeManual(gomock.Any(), gomock.Any()).Return(true, nil)
	ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), 101, ts.MetaData.ProjectNameNS, gomock.Any()).Return(nil)
	expectMR(ctrl, ts, "tags-bot", autoModeTargetConfig, []string{amDir + "/main.tf"}, tagsBotCommits)
	expectManualModeClass(t, ts, "fit none of tags-bot's Auto Mode classes")
	ts.InitTestSuite()

	replanner := &fakeReplanner{}
	trigger := newApprovalTrigger(autoModeAppConfig(), ts, amSHA)
	trigger.SetManualModeReplanner(replanner)
	if _, err := trigger.TriggerTFCEvents(context.Background()); err == nil {
		t.Fatal("an approval's apply of a Manual Mode MR must be refused")
	}
	if !slices.Equal(replanner.requests, []string{"zapier/tfbuddy!101@" + amSHA}) {
		t.Errorf("re-plan requests = %q, want one for the commit", replanner.requests)
	}
	if reqs := started(ts); len(reqs) != 0 {
		t.Errorf("nothing may run, got %+v", reqs)
	}
}

// approvedBy makes the suite's MR approved by usernames.
func approvedBy(ctrl *gomock.Controller, ts *mocks.TestSuite, usernames ...string) {
	approvals := mocks.NewMockMRApproved(ctrl)
	approvals.EXPECT().IsApproved().Return(true).AnyTimes()
	approvals.EXPECT().GetApprovers().Return(usernames).AnyTimes()
	ts.MockGitClient.EXPECT().GetMergeRequestApprovals(gomock.Any(), 101, ts.MetaData.ProjectNameNS).Return(approvals, nil).AnyTimes()
}

// An approval bot may have approved an MR before it fell back to Manual Mode, and
// as a code owner of the class files its approval alone can satisfy GitLab.
// A `tfc apply` of a fallen-back MR needs a person's approval, and then runs
// as a Manual Mode runner apply, without TFR_CLASS.
func TestTFCEvents_FallenBackApplyNeedsAPerson(t *testing.T) {
	withApprovers := strings.Replace(autoModeTargetConfig, "  classes:", "  automaticApprovers: [approver-bot]\n  classes:", 1)
	for _, tt := range []struct {
		name      string
		approvers []string
		wantRun   bool
	}{
		{name: "only the automatic approver", approvers: []string{"approver-bot"}},
		{name: "the automatic approver and the Auto Mode author", approvers: []string{"Approver-Bot", "tags-bot"}},
		{name: "no approvals", approvers: nil},
		{name: "a person too", approvers: []string{"approver-bot", "alice"}, wantRun: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
			ts.MockStreamClient.EXPECT().IsAutoModeManual(gomock.Any()).Return(true, "a plan failed", nil)
			expectMR(ctrl, ts, "tags-bot", withApprovers, []string{autoModeTagsFile}, tagsBotCommits)
			approvedBy(ctrl, ts, tt.approvers...)
			var statuses []vcs.WorkspaceStatus
			ts.MockGitClient.EXPECT().SetWorkspaceStatus(gomock.Any(), gomock.Any()).
				DoAndReturn(func(_ context.Context, s vcs.WorkspaceStatus) error {
					statuses = append(statuses, s)
					return nil
				}).AnyTimes()
			var rmd *runstream.TFRunMetadata
			if tt.wantRun {
				rmd = captureRunnerRun(ctrl, ts, runner.ActionApply)
			}
			ts.InitTestSuite()

			triggered, err := newApplyCommentTrigger(autoModeAppConfig(), ts, amSHA).TriggerTFCEvents(context.Background())
			if !tt.wantRun {
				if !errors.Is(err, utils.ErrPermanent) || !strings.Contains(err.Error(), "none of its approvals is from a person") {
					t.Fatalf("expected the apply to be refused, got %v", err)
				}
				if len(statuses) != 1 || statuses[0].State != vcs.CommitStateFailed || statuses[0].StatusPrefix != runner.StatusPrefix {
					t.Errorf("expected a failed TFR apply status, got %+v", statuses)
				}
				if reqs := started(ts); len(reqs) != 0 {
					t.Errorf("nothing may run, got %+v", reqs)
				}
				return
			}
			if err != nil || len(triggered.Errored) != 0 {
				t.Fatalf("expected the apply to run, got %v, %+v", err, triggered)
			}
			expectManualModePipeline(t, ts, rmd)
			if req := onlyPipeline(t, ts); req.Action != runner.ActionApply {
				t.Errorf("expected a runner apply, got %+v", req)
			}
		})
	}
}

// A redelivered MR event dispatches no run again: its workspace dispatch claims
// are taken. It keeps the class plans its first delivery began, and leaves
// TFR/class alone, so the runs that delivery started still decide the class.
func TestTFCEvents_RedeliveredClassPlanKeepsThePlans(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
	ref := runstream.ClassPlanRef{VcsProvider: "gitlab", Project: ts.MetaData.ProjectNameNS, MergeRequest: 101, CommitSHA: amSHA}
	ts.MockStreamClient.EXPECT().BeginClassPlans(ref, "tags", []string{"service-tfbuddy"}, "delivery:delivery-1").Return(false, nil)
	ts.MockStreamClient.EXPECT().ClaimWorkspaceDispatch(gomock.Any()).Return(false, nil)
	// The workspace was dispatched by the first delivery, so nothing is
	// recorded for it, and no status is posted.
	ts.MockStreamClient.EXPECT().RecordClassPlanResult(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
	ts.MockGitClient.EXPECT().SetClassStatus(gomock.Any(), gomock.Any()).Times(0)
	expectMR(ctrl, ts, "tags-bot", autoModeTargetConfig, []string{autoModeTagsFile}, tagsBotCommits)
	ts.InitTestSuite()

	triggered, err := newAutoModeTrigger(autoModeAppConfig(), ts, tfc_trigger.PlanAction).TriggerTFCEvents(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(triggered.Errored) != 0 || !slices.Equal(triggered.Executed, []string{"service-tfbuddy"}) {
		t.Fatalf("expected the workspace to count as dispatched, got %+v", triggered)
	}
	if reqs := started(ts); len(reqs) != 0 {
		t.Errorf("a redelivery starts no pipeline again, got %+v", reqs)
	}
}

// An approval checked for one commit never applies another: when the MR's head
// has moved on by the time the apply reads it, nothing runs.
func TestTFCEvents_AutoModeApprovalRefusesAStaleCommit(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
	ts.MockGitMR.EXPECT().GetHeadSHA().Return(amOldSHA).AnyTimes()
	expectMR(ctrl, ts, "tags-bot", autoModeTargetConfig, []string{autoModeTagsFile}, tagsBotCommits)
	// No status expectation: nothing may run, lock or report.
	ts.MockGitClient.EXPECT().SetWorkspaceStatus(gomock.Any(), gomock.Any()).Times(0)
	ts.InitTestSuite()

	_, err := newApprovalTrigger(autoModeAppConfig(), ts, amSHA).TriggerTFCEvents(context.Background())
	if !errors.Is(err, utils.ErrPermanent) || !strings.Contains(err.Error(), "the MR's head is now ef567890") {
		t.Fatalf("expected the stale approval's apply to be refused, got %v", err)
	}
	if reqs := started(ts); len(reqs) != 0 {
		t.Errorf("nothing may run, got %+v", reqs)
	}
}

// classPlans is a finished record of the head commit's tags class plans, all
// passed, with changes or without.
func classPlans(ts *mocks.TestSuite, hasChanges bool) *runstream.ClassPlanState {
	return &runstream.ClassPlanState{
		VcsProvider: "gitlab", Project: ts.MetaData.ProjectNameNS, MergeRequest: 101, CommitSHA: amSHA, Class: "tags",
		Finished: true, Reported: true, Trigger: "delivery:push-1",
		Workspaces: map[string]*runstream.ClassPlanWorkspace{
			"service-tfbuddy": {RunID: "tfr-123-400", Outcome: runstream.ClassPlanPassed, HasChanges: hasChanges},
		},
	}
}

func headClassPlanRef(ts *mocks.TestSuite) runstream.ClassPlanRef {
	return runstream.ClassPlanRef{VcsProvider: "gitlab", Project: ts.MetaData.ProjectNameNS, MergeRequest: 101, CommitSHA: amSHA}
}

// targetChanged makes the first divergence check find first changed on the
// target branch and the second one find second; nil second makes the second
// check fail.
func targetChanged(ts *mocks.TestSuite, first, second []string) {
	ts.MockGitRepo.EXPECT().GetModifiedFileNamesBetweenCommits(ts.MetaData.CommonSHA, ts.MetaData.TargetBranch).Return(first, nil)
	if second == nil {
		ts.MockGitRepo.EXPECT().GetModifiedFileNamesBetweenCommits(ts.MetaData.CommonSHA, ts.MetaData.TargetBranch).
			Return(nil, errors.New("could not diff"))
		return
	}
	ts.MockGitRepo.EXPECT().GetModifiedFileNamesBetweenCommits(ts.MetaData.CommonSHA, ts.MetaData.TargetBranch).Return(second, nil)
}

// relyOnLock marks the suite's workspace lock as relied on by another
// attempt of the MR, as a concurrent `tfc apply` does.
func relyOnLock(t *testing.T, ts *mocks.TestSuite) {
	t.Helper()
	locks := runnerFor(ts).locks
	held, rev, _ := locks.Get("zapier-test", "service-tfbuddy")
	if held == nil {
		t.Fatal("the merge did not take the lock")
	}
	relied := *held
	relied.Attempt = "another attempt"
	if ok, _ := locks.Update("zapier-test", "service-tfbuddy", relied, rev); !ok {
		t.Fatal("could not mark the lock as relied on")
	}
}

// noApplyStatus fails the test if a TFR/apply status is posted.
func noApplyStatus(t *testing.T, ts *mocks.TestSuite) {
	ts.MockGitClient.EXPECT().SetWorkspaceStatus(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, s vcs.WorkspaceStatus) error {
		if s.Action == "apply" {
			t.Errorf("a refused merge posts no TFR/apply status, got %+v", s)
		}
		return nil
	}).AnyTimes()
}

// The approval of an Auto Mode MR whose plans have changes starts the
// tfr:apply pipeline through the same runner apply path as `tfc apply`: the
// apply identity is checked, the workspace is locked for the MR, and the
// pipeline gets TFR_CLASS. Its run metadata carries the class, so a failed
// apply falls back and a successful one auto-merges.
func TestTFCEvents_AutoModeApprovalAppliesThroughTheRunner(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
	ts.MockStreamClient.EXPECT().GetClassPlans(headClassPlanRef(ts)).Return(classPlans(ts, true), nil)
	ts.MockGitClient.EXPECT().MergeMRAtSHA(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
	expectMR(ctrl, ts, "tags-bot", autoModeTargetConfig, []string{autoModeTagsFile}, tagsBotCommits)
	rmd := captureRunnerRun(ctrl, ts, runner.ActionApply)
	ts.InitTestSuite()

	triggered, err := newApprovalTrigger(autoModeAppConfig(), ts, amSHA).TriggerTFCEvents(context.Background())
	if err != nil || len(triggered.Errored) != 0 {
		t.Fatalf("expected the apply to start, got %v, %+v", err, triggered)
	}
	req := onlyPipeline(t, ts)
	if class, ok := classVariable(req); !ok || class != "tags" || !req.AutoMode || req.Action != runner.ActionApply || req.SHA != amSHA {
		t.Errorf("apply pipeline = %+v with TFR_CLASS %q, want an Auto Mode apply of the head with TFR_CLASS=tags", req, class)
	}
	if holder := runnerFor(ts).locks.holder("zapier-test", "service-tfbuddy"); holder != runner.MRHolder(ts.MetaData.ProjectNameNS, 101) {
		t.Errorf("runner lock holder = %q, want the MR", holder)
	}
	if rmd.ChangeClass != "tags" || rmd.Action != runner.ActionApply || rmd.AutoMergeGeneration != "delivery-1" {
		t.Errorf("run metadata = %+v, want an Auto Mode apply in the approval's auto-merge generation", rmd)
	}
}

// Without a separate apply identity, an Auto Mode apply is refused like any
// runner apply, and the MR falls back so a person takes it over.
func TestTFCEvents_AutoModeApprovalWithoutApplyIdentity(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
	runnerFor(ts).applyErr = runner.ErrNoApplyIdentity
	ts.MockStreamClient.EXPECT().GetClassPlans(headClassPlanRef(ts)).Return(classPlans(ts, true), nil)
	ts.MockStreamClient.EXPECT().MarkAutoModeManual(gomock.Any(), "its apply of `service-tfbuddy` could not be started").Return(true, nil)
	ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), 101, ts.MetaData.ProjectNameNS, gomock.Any()).Return(nil)
	expectManualModeClass(t, ts, "its apply of `service-tfbuddy` could not be started")
	expectMR(ctrl, ts, "tags-bot", autoModeTargetConfig, []string{autoModeTagsFile}, tagsBotCommits)
	ts.InitTestSuite()

	replanner := &fakeReplanner{}
	trigger := newApprovalTrigger(autoModeAppConfig(), ts, amSHA)
	trigger.SetManualModeReplanner(replanner)
	triggered, err := trigger.TriggerTFCEvents(context.Background())
	if err != nil || len(triggered.Errored) != 1 {
		t.Fatalf("expected the apply to be refused for its workspace, got %v, %+v", err, triggered)
	}
	if reqs := started(ts); len(reqs) != 0 {
		t.Errorf("nothing may run, got %+v", reqs)
	}
	if holder := runnerFor(ts).locks.holder("zapier-test", "service-tfbuddy"); holder != "" {
		t.Errorf("a refused apply takes no lock, got %q", holder)
	}
	if !slices.Equal(replanner.requests, []string{"zapier/tfbuddy!101@" + amSHA}) {
		t.Errorf("re-plan requests = %q, want one for the head", replanner.requests)
	}
}

// An approved Auto Mode MR whose class plans all passed without changes has
// no TFR/apply status and nothing to apply: TFBuddy merges it, at its head,
// once the runner's apply check says it is approved there. Like an apply, it
// holds the workspace's runner lock until it merges. A workspace whose lock
// the merge takes gets a skipped TFR/apply status, which replaces a pending
// one left by an earlier plan of the commit with changes; one whose lock the
// MR already held, from an apply, keeps its status.
func TestTFCEvents_AutoModeApprovalMergesAnMRWithoutChanges(t *testing.T) {
	for _, tt := range []struct {
		name        string
		heldBefore  bool
		wantSkipped int
	}{
		{name: "the merge takes the lock", wantSkipped: 1},
		{name: "the MR already holds the lock", heldBefore: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
			if tt.heldBefore {
				_, _ = runnerFor(ts).locks.Create("zapier-test", "service-tfbuddy", runner.Lock{
					Holder: runner.MRHolder(ts.MetaData.ProjectNameNS, 101), Project: ts.MetaData.ProjectNameNS, MergeRequestIID: 101, CommitSHA: amOldSHA,
					Attempt: "an earlier apply",
				})
			}
			ts.MockStreamClient.EXPECT().GetClassPlans(headClassPlanRef(ts)).Return(classPlans(ts, false), nil)
			ts.MockStreamClient.EXPECT().ClaimWorkspaceDispatch(runstream.WorkspaceDispatchClaim{
				VcsProvider: "gitlab", Project: ts.MetaData.ProjectNameNS, MergeRequest: 101, CommitSHA: amSHA,
				Action: "merge", Trigger: "delivery:delivery-1",
			}).Return(true, nil)
			var comments []string
			ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), 101, ts.MetaData.ProjectNameNS, gomock.Any()).
				DoAndReturn(func(_ context.Context, _ int, _, msg string) error {
					comments = append(comments, msg)
					return nil
				})
			var statuses []vcs.WorkspaceStatus
			ts.MockGitClient.EXPECT().SetWorkspaceStatus(gomock.Any(), gomock.Any()).
				DoAndReturn(func(_ context.Context, s vcs.WorkspaceStatus) error {
					statuses = append(statuses, s)
					return nil
				}).AnyTimes()
			ts.MockGitClient.EXPECT().MergeMRAtSHA(gomock.Any(), 101, ts.MetaData.ProjectNameNS, amSHA).Return(nil)
			// Nothing is planned or applied.
			ts.MockStreamClient.EXPECT().BeginAutoMergeApply(gomock.Any(), gomock.Any()).Times(0)
			expectMR(ctrl, ts, "tags-bot", autoModeTargetConfig, []string{autoModeTagsFile}, tagsBotCommits)
			ts.InitTestSuite()

			triggered, err := newApprovalTrigger(autoModeAppConfig(), ts, amSHA).TriggerTFCEvents(context.Background())
			if err != nil || len(triggered.Errored) != 0 || len(triggered.Executed) != 0 {
				t.Fatalf("expected the MR to merge without an apply, got %v, %+v", err, triggered)
			}
			if reqs := started(ts); len(reqs) != 0 {
				t.Errorf("nothing may run, got %+v", reqs)
			}
			if heads := runnerFor(ts).approvedHeads; !slices.Equal(heads, []string{"zapier/tfbuddy!101@" + amSHA}) {
				t.Errorf("approved-head checks = %q, want one for the head", heads)
			}
			if holder := runnerFor(ts).locks.holder("zapier-test", "service-tfbuddy"); holder != runner.MRHolder(ts.MetaData.ProjectNameNS, 101) {
				t.Errorf("runner lock holder = %q, want the MR, as for an apply", holder)
			}
			// The merge marks a lock it relies on as its own attempt's, so
			// the attempt that took it does not release it under the merge.
			if l, _, _ := runnerFor(ts).locks.Get("zapier-test", "service-tfbuddy"); l == nil || l.Attempt == "" || l.Attempt == "an earlier apply" {
				t.Errorf("runner lock = %+v, want it marked with the merge's attempt", l)
			}
			if len(comments) != 1 || !strings.Contains(comments[0], "passed without changes, so there is nothing to apply") {
				t.Errorf("expected one merge comment, got %q", comments)
			}
			var skipped int
			for _, s := range statuses {
				if s.Action != "apply" || s.State != vcs.CommitStateSkipped || s.StatusPrefix != runner.StatusPrefix ||
					s.Workspace != "service-tfbuddy" || s.CommitSHA != amSHA || !strings.Contains(s.Description, "nothing to apply") {
					t.Errorf("unexpected status %+v", s)
					continue
				}
				skipped++
			}
			if skipped != tt.wantSkipped {
				t.Errorf("skipped TFR/apply statuses = %d, want %d", skipped, tt.wantSkipped)
			}
		})
	}
}

// A refused merge releases the runner locks it took, so an MR that applies
// nothing never holds a workspace another MR waits for.
func TestTFCEvents_AutoModeRefusedMergeReleasesItsLocks(t *testing.T) {
	ctrl := gomock.NewController(t)
	workspaces := autoModeWorkspaces()
	second := *workspaces.Workspaces[0]
	second.Name = "service-tfbuddy-b"
	second.Dir = "services/api/prod/main-us-west-2"
	workspaces.Workspaces = append(workspaces.Workspaces, &second)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: workspaces}, t)
	plans := classPlans(ts, false)
	plans.Workspaces["service-tfbuddy-b"] = &runstream.ClassPlanWorkspace{RunID: "tfr-123-401", Outcome: runstream.ClassPlanPassed}
	ts.MockStreamClient.EXPECT().GetClassPlans(headClassPlanRef(ts)).Return(plans, nil)
	ts.MockStreamClient.EXPECT().ClaimWorkspaceDispatch(gomock.Any()).Return(true, nil)
	_, _ = runnerFor(ts).locks.Create("zapier-test", "service-tfbuddy-b", runner.Lock{
		Holder: runner.MRHolder(ts.MetaData.ProjectNameNS, 99), Project: ts.MetaData.ProjectNameNS, MergeRequestIID: 99,
	})
	other := mocks.NewMockDetailedMR(ctrl)
	other.EXPECT().GetState().Return("opened")
	other.EXPECT().GetWebURL().Return("https://gitlab.com/zapier/tfbuddy/-/merge_requests/99")
	ts.MockGitClient.EXPECT().GetMergeRequest(gomock.Any(), 99, ts.MetaData.ProjectNameNS).Return(other, nil)
	ts.MockGitClient.EXPECT().MergeMRAtSHA(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
	ts.MockGitClient.EXPECT().SetClassStatus(gomock.Any(), gomock.Any()).Times(0)
	ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
	twoTargetWorkspaces := strings.Replace(autoModeTargetConfig, "autoMode:", "  - name: service-tfbuddy-b\n    organization: zapier-test\nautoMode:", 1)
	expectMR(ctrl, ts, "tags-bot", twoTargetWorkspaces, []string{autoModeTagsFile}, tagsBotCommits)
	ts.InitTestSuite()

	_, err := newApprovalTrigger(autoModeAppConfig(), ts, amSHA).TriggerTFCEvents(context.Background())
	if !errors.Is(err, utils.ErrPermanent) || !strings.Contains(err.Error(), "workspace is locked by another MR!") {
		t.Fatalf("expected the merge to be refused for the held lock, got %v", err)
	}
	if holder := runnerFor(ts).locks.holder("zapier-test", "service-tfbuddy"); holder != "" {
		t.Errorf("runner lock holder of the first workspace = %q, want it released", holder)
	}
	if holder := runnerFor(ts).locks.holder("zapier-test", "service-tfbuddy-b"); holder != runner.MRHolder(ts.MetaData.ProjectNameNS, 99) {
		t.Errorf("runner lock holder of the second workspace = %q, want the other MR", holder)
	}
}

// The merge of an MR without changes is refused, and nothing is applied,
// when the runner's apply check does not pass, when another open MR holds a
// workspace's runner lock, when a redelivery of the same approval already
// merged it, when the target branch changed the workspace's paths since the
// MR's branch diverged, when a TFR/apply status cannot be written, or when
// GitLab does not merge it.
func TestTFCEvents_AutoModeMergeWithoutChangesIsRefused(t *testing.T) {
	for _, tt := range []struct {
		name string
		// setup registers what the case needs before InitTestSuite.
		setup   func(t *testing.T, ctrl *gomock.Controller, ts *mocks.TestSuite)
		wantErr string
		// wantLock is the runner lock's holder afterwards.
		wantLock string
	}{
		{
			name: "not approved at the head",
			setup: func(_ *testing.T, _ *gomock.Controller, ts *mocks.TestSuite) {
				runnerFor(ts).approvedHeadErr = fmt.Errorf("merge request !101 is %w at abcd1223: %w", runner.ErrNotApproved, runner.ErrRefused)
			},
			wantErr: "is not approved at abcd1223",
		},
		{
			// Nothing was applied, so the MR stays in Auto Mode: no
			// fallback is recorded and no TFR/class is posted.
			name: "another open MR holds the runner lock",
			setup: func(_ *testing.T, ctrl *gomock.Controller, ts *mocks.TestSuite) {
				_, _ = runnerFor(ts).locks.Create("zapier-test", "service-tfbuddy", runner.Lock{
					Holder: runner.MRHolder(ts.MetaData.ProjectNameNS, 99), Project: ts.MetaData.ProjectNameNS, MergeRequestIID: 99,
				})
				other := mocks.NewMockDetailedMR(ctrl)
				other.EXPECT().GetState().Return("opened")
				other.EXPECT().GetWebURL().Return("https://gitlab.com/zapier/tfbuddy/-/merge_requests/99")
				ts.MockGitClient.EXPECT().GetMergeRequest(gomock.Any(), 99, ts.MetaData.ProjectNameNS).Return(other, nil)
				ts.MockGitClient.EXPECT().SetClassStatus(gomock.Any(), gomock.Any()).Times(0)
				ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
			},
			wantErr:  "workspace is locked by another MR! https://gitlab.com/zapier/tfbuddy/-/merge_requests/99",
			wantLock: runner.MRHolder("zapier/tfbuddy", 99),
		},
		{
			name: "a redelivered approval",
			setup: func(_ *testing.T, _ *gomock.Controller, ts *mocks.TestSuite) {
				ts.MockStreamClient.EXPECT().ClaimWorkspaceDispatch(gomock.Any()).Return(false, nil)
			},
		},
		{
			name: "the target branch changed the workspace",
			setup: func(t *testing.T, _ *gomock.Controller, ts *mocks.TestSuite) {
				ts.MockGitRepo.EXPECT().GetModifiedFileNamesBetweenCommits(ts.MetaData.CommonSHA, ts.MetaData.TargetBranch).
					Return([]string{amDir + "/main.tf"}, nil)
				ts.MockStreamClient.EXPECT().MarkAutoModeManual(gomock.Any(), gomock.Any()).Return(true, nil)
				ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), 101, ts.MetaData.ProjectNameNS, gomock.Any()).Return(nil)
				expectManualModeClass(t, ts, "the target branch changed the paths of `service-tfbuddy`")
			},
			wantErr: "the target branch changed the paths of `service-tfbuddy`",
		},
		{
			// Another MR that held the lock merged after the first check.
			// The check runs again under the lock and releases it.
			name: "the target branch changed the workspace before the lock was taken",
			setup: func(t *testing.T, _ *gomock.Controller, ts *mocks.TestSuite) {
				targetChanged(ts, nil, []string{amDir + "/main.tf"})
				ts.MockStreamClient.EXPECT().ClaimWorkspaceDispatch(gomock.Any()).Return(true, nil)
				ts.MockStreamClient.EXPECT().MarkAutoModeManual(gomock.Any(), gomock.Any()).Return(true, nil)
				ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), 101, ts.MetaData.ProjectNameNS, gomock.Any()).Return(nil)
				expectManualModeClass(t, ts, "the target branch changed the paths of `service-tfbuddy`")
				noApplyStatus(t, ts)
			},
			wantErr: "the target branch changed the paths of `service-tfbuddy`",
		},
		{
			// A lock the MR took for an apply stays held: the apply may have
			// changed the workspace.
			name: "the target branch changed a workspace the MR applied",
			setup: func(t *testing.T, _ *gomock.Controller, ts *mocks.TestSuite) {
				_, _ = runnerFor(ts).locks.Create("zapier-test", "service-tfbuddy", runner.Lock{
					Holder: runner.MRHolder(ts.MetaData.ProjectNameNS, 101), Project: ts.MetaData.ProjectNameNS, MergeRequestIID: 101, CommitSHA: amOldSHA,
				})
				targetChanged(ts, nil, []string{amDir + "/main.tf"})
				ts.MockStreamClient.EXPECT().ClaimWorkspaceDispatch(gomock.Any()).Return(true, nil)
				ts.MockStreamClient.EXPECT().MarkAutoModeManual(gomock.Any(), gomock.Any()).Return(true, nil)
				ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), 101, ts.MetaData.ProjectNameNS, gomock.Any()).Return(nil)
				expectManualModeClass(t, ts, "the target branch changed the paths of `service-tfbuddy`")
				noApplyStatus(t, ts)
			},
			wantErr:  "the target branch changed the paths of `service-tfbuddy`",
			wantLock: runner.MRHolder("zapier/tfbuddy", 101),
		},
		{
			// The status is written again by the next approval, which
			// takes the lock again.
			name: "the skipped TFR/apply status cannot be written",
			setup: func(_ *testing.T, _ *gomock.Controller, ts *mocks.TestSuite) {
				ts.MockStreamClient.EXPECT().ClaimWorkspaceDispatch(gomock.Any()).Return(true, nil)
				ts.MockGitClient.EXPECT().SetWorkspaceStatus(gomock.Any(), gomock.Any()).Return(errors.New("GitLab is down"))
				ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
			},
			wantErr: "could not set the TFR/apply status of service-tfbuddy to skipped",
		},
		{
			// Nothing will merge, so nothing holds the workspace.
			name: "GitLab refuses the merge",
			setup: func(_ *testing.T, _ *gomock.Controller, ts *mocks.TestSuite) {
				ts.MockStreamClient.EXPECT().ClaimWorkspaceDispatch(gomock.Any()).Return(true, nil)
				// The comment follows a merge GitLab accepted.
				ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
				ts.MockGitClient.EXPECT().MergeMRAtSHA(gomock.Any(), 101, ts.MetaData.ProjectNameNS, amSHA).
					Return(fmt.Errorf("405 Method Not Allowed %w", utils.ErrPermanent))
			},
			wantErr: "could not merge this MR",
		},
		{
			// GitLab may have scheduled the merge, so the lock stays held
			// until the MR merges or closes.
			name: "the merge request fails without an answer",
			setup: func(_ *testing.T, _ *gomock.Controller, ts *mocks.TestSuite) {
				ts.MockStreamClient.EXPECT().ClaimWorkspaceDispatch(gomock.Any()).Return(true, nil)
				ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
				ts.MockGitClient.EXPECT().MergeMRAtSHA(gomock.Any(), 101, ts.MetaData.ProjectNameNS, amSHA).
					Return(errors.New("connection reset by peer"))
			},
			wantErr:  "could not merge this MR",
			wantLock: runner.MRHolder("zapier/tfbuddy", 101),
		},
		{
			// A concurrent `tfc apply` of the same MR relied on the lock
			// after the merge took it, so the refused merge leaves it held.
			name: "another attempt of the MR relied on the lock",
			setup: func(t *testing.T, _ *gomock.Controller, ts *mocks.TestSuite) {
				ts.MockGitRepo.EXPECT().GetModifiedFileNamesBetweenCommits(ts.MetaData.CommonSHA, ts.MetaData.TargetBranch).Return(nil, nil)
				ts.MockGitRepo.EXPECT().GetModifiedFileNamesBetweenCommits(ts.MetaData.CommonSHA, ts.MetaData.TargetBranch).
					DoAndReturn(func(string, string) ([]string, error) {
						relyOnLock(t, ts)
						return []string{amDir + "/main.tf"}, nil
					})
				ts.MockStreamClient.EXPECT().ClaimWorkspaceDispatch(gomock.Any()).Return(true, nil)
				ts.MockStreamClient.EXPECT().MarkAutoModeManual(gomock.Any(), gomock.Any()).Return(true, nil)
				ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), 101, ts.MetaData.ProjectNameNS, gomock.Any()).Return(nil)
				expectManualModeClass(t, ts, "the target branch changed the paths of `service-tfbuddy`")
				noApplyStatus(t, ts)
			},
			wantErr:  "the target branch changed the paths of `service-tfbuddy`",
			wantLock: runner.MRHolder("zapier/tfbuddy", 101),
		},
		{
			// A concurrent `tfc apply` of the same MR relied on the lock
			// before the statuses were written: its apply may be running.
			name: "another attempt relied on the lock before the statuses",
			setup: func(t *testing.T, _ *gomock.Controller, ts *mocks.TestSuite) {
				ts.MockGitRepo.EXPECT().GetModifiedFileNamesBetweenCommits(ts.MetaData.CommonSHA, ts.MetaData.TargetBranch).Return(nil, nil)
				ts.MockGitRepo.EXPECT().GetModifiedFileNamesBetweenCommits(ts.MetaData.CommonSHA, ts.MetaData.TargetBranch).
					DoAndReturn(func(string, string) ([]string, error) {
						relyOnLock(t, ts)
						return nil, nil
					})
				ts.MockStreamClient.EXPECT().ClaimWorkspaceDispatch(gomock.Any()).Return(true, nil)
				ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
				noApplyStatus(t, ts)
			},
			wantErr:  "relied on the runner lock of service-tfbuddy since this merge took it",
			wantLock: runner.MRHolder("zapier/tfbuddy", 101),
		},
		{
			// It relied on the lock while the statuses were written: the
			// merge is not requested.
			name: "another attempt relied on the lock before the merge",
			setup: func(t *testing.T, _ *gomock.Controller, ts *mocks.TestSuite) {
				ts.MockStreamClient.EXPECT().ClaimWorkspaceDispatch(gomock.Any()).Return(true, nil)
				ts.MockGitClient.EXPECT().SetWorkspaceStatus(gomock.Any(), gomock.Any()).
					DoAndReturn(func(context.Context, vcs.WorkspaceStatus) error {
						relyOnLock(t, ts)
						return nil
					})
				ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
			},
			wantErr:  "relied on the runner lock of service-tfbuddy since this merge took it",
			wantLock: runner.MRHolder("zapier/tfbuddy", 101),
		},
		{
			name: "the divergence check under the lock fails",
			setup: func(t *testing.T, _ *gomock.Controller, ts *mocks.TestSuite) {
				targetChanged(ts, nil, nil)
				ts.MockStreamClient.EXPECT().ClaimWorkspaceDispatch(gomock.Any()).Return(true, nil)
				ts.MockStreamClient.EXPECT().MarkAutoModeManual(gomock.Any(), "TFBuddy could not check the target branch for changes to workspace paths").Return(true, nil)
				ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), 101, ts.MetaData.ProjectNameNS, gomock.Any()).Return(nil)
				expectManualModeClass(t, ts, "could not check the target branch")
				noApplyStatus(t, ts)
			},
			wantErr: "could not check the target branch",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
			ts.MockStreamClient.EXPECT().GetClassPlans(headClassPlanRef(ts)).Return(classPlans(ts, false), nil)
			ts.MockGitClient.EXPECT().MergeMRAtSHA(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
			tt.setup(t, ctrl, ts)
			expectMR(ctrl, ts, "tags-bot", autoModeTargetConfig, []string{autoModeTagsFile}, tagsBotCommits)
			ts.InitTestSuite()

			replanner := &fakeReplanner{}
			trigger := newApprovalTrigger(autoModeAppConfig(), ts, amSHA)
			trigger.SetManualModeReplanner(replanner)
			_, err := trigger.TriggerTFCEvents(context.Background())
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("expected nothing to happen, got %v", err)
			case tt.wantErr != "" && (!errors.Is(err, utils.ErrPermanent) || !strings.Contains(err.Error(), tt.wantErr)):
				t.Fatalf("expected the merge to be refused with %q, got %v", tt.wantErr, err)
			}
			if reqs := started(ts); len(reqs) != 0 {
				t.Errorf("nothing may run, got %+v", reqs)
			}
			if holder := runnerFor(ts).locks.holder("zapier-test", "service-tfbuddy"); holder != tt.wantLock {
				t.Errorf("runner lock holder = %q, want %q", holder, tt.wantLock)
			}
		})
	}
}

// An Auto Mode apply that TFBuddy cannot start for a workspace sends no run
// event, so the trigger itself falls back: a retry must be a Manual Mode
// apply, which needs a person's approval.
func TestTFCEvents_AutoModeApplyThatCannotStartFallsBack(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
	runnerFor(ts).startErr = errors.New("GitLab is down")
	mrRef := runstream.AutoModeMRRef{VcsProvider: "gitlab", Project: ts.MetaData.ProjectNameNS, MergeRequest: 101}
	ts.MockStreamClient.EXPECT().MarkAutoModeManual(mrRef, "its apply of `service-tfbuddy` could not be started").Return(true, nil)
	expectMR(ctrl, ts, "tags-bot", autoModeTargetConfig, []string{autoModeTagsFile}, tagsBotCommits)
	ts.MockGitClient.EXPECT().CreateMergeRequestDiscussion(gomock.Any(), ts.MetaData.MRIID, ts.MetaData.ProjectNameNS, gomock.Any()).
		Return(ts.MockGitDisc, nil)
	ts.MockGitClient.EXPECT().AddMergeRequestDiscussionReply(gomock.Any(), 101, ts.MetaData.ProjectNameNS, "201", gomock.Any()).Return(nil, nil)
	expectManualModeClass(t, ts, "its apply of `service-tfbuddy` could not be started")
	var comments []string
	ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), 101, ts.MetaData.ProjectNameNS, gomock.Any()).
		DoAndReturn(func(_ context.Context, _ int, _, msg string) error {
			comments = append(comments, msg)
			return nil
		}).AnyTimes()
	ts.InitTestSuite()

	replanner := &fakeReplanner{}
	trigger := newAutoModeTrigger(autoModeAppConfig(), ts, tfc_trigger.ApplyAction)
	trigger.SetManualModeReplanner(replanner)
	triggered, err := trigger.TriggerTFCEvents(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(triggered.Errored) != 1 {
		t.Fatalf("expected the apply to fail to start, got %+v", triggered)
	}
	if !slices.Equal(replanner.requests, []string{"zapier/tfbuddy!101@" + amSHA}) {
		t.Errorf("re-plan requests = %q, want one for the commit", replanner.requests)
	}
	if len(comments) != 1 || !strings.Contains(comments[0], "now runs in Manual Mode because its apply of `service-tfbuddy` could not be started") {
		t.Errorf("expected one Manual Mode comment, got %q", comments)
	}
}

// An Auto Mode apply that stops before it starts any workspace's apply sends
// no run event either, so the trigger falls back: a retry must be a Manual
// Mode apply, which needs a person's approval.
func TestTFCEvents_AutoModeApplyThatStopsBeforeDispatchFallsBack(t *testing.T) {
	for _, tt := range []struct {
		name   string
		reason string
		// fail makes the step fail, before InitTestSuite.
		fail func(ts *mocks.TestSuite)
	}{
		{
			name:   "clone",
			reason: "TFBuddy could not clone the repository",
			fail: func(ts *mocks.TestSuite) {
				ts.MockGitClient.EXPECT().CloneMergeRequest(gomock.Any(), ts.MetaData.ProjectNameNS, gomock.Any(), gomock.Any()).
					Return(nil, errors.New("git: timeout"))
			},
		},
		{
			name:   "auto-merge state",
			reason: "TFBuddy could not initialize its auto-merge state",
			fail: func(ts *mocks.TestSuite) {
				ts.MockStreamClient.EXPECT().EnsureAutoMergeState(gomock.Any()).Return(errors.New("nats: timeout"))
			},
		},
		{
			name:   "apply generation",
			reason: "TFBuddy could not initialize its apply generation",
			fail: func(ts *mocks.TestSuite) {
				ts.MockStreamClient.EXPECT().BeginAutoMergeApply(gomock.Any(), gomock.Any()).Return(errors.New("nats: timeout"))
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
			ts.MockStreamClient.EXPECT().GetClassPlans(headClassPlanRef(ts)).Return(classPlans(ts, true), nil).AnyTimes()
			ts.MockStreamClient.EXPECT().MarkAutoModeManual(
				runstream.AutoModeMRRef{VcsProvider: "gitlab", Project: ts.MetaData.ProjectNameNS, MergeRequest: 101}, tt.reason).Return(true, nil)
			ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), 101, ts.MetaData.ProjectNameNS, gomock.Any()).Return(nil)
			expectManualModeClass(t, ts, tt.reason)
			tt.fail(ts)
			expectMR(ctrl, ts, "tags-bot", autoModeTargetConfig, []string{autoModeTagsFile}, tagsBotCommits)
			ts.InitTestSuite()

			replanner := &fakeReplanner{}
			trigger := newApprovalTrigger(autoModeAppConfig(), ts, amSHA)
			trigger.SetManualModeReplanner(replanner)
			if _, err := trigger.TriggerTFCEvents(context.Background()); err == nil {
				t.Fatal("expected the apply to stop")
			}
			if reqs := started(ts); len(reqs) != 0 {
				t.Errorf("nothing may run, got %+v", reqs)
			}
			if !slices.Equal(replanner.requests, []string{"zapier/tfbuddy!101@" + amSHA}) {
				t.Errorf("re-plan requests = %q, want one for the head", replanner.requests)
			}
		})
	}
}

// An MR that fell back to Manual Mode stays there when it is retargeted to a
// branch that has no Auto Mode: `tfc apply` still needs a person's approval.
func TestTFCEvents_RetargetedFallenBackMRNeedsAPerson(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
	a := mocks.NewMockMRAuthor(ctrl)
	a.EXPECT().GetUsername().Return("tags-bot").AnyTimes()
	ts.MockGitMR.EXPECT().GetAuthor().Return(a).AnyTimes()
	ts.MockGitMR.EXPECT().GetHeadSHA().Return(amSHA).AnyTimes()
	defaultBranch(ctrl, ts.MockGitClient, "trunk")
	withApprovers := strings.Replace(autoModeTargetConfig, "  classes:", "  automaticApprovers: [approver-bot]\n  classes:", 1)
	ts.MockGitClient.EXPECT().GetRepoFile(gomock.Any(), ts.MetaData.ProjectNameNS, ".tfbuddy.yaml", "trunk").Return([]byte(withApprovers), nil).AnyTimes()
	ts.MockStreamClient.EXPECT().IsAutoModeManual(gomock.Any()).Return(true, "a plan failed", nil)
	approvedBy(ctrl, ts, "approver-bot")
	ts.MockGitClient.EXPECT().SetWorkspaceStatus(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	ts.InitTestSuite()

	_, err := newApplyCommentTrigger(autoModeAppConfig(), ts, amSHA).TriggerTFCEvents(context.Background())
	if !errors.Is(err, utils.ErrPermanent) || !strings.Contains(err.Error(), "none of its approvals is from a person") {
		t.Fatalf("expected the retargeted MR's apply to be refused, got %v", err)
	}
	if reqs := started(ts); len(reqs) != 0 {
		t.Errorf("nothing may run, got %+v", reqs)
	}
}

// The class is decided from the MR's current changes, which are its head's.
// A trigger for an older commit, such as a delayed push event, must not run
// that commit with the head's class.
func TestTFCEvents_AutoModeRefusesAnOldCommit(t *testing.T) {
	for _, action := range []tfc_trigger.TriggerAction{tfc_trigger.PlanAction, tfc_trigger.ApplyAction} {
		t.Run(action.String(), func(t *testing.T) {
			ctrl := gomock.NewController(t)
			ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
			ts.MockGitMR.EXPECT().GetHeadSHA().Return(amOldSHA).AnyTimes()
			expectMR(ctrl, ts, "tags-bot", autoModeTargetConfig, []string{autoModeTagsFile}, tagsBotCommits)
			ts.MockGitClient.EXPECT().SetWorkspaceStatus(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
			ts.MockStreamClient.EXPECT().BeginClassPlans(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
			ts.InitTestSuite()

			_, err := newAutoModeTrigger(autoModeAppConfig(), ts, action).TriggerTFCEvents(context.Background())
			if !errors.Is(err, utils.ErrPermanent) || !strings.Contains(err.Error(), "the MR's head is now ef567890") {
				t.Fatalf("expected the old commit to be refused, got %v", err)
			}
			if reqs := started(ts); len(reqs) != 0 {
				t.Errorf("nothing may run, got %+v", reqs)
			}
		})
	}
}

// A redelivered MR event whose first delivery finished the class without
// reporting it, because no workspace started, reports it: no run event will.
// A report that fails again is retried. (Had the first delivery recorded its
// fallback, the redelivery would plan in Manual Mode, which sets TFR/class
// to skipped by itself.)
func TestTFCEvents_RedeliveryReportsAnUnreportedClass(t *testing.T) {
	for _, statusFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("status write fails %v", statusFails), func(t *testing.T) {
			ctrl := gomock.NewController(t)
			ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
			ref := headClassPlanRef(ts)
			finished := &runstream.ClassPlanState{
				VcsProvider: "gitlab", Project: ref.Project, MergeRequest: 101, CommitSHA: amSHA, Class: "tags",
				Finished: true, Trigger: "delivery:delivery-1",
				Workspaces: map[string]*runstream.ClassPlanWorkspace{"service-tfbuddy": {Outcome: runstream.ClassPlanFailed, Detail: "did not plan: GitLab is down"}},
			}
			ts.MockStreamClient.EXPECT().BeginClassPlans(ref, "tags", []string{"service-tfbuddy"}, "delivery:delivery-1").Return(false, nil)
			ts.MockStreamClient.EXPECT().ClaimWorkspaceDispatch(gomock.Any()).Return(false, nil)
			// Once to find the unreported class, once by the report itself.
			ts.MockStreamClient.EXPECT().GetClassPlans(ref).Return(finished, nil).Times(2)
			ts.MockStreamClient.EXPECT().IsAutoModeManual(gomock.Any()).Return(false, "", nil).AnyTimes()
			var statusErr error
			if statusFails {
				statusErr = errors.New("502 Bad Gateway")
			} else {
				ts.MockStreamClient.EXPECT().GetAutoModeSummaryNote(ref.MR()).Return(int64(9), nil)
				ts.MockGitClient.EXPECT().UpdateMergeRequestComment(gomock.Any(), 101, int64(9), ts.MetaData.ProjectNameNS, gomock.Any()).Return(nil)
				ts.MockStreamClient.EXPECT().MarkClassPlansReported(ref, "delivery:delivery-1").Return(nil)
			}
			ts.MockGitClient.EXPECT().SetClassStatus(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, s vcs.ClassStatus) error {
				if s.State != vcs.CommitStateFailed || !strings.Contains(s.Description, "service-tfbuddy did not pass") {
					t.Errorf("TFR/class = %+v, want failed for the workspace that did not plan", s)
				}
				return statusErr
			})
			expectMR(ctrl, ts, "tags-bot", autoModeTargetConfig, []string{autoModeTagsFile}, tagsBotCommits)
			ts.InitTestSuite()

			_, err := newAutoModeTrigger(autoModeAppConfig(), ts, tfc_trigger.PlanAction).TriggerTFCEvents(context.Background())
			if statusFails {
				if err == nil || errors.Is(err, utils.ErrPermanent) {
					t.Fatalf("a report that failed must be retried, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A Manual Mode mark NATS does not record at once is retried before the
// fallback gives up: some callers have no later event to retry it.
func TestFallBackToManualMode_RetriesTheMark(t *testing.T) {
	ctrl := gomock.NewController(t)
	gl := mocks.NewMockGitClient(ctrl)
	rs := mocks.NewMockStreamClient(ctrl)
	gomock.InOrder(
		rs.EXPECT().MarkAutoModeManual(gomock.Any(), "a plan failed").Return(false, errors.New("nats: timeout")),
		rs.EXPECT().MarkAutoModeManual(gomock.Any(), "a plan failed").Return(true, nil),
	)
	gl.EXPECT().SetClassStatus(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, s vcs.ClassStatus) error {
		if s.State != vcs.CommitStateSkipped {
			t.Errorf("TFR/class = %+v, want skipped", s)
		}
		return nil
	})
	gl.EXPECT().CreateMergeRequestComment(gomock.Any(), 7, "zapier/x", gomock.Any()).Return(nil)

	err := tfc_trigger.FallBackToManualMode(context.Background(), tfc_trigger.AutoModeDeps{GL: gl, RS: rs}, tfc_trigger.ManualModeFallback{
		Project: "zapier/x", MergeRequestIID: 7, CommitSHA: "abc", Class: "tags", Reason: "a plan failed",
	})
	if err != nil {
		t.Fatal(err)
	}
}

// An MR that fell back while its author was an Auto Mode author keeps the
// fallback when the author is later removed from the config: its apply still
// needs a person's approval, and with no Auto Mode config left to tell
// automatic approvers apart, it is refused.
func TestTFCEvents_FallbackOfARemovedAuthorNeedsAPerson(t *testing.T) {
	withoutAuthor := strings.Replace(autoModeTargetConfig, "username: tags-bot", "username: other-bot", 1)
	withoutAuthor = strings.Replace(withoutAuthor, "  classes:", "  automaticApprovers: [approver-bot]\n  classes:", 1)
	for _, tt := range []struct {
		name, config, wantErr string
	}{
		{name: "author removed", config: withoutAuthor, wantErr: "none of its approvals is from a person"},
		{name: "Auto Mode config removed", config: "workspaces:\n  - name: service-tfbuddy\n", wantErr: "no longer has an Auto Mode config"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
			ts.MockStreamClient.EXPECT().IsAutoModeManual(runstream.AutoModeMRRef{VcsProvider: "gitlab", Project: ts.MetaData.ProjectNameNS, MergeRequest: 101}).
				Return(true, "a plan failed", nil)
			expectMR(ctrl, ts, "tags-bot", tt.config, []string{autoModeTagsFile}, nil)
			approvedBy(ctrl, ts, "approver-bot")
			ts.MockGitClient.EXPECT().SetWorkspaceStatus(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
			ts.InitTestSuite()

			_, err := newApplyCommentTrigger(autoModeAppConfig(), ts, amSHA).TriggerTFCEvents(context.Background())
			if !errors.Is(err, utils.ErrPermanent) || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("expected the apply to be refused with %q, got %v", tt.wantErr, err)
			}
			if reqs := started(ts); len(reqs) != 0 {
				t.Errorf("nothing may run, got %+v", reqs)
			}
		})
	}
}

// An Auto Mode author's fallen-back MR is still pushed to by automation, so
// its Manual Mode apply refuses a commit that is no longer the head: the
// approvals are the head's.
func TestTFCEvents_FallenBackApplyRefusesAnOlderCommit(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
	ts.MockGitMR.EXPECT().GetHeadSHA().Return(amSHA).AnyTimes()
	ts.MockStreamClient.EXPECT().IsAutoModeManual(gomock.Any()).Return(true, "a plan failed", nil)
	expectMR(ctrl, ts, "tags-bot", autoModeTargetConfig, []string{autoModeTagsFile}, tagsBotCommits)
	approvedBy(ctrl, ts, "alice")
	ts.MockGitClient.EXPECT().SetWorkspaceStatus(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	ts.InitTestSuite()

	_, err := newApplyCommentTrigger(autoModeAppConfig(), ts, amOldSHA).TriggerTFCEvents(context.Background())
	if !errors.Is(err, utils.ErrPermanent) || !strings.Contains(err.Error(), "the MR's head is now abcd1223") {
		t.Fatalf("expected the older commit to be refused, got %v", err)
	}
	if reqs := started(ts); len(reqs) != 0 {
		t.Errorf("nothing may run, got %+v", reqs)
	}
}

// The plans of an MR that fell back while its author was an Auto Mode author
// stay Manual Mode plans after the author is removed from the config, and
// TFR/class says why. A mark that cannot be read does not block a plan.
func TestTFCEvents_FallbackOfARemovedAuthorPlansWithoutAClass(t *testing.T) {
	withoutAuthor := strings.Replace(autoModeTargetConfig, "username: tags-bot", "username: other-bot", 1)
	for _, tt := range []struct {
		name    string
		readErr error
	}{
		{name: "fallback recorded"},
		{name: "fallback unreadable", readErr: errors.New("nats: timeout")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
			ts.MockStreamClient.EXPECT().IsAutoModeManual(runstream.AutoModeMRRef{VcsProvider: "gitlab", Project: ts.MetaData.ProjectNameNS, MergeRequest: 101}).
				Return(tt.readErr == nil, "a plan failed", tt.readErr)
			if tt.readErr == nil {
				expectManualModeClass(t, ts, "a plan failed")
			}
			expectMR(ctrl, ts, "tags-bot", withoutAuthor, []string{autoModeTagsFile}, nil)
			rmd := capturePlanRun(ctrl, ts)
			ts.InitTestSuite()

			if _, err := newAutoModeTrigger(autoModeAppConfig(), ts, tfc_trigger.PlanAction).TriggerTFCEvents(context.Background()); err != nil {
				t.Fatal(err)
			}
			expectManualModePipeline(t, ts, rmd)
		})
	}
}

// renovateTargetConfig is a target branch whose Renovate class takes only
// version bumps, and needs a lock file in every workspace's directory.
const renovateTargetConfig = `
workspaces:
  - name: service-tfbuddy
    organization: zapier-test
autoMode:
  authors:
    - username: renovate-bot
      commitEmails: [bot@example.com]
  classes:
    - name: renovate-safe-plan
      authors: [renovate-bot]
      paths: ["**/*.tf", "**/.terraform.lock.hcl"]
      workspaces: ["service-*"]
      allowedChanges: ["module.*.source", "module.*.version", "terraform.required_providers.*.version"]
      requiredFiles: [".terraform.lock.hcl"]
`

const renovateBaseTF = `
terraform {
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.0"
    }
  }
}

module "vpc" {
  source  = "registry.example.com/net/vpc/aws"
  version = "1.2.3"
}

resource "aws_s3_bucket" "logs" {
  bucket = "logs"
  lifecycle {
    prevent_destroy = true
  }
}
`

var renovateCommits = []vcs.MRCommit{{SHA: "c1", AuthorEmail: "bot@example.com", CommitterEmail: "bot@example.com"}}

// A class with allowedChanges takes only the Terraform changes they allow,
// compared block by block and attribute by attribute; anything else, such as
// a change that weakens later plans while planning nothing today, falls back
// to Manual Mode and says which file and address. A class with requiredFiles
// needs them in every affected workspace's directory.
func TestTFCEvents_AllowedChangesAndRequiredFiles(t *testing.T) {
	withoutChecks := strings.Replace(strings.Replace(renovateTargetConfig,
		"      allowedChanges: [\"module.*.source\", \"module.*.version\", \"terraform.required_providers.*.version\"]\n", "", 1),
		"      requiredFiles: [\".terraform.lock.hcl\"]\n", "", 1)
	mainTF := vcs.ChangedFile{OldPath: amDir + "/main.tf", NewPath: amDir + "/main.tf"}
	lockFile := vcs.ChangedFile{OldPath: amDir + "/.terraform.lock.hcl", NewPath: amDir + "/.terraform.lock.hcl"}
	for _, tt := range []struct {
		name   string
		config string
		head   string
		files  []vcs.ChangedFile
		noLock bool
		// wantReason is empty when the MR fits the class.
		wantReason string
	}{
		{name: "a module version bump", head: strings.Replace(renovateBaseTF, `"1.2.3"`, `"1.3.0"`, 1)},
		{name: "a provider version bump and its lock file", head: strings.Replace(renovateBaseTF, `"~> 5.0"`, `"~> 6.0"`, 1),
			files: []vcs.ChangedFile{mainTF, lockFile}},
		{name: "a comment", head: strings.Replace(renovateBaseTF, `bucket = "logs"`, "bucket = \"logs\" # access logs", 1)},
		{name: "ignore_changes = all", head: strings.Replace(renovateBaseTF, "prevent_destroy = true", "prevent_destroy = true\n    ignore_changes = all", 1),
			wantReason: "but it adds `resource.aws_s3_bucket.logs.lifecycle.ignore_changes` in `" + amDir + "/main.tf`, which the class does not allow"},
		{name: "removing prevent_destroy", head: strings.Replace(renovateBaseTF, "prevent_destroy = true", "", 1),
			wantReason: "but it removes `resource.aws_s3_bucket.logs.lifecycle.prevent_destroy` in `" + amDir + "/main.tf`"},
		{name: `adding data "external"`, head: renovateBaseTF + "\ndata \"external\" \"x\" {\n  program = [\"sh\"]\n}\n",
			wantReason: "but it adds the block `data.external.x` in `" + amDir + "/main.tf`"},
		{name: "a new file", head: renovateBaseTF,
			files:      []vcs.ChangedFile{{OldPath: amDir + "/extra.tf", NewPath: amDir + "/extra.tf", New: true}},
			wantReason: "but it adds the file `" + amDir + "/extra.tf`"},
		{name: "a missing lock file", head: strings.Replace(renovateBaseTF, `"1.2.3"`, `"1.3.0"`, 1), noLock: true,
			wantReason: "but workspace service-tfbuddy has no `" + amDir + "/.terraform.lock.hcl` at commit abcd1223"},
		{name: "a parse error", head: renovateBaseTF + "\nresource \"x\" {\n",
			wantReason: "but it changes `" + amDir + "/main.tf`, which cannot be parsed"},
		{name: "a class without either field is unchanged", config: withoutChecks,
			head: strings.Replace(renovateBaseTF, "prevent_destroy = true", "prevent_destroy = true\n    ignore_changes = all", 1)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
			config := tt.config
			if config == "" {
				config = renovateTargetConfig
			}
			files := tt.files
			if files == nil {
				files = []vcs.ChangedFile{mainTF}
			}
			paths := make([]string, 0, len(files))
			for _, f := range files {
				paths = append(paths, f.NewPath)
			}
			// One snapshot of the diff decides the workspaces and the class,
			// with or without allowedChanges and requiredFiles.
			var reads int
			ts.MockGitClient.EXPECT().GetMergeRequestChanges(gomock.Any(), 101, ts.MetaData.ProjectNameNS).
				DoAndReturn(func(context.Context, int, string) (*vcs.MRChanges, error) {
					reads++
					return &vcs.MRChanges{BaseSHA: "base1", HeadSHA: amSHA, Files: files}, nil
				}).AnyTimes()
			t.Cleanup(func() {
				if reads != 1 {
					t.Errorf("the MR's diff was read %d times, want once", reads)
				}
			})
			if tt.config == "" {
				var lockErr error
				if tt.noLock {
					lockErr = utils.CreatePermanentError(errors.New("404 File Not Found"))
				}
				ts.MockGitClient.EXPECT().GetRepoFile(gomock.Any(), ts.MetaData.ProjectNameNS, amDir+"/.terraform.lock.hcl", amSHA).
					Return([]byte("# lock"), lockErr).MaxTimes(1)
				ts.MockGitClient.EXPECT().GetRepoFile(gomock.Any(), ts.MetaData.ProjectNameNS, amDir+"/main.tf", "base1").Return([]byte(renovateBaseTF), nil).AnyTimes()
				ts.MockGitClient.EXPECT().GetRepoFile(gomock.Any(), ts.MetaData.ProjectNameNS, amDir+"/main.tf", amSHA).Return([]byte(tt.head), nil).AnyTimes()
			}
			if tt.wantReason != "" {
				expectManualModeClass(t, ts, tt.wantReason)
			} else {
				ts.MockGitClient.EXPECT().SetClassStatus(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
			}
			expectMR(ctrl, ts, "renovate-bot", config, paths, renovateCommits)
			capturePlanRun(ctrl, ts)
			ts.InitTestSuite()

			if _, err := newAutoModeTrigger(autoModeAppConfig(), ts, tfc_trigger.PlanAction).TriggerTFCEvents(context.Background()); err != nil {
				t.Fatal(err)
			}
			wantClass := tt.wantReason == ""
			class, gotClass := classVariable(onlyPipeline(t, ts))
			if gotClass != wantClass || (wantClass && class != "renovate-safe-plan") {
				t.Errorf("TFR_CLASS = %q (%v), want renovate-safe-plan %v", class, gotClass, wantClass)
			}
		})
	}
}

// A diff GitLab has not updated for the commit yet is never used: it names
// another commit's files, and so other workspaces and class paths. The
// snapshot is read again until its head is the commit, and that snapshot
// decides the workspaces and the class. The unchecked file list is not read.
func TestTFCEvents_AutoModeStaleDiffIsReadAgainThenUsed(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
	// The stale diff fits the class; the head's also changes main.tf, which
	// the class paths do not allow.
	stale := headChanges([]string{autoModeTagsFile})
	stale.HeadSHA = amOldSHA
	fresh := headChanges([]string{autoModeTagsFile, amDir + "/main.tf"})
	var reads int
	ts.MockGitClient.EXPECT().GetMergeRequestChanges(gomock.Any(), 101, ts.MetaData.ProjectNameNS).
		DoAndReturn(func(context.Context, int, string) (*vcs.MRChanges, error) {
			reads++
			if reads < 3 {
				return stale, nil
			}
			return fresh, nil
		}).AnyTimes()
	ts.MockGitClient.EXPECT().GetMergeRequestModifiedFiles(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
	expectManualModeClass(t, ts, "fit none of tags-bot's Auto Mode classes")
	expectMR(ctrl, ts, "tags-bot", autoModeTargetConfig, nil, tagsBotCommits)
	rmd := capturePlanRun(ctrl, ts)
	ts.InitTestSuite()

	if _, err := newAutoModeTrigger(autoModeAppConfig(), ts, tfc_trigger.PlanAction).TriggerTFCEvents(context.Background()); err != nil {
		t.Fatal(err)
	}
	if reads != 3 {
		t.Errorf("the MR's diff was read %d times, want until it was the head's", reads)
	}
	expectManualModePipeline(t, ts, rmd)
}

// The class is never decided from workspaces found without the checked
// snapshot, for example when the Auto Mode config could not be read before
// workspace discovery but could be read afterwards: nothing is decided.
func TestTFCEvents_AutoModeNeverDecidesFromAnUncheckedDiff(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
	ts.MockGitClient.EXPECT().GetRepoFile(gomock.Any(), ts.MetaData.ProjectNameNS, ".tfbuddy.yaml", ts.MetaData.TargetBranch).
		Return(nil, errors.New("GitLab is slow"))
	var writes []string
	ts.MockGitClient.EXPECT().SetClassStatus(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, s vcs.ClassStatus) error {
		writes = append(writes, "class")
		return nil
	}).AnyTimes()
	ts.MockStreamClient.EXPECT().MarkAutoModeManual(gomock.Any(), gomock.Any()).DoAndReturn(func(runstream.AutoModeMRRef, string) (bool, error) {
		writes = append(writes, "manual")
		return true, nil
	}).AnyTimes()
	expectMR(ctrl, ts, "tags-bot", autoModeTargetConfig, []string{autoModeTagsFile}, tagsBotCommits)
	ts.InitTestSuite()

	_, err := newAutoModeTrigger(autoModeAppConfig(), ts, tfc_trigger.PlanAction).TriggerTFCEvents(context.Background())
	if err == nil || !strings.Contains(err.Error(), "its workspaces were not found from a diff checked to be the commit's") {
		t.Fatalf("expected the class to be left undecided, got %v", err)
	}
	if len(writes) != 0 {
		t.Errorf("an unchecked diff decided %q, want nothing", writes)
	}
	if reqs := started(ts); len(reqs) != 0 {
		t.Errorf("nothing may run, got %+v", reqs)
	}
}

// A renamed file counts at its old path too, as in the MR's file list: a file
// moved out of `.gitlab/` into a class path changes `.gitlab/`, so the MR
// does not run in Auto Mode.
func TestTFCEvents_AutoModeSeesARenamesOldPath(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
	ts.MockGitClient.EXPECT().GetMergeRequestChanges(gomock.Any(), 101, ts.MetaData.ProjectNameNS).Return(&vcs.MRChanges{
		BaseSHA: "base1", HeadSHA: amSHA,
		Files: []vcs.ChangedFile{{OldPath: ".gitlab/review.yml", NewPath: autoModeTagsFile, Renamed: true}},
	}, nil).AnyTimes()
	expectManualModeClass(t, ts, ".gitlab/review.yml")
	expectMR(ctrl, ts, "tags-bot", autoModeTargetConfig, nil, tagsBotCommits)
	rmd := capturePlanRun(ctrl, ts)
	ts.InitTestSuite()

	if _, err := newAutoModeTrigger(autoModeAppConfig(), ts, tfc_trigger.PlanAction).TriggerTFCEvents(context.Background()); err != nil {
		t.Fatal(err)
	}
	expectManualModePipeline(t, ts, rmd)
}

// A diff that stays stale decides nothing: no workspace is planned, no class
// or Manual Mode is recorded, no status is posted, and the error is not
// permanent, so the MR's event is handled again later.
func TestTFCEvents_AutoModeStaleDiffDecidesNothing(t *testing.T) {
	for _, action := range []tfc_trigger.TriggerAction{tfc_trigger.PlanAction, tfc_trigger.ApplyAction} {
		t.Run(action.String(), func(t *testing.T) {
			ctrl := gomock.NewController(t)
			ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
			stale := headChanges([]string{autoModeTagsFile})
			stale.HeadSHA = amOldSHA
			var reads int
			ts.MockGitClient.EXPECT().GetMergeRequestChanges(gomock.Any(), 101, ts.MetaData.ProjectNameNS).
				DoAndReturn(func(context.Context, int, string) (*vcs.MRChanges, error) {
					reads++
					return stale, nil
				}).AnyTimes()
			ts.MockGitClient.EXPECT().GetMergeRequestModifiedFiles(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
			var writes []string
			ts.MockGitClient.EXPECT().SetWorkspaceStatus(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, s vcs.WorkspaceStatus) error {
				writes = append(writes, s.Action+"/"+s.Workspace)
				return nil
			}).AnyTimes()
			ts.MockGitClient.EXPECT().SetClassStatus(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, s vcs.ClassStatus) error {
				writes = append(writes, "class")
				return nil
			}).AnyTimes()
			ts.MockStreamClient.EXPECT().MarkAutoModeManual(gomock.Any(), gomock.Any()).DoAndReturn(func(runstream.AutoModeMRRef, string) (bool, error) {
				writes = append(writes, "manual")
				return true, nil
			}).AnyTimes()
			expectMR(ctrl, ts, "tags-bot", autoModeTargetConfig, []string{autoModeTagsFile}, tagsBotCommits)
			ts.InitTestSuite()

			_, err := newAutoModeTrigger(autoModeAppConfig(), ts, action).TriggerTFCEvents(context.Background())
			if err == nil || errors.Is(err, utils.ErrPermanent) || !strings.Contains(err.Error(), "the MR's diff is for commit ef567890") {
				t.Fatalf("expected an error that is not permanent, got %v", err)
			}
			if reads < 2 {
				t.Errorf("the MR's diff was read %d times, want it read again", reads)
			}
			if len(writes) != 0 {
				t.Errorf("a stale diff decided %q, want nothing", writes)
			}
			if reqs := started(ts); len(reqs) != 0 {
				t.Errorf("nothing may run, got %+v", reqs)
			}
		})
	}
}

// autoModeMergeOnlyConfig is autoModeTargetConfig with the tags class
// merge-only.
const autoModeMergeOnlyConfig = autoModeTargetConfig + "      mergeOnly: true\n"

// mergeOnlyConfig is the default branch's .tfbuddy.yaml with the tags class
// merge-only or not.
func mergeOnlyConfig(mergeOnly bool) string {
	if mergeOnly {
		return autoModeMergeOnlyConfig
	}
	return autoModeTargetConfig
}

// A class is merge-only when the default branch says so, like the rest of
// autoMode: the MR's own .tfbuddy.yaml can neither make its class merge-only
// nor stop it being so. A plan's run records it, so that the run event can
// put the MR in Manual Mode when the plan has changes.
func TestTFCEvents_MergeOnlyComesFromTheDefaultBranch(t *testing.T) {
	for _, tt := range []struct {
		name                              string
		defaultMergeOnly, sourceMergeOnly bool
	}{
		{name: "the MR's branch cannot stop a merge-only class", defaultMergeOnly: true, sourceMergeOnly: false},
		{name: "the MR's branch cannot make a class merge-only", defaultMergeOnly: false, sourceMergeOnly: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
			sourceConfig := `
workspaces:
  - name: service-tfbuddy
    organization: zapier-test
    dir: ` + amDir + `
    triggerDirs: ["**"]
autoMode:
  authors: [{username: tags-bot, commitEmails: [tags-bot@example.com]}]
  classes: [{name: tags, authors: [tags-bot], paths: ["**"], workspaces: ["**"], mergeOnly: ` + fmt.Sprint(tt.sourceMergeOnly) + `}]
`
			ts.MockGitClient.EXPECT().GetRepoFile(gomock.Any(), ts.MetaData.ProjectNameNS, ".tfbuddy.yaml", ts.MetaData.SourceBranch).
				Return([]byte(sourceConfig), nil).AnyTimes()
			expectMR(ctrl, ts, "tags-bot", mergeOnlyConfig(tt.defaultMergeOnly), []string{autoModeTagsFile}, tagsBotCommits)
			rmd := capturePlanRun(ctrl, ts)
			ts.MockGitClient.EXPECT().SetClassStatus(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
			ts.InitTestSuite()

			if _, err := newAutoModeTrigger(autoModeAppConfig(), ts, tfc_trigger.PlanAction).TriggerTFCEvents(context.Background()); err != nil {
				t.Fatal(err)
			}
			if rmd.ChangeClass != "tags" || rmd.MergeOnly != tt.defaultMergeOnly {
				t.Errorf("run metadata class %q, merge-only %v, want tags, merge-only %v as the default branch says", rmd.ChangeClass, rmd.MergeOnly, tt.defaultMergeOnly)
			}
		})
	}
}

// Auto Mode never applies a merge-only class. An approval of an MR whose
// class plans have changes, and a `tfc apply` comment that reaches the
// trigger still in Auto Mode, run nothing: the MR falls back to Manual Mode,
// and its head is planned again without the class.
func TestTFCEvents_MergeOnlyClassNeverApplies(t *testing.T) {
	for _, tt := range []struct {
		name       string
		trigger    func(config.Config, *mocks.TestSuite, string) tfc_trigger.Trigger
		plans      func(*mocks.TestSuite) *runstream.ClassPlanState
		wantReason string
	}{
		{
			name:       "an approval of plans with changes",
			trigger:    newApprovalTrigger,
			plans:      func(ts *mocks.TestSuite) *runstream.ClassPlanState { return classPlans(ts, true) },
			wantReason: "class tags is merge-only, and the plan for service-tfbuddy has changes",
		},
		{
			name:       "a `tfc apply` comment",
			trigger:    newApplyCommentTrigger,
			wantReason: "class tags is merge-only, and the class plans of commit abcd1223 do not show that it has nothing to apply",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
			if tt.plans != nil {
				ts.MockStreamClient.EXPECT().GetClassPlans(headClassPlanRef(ts)).Return(tt.plans(ts), nil).AnyTimes()
			}
			ts.MockStreamClient.EXPECT().MarkAutoModeManual(gomock.Any(), tt.wantReason).Return(true, nil)
			ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), 101, ts.MetaData.ProjectNameNS, gomock.Any()).Return(nil)
			ts.MockGitClient.EXPECT().MergeMRAtSHA(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
			expectManualModeClass(t, ts, tt.wantReason)
			expectMR(ctrl, ts, "tags-bot", autoModeMergeOnlyConfig, []string{autoModeTagsFile}, tagsBotCommits)
			ts.InitTestSuite()

			replanner := &fakeReplanner{}
			trigger := tt.trigger(autoModeAppConfig(), ts, amSHA)
			trigger.SetManualModeReplanner(replanner)
			_, err := trigger.TriggerTFCEvents(context.Background())
			if !errors.Is(err, utils.ErrPermanent) || !strings.Contains(err.Error(), "never applies a merge-only class") {
				t.Fatalf("expected the apply to be refused, got %v", err)
			}
			if reqs := started(ts); len(reqs) != 0 {
				t.Errorf("nothing may run, got %+v", reqs)
			}
			if holder := runnerFor(ts).locks.holder("zapier-test", "service-tfbuddy"); holder != "" {
				t.Errorf("a refused apply takes no lock, got %q", holder)
			}
			if !slices.Equal(replanner.requests, []string{"zapier/tfbuddy!101@" + amSHA}) {
				t.Errorf("re-plan requests = %q, want one for the head", replanner.requests)
			}
		})
	}
}

// A merge-only MR whose class plans all passed without changes merges on
// approval, like any Auto Mode MR with nothing to apply.
func TestTFCEvents_MergeOnlyApprovalMergesAnMRWithoutChanges(t *testing.T) {
	ctrl := gomock.NewController(t)
	ts := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{ProjectConfig: autoModeWorkspaces()}, t)
	ts.MockStreamClient.EXPECT().GetClassPlans(headClassPlanRef(ts)).Return(classPlans(ts, false), nil)
	ts.MockGitClient.EXPECT().CreateMergeRequestComment(gomock.Any(), 101, ts.MetaData.ProjectNameNS, gomock.Any()).
		DoAndReturn(func(_ context.Context, _ int, _, msg string) error {
			if !strings.Contains(msg, "passed without changes, so there is nothing to apply") {
				t.Errorf("comment = %q, want the merge comment", msg)
			}
			return nil
		})
	ts.MockGitClient.EXPECT().MergeMRAtSHA(gomock.Any(), 101, ts.MetaData.ProjectNameNS, amSHA).Return(nil)
	// The MR stays in Auto Mode.
	ts.MockStreamClient.EXPECT().MarkAutoModeManual(gomock.Any(), gomock.Any()).Times(0)
	expectMR(ctrl, ts, "tags-bot", autoModeMergeOnlyConfig, []string{autoModeTagsFile}, tagsBotCommits)
	ts.InitTestSuite()

	triggered, err := newApprovalTrigger(autoModeAppConfig(), ts, amSHA).TriggerTFCEvents(context.Background())
	if err != nil || len(triggered.Errored) != 0 || len(triggered.Executed) != 0 {
		t.Fatalf("expected the MR to merge without an apply, got %v, %+v", err, triggered)
	}
	if reqs := started(ts); len(reqs) != 0 {
		t.Errorf("nothing may run, got %+v", reqs)
	}
}
