package gitlab

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/go-tfe"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zapier/tfbuddy/internal/config"
	"github.com/zapier/tfbuddy/pkg/comment_formatter"
	"github.com/zapier/tfbuddy/pkg/mocks"
	"github.com/zapier/tfbuddy/pkg/runner"
	"github.com/zapier/tfbuddy/pkg/runstream"
	"github.com/zapier/tfbuddy/pkg/vcs"
	"go.uber.org/mock/gomock"
)

func rawPath(r *http.Request) string {
	if r.URL.RawPath != "" {
		return r.URL.RawPath
	}
	return r.URL.Path
}

func TestRunnerAPICreatePipeline(t *testing.T) {
	var body struct {
		Ref       string `json:"ref"`
		Variables []struct {
			Key          string `json:"key"`
			Value        string `json:"value"`
			VariableType string `json:"variable_type"`
		} `json:"variables"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "/api/v4/projects/example%2Fterraform/pipeline", rawPath(r))
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"id": 456, "project_id": 123, "status": "created", "ref": body.Ref,
			"sha": "0123456789abcdef0123456789abcdef01234567", "web_url": "https://gitlab.com/example/terraform/-/pipelines/456",
			"created_at": "2026-12-10T12:00:00Z",
		})
	}))
	defer srv.Close()

	api := newTestClient(t, srv.URL).RunnerAPI()
	p, err := api.CreatePipeline(context.Background(), "example/terraform", "my-branch", []runner.Variable{
		{Key: "TFR_ACTION", Value: "plan"},
		{Key: "TFR_DIR", Value: "services/example/staging/us-east-1"},
	})
	require.NoError(t, err)
	assert.Equal(t, 456, p.ID)
	assert.Equal(t, 123, p.ProjectID)
	assert.Equal(t, "created", p.Status)
	assert.Equal(t, "https://gitlab.com/example/terraform/-/pipelines/456", p.WebURL)
	assert.False(t, p.CreatedAt.IsZero())

	assert.Equal(t, "my-branch", body.Ref)
	require.Len(t, body.Variables, 2)
	assert.Equal(t, "TFR_ACTION", body.Variables[0].Key)
	assert.Equal(t, "plan", body.Variables[0].Value)
	assert.Equal(t, "env_var", body.Variables[0].VariableType)
}

func TestRunnerAPICreatePipelineIsNotRetried(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()

	_, err := newTestClient(t, srv.URL).RunnerAPI().CreatePipeline(context.Background(), "p", "b", nil)
	require.Error(t, err)
	assert.Equal(t, int32(1), calls.Load(), "a lost response may hide a created pipeline, so create is never retried")
}

func TestRunnerAPIArtifactAndJobs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := rawPath(r)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case path == "/api/v4/projects/123/pipelines/456":
			json.NewEncoder(w).Encode(map[string]any{"id": 456, "project_id": 123, "status": "success", "web_url": "u"})
		case path == "/api/v4/projects/123/pipelines/456/jobs":
			json.NewEncoder(w).Encode([]map[string]any{
				{"id": 7, "name": "tfr:plan", "status": "success", "finished_at": "2026-12-10T12:30:00Z"},
				{"id": 8, "name": "fmt", "status": "success"},
			})
		case path == "/api/v4/projects/123/jobs/7/artifacts/tfr-summary.json":
			w.Write([]byte(`{"workspace":"x"}`))
		case path == "/api/v4/projects/123/jobs/8/artifacts/tfr-summary.json":
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"message":"404 Not Found"}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, path)
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	defer srv.Close()
	api := newTestClient(t, srv.URL).RunnerAPI()
	ctx := context.Background()

	p, err := api.GetPipeline(ctx, 123, 456)
	require.NoError(t, err)
	assert.Equal(t, "success", p.Status)

	jobs, err := api.ListPipelineJobs(ctx, 123, 456)
	require.NoError(t, err)
	assert.Equal(t, []runner.Job{
		{ID: 7, Name: "tfr:plan", Status: "success", FinishedAt: time.Date(2026, 12, 10, 12, 30, 0, 0, time.UTC)},
		{ID: 8, Name: "fmt", Status: "success"},
	}, jobs)

	b, err := api.GetJobArtifact(ctx, 123, 7, "tfr-summary.json", 1024)
	require.NoError(t, err)
	assert.Equal(t, `{"workspace":"x"}`, string(b))

	b, err = api.GetJobArtifact(ctx, 123, 7, "tfr-summary.json", 5)
	require.NoError(t, err)
	assert.Len(t, b, 5, "reads stop at the limit")

	_, err = api.GetJobArtifact(ctx, 123, 8, "tfr-summary.json", 1024)
	assert.True(t, errors.Is(err, runner.ErrNotFound), "a missing artifact is ErrNotFound, got %v", err)
}

func TestRunnerAPIListDirectoryFiles(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/api/v4/projects/p/repository/tree", rawPath(r))
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("path") == "missing" {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"message":"404 Tree Not Found"}`))
			return
		}
		assert.Equal(t, "0123", r.URL.Query().Get("ref"))
		assert.Empty(t, r.URL.Query().Get("recursive"), "only the root's own files")
		json.NewEncoder(w).Encode([]map[string]any{
			{"name": "terraform.tf", "type": "blob", "path": "services/a/terraform.tf"},
			{"name": "files", "type": "tree", "path": "services/a/files"},
			{"name": "main.tf", "type": "blob", "path": "services/a/main.tf"},
		})
	}))
	defer srv.Close()
	api := newTestClient(t, srv.URL).RunnerAPI()

	names, err := api.ListDirectoryFiles(context.Background(), "p", "services/a", "0123")
	require.NoError(t, err)
	assert.Equal(t, []string{"terraform.tf", "main.tf"}, names)

	_, err = api.ListDirectoryFiles(context.Background(), "p", "missing", "0123")
	require.Error(t, err, "a 404 may hide an unreadable project or commit, so it is never an empty root")
	assert.True(t, errors.Is(err, runner.ErrNotFound), "got %v", err)
}

func TestRunnerAPIGetPipelineGone(t *testing.T) {
	for name, code := range map[string]int{"deleted": http.StatusNotFound, "no access": http.StatusForbidden} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(code)
				w.Write([]byte(`{"message":"gone"}`))
			}))
			defer srv.Close()

			_, err := newTestClient(t, srv.URL).RunnerAPI().GetPipeline(context.Background(), 123, 456)
			assert.True(t, errors.Is(err, runner.ErrNotFound), "got %v", err)
			assert.Equal(t, int32(1), calls.Load(), "not retried")
		})
	}
}

func TestSetWorkspaceStatusRunnerPrefix(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := rawPath(r)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(path, "/pipelines"):
			json.NewEncoder(w).Encode([]map[string]any{{"id": 1, "source": "merge_request_event", "status": "running"}})
		case strings.Contains(path, "/statuses/"):
			json.NewDecoder(r.Body).Decode(&got)
			json.NewEncoder(w).Encode(map[string]any{"id": 1, "name": got["name"], "sha": "abc123", "status": "pending"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	err := newTestClient(t, srv.URL).SetWorkspaceStatus(context.Background(), vcs.WorkspaceStatus{
		Project: testProject, CommitSHA: "abc123", MergeRequestIID: 1,
		Workspace: "svc-a", Action: "plan", State: vcs.CommitStatePending,
		StatusPrefix: runner.StatusPrefix,
	})
	require.NoError(t, err)
	assert.Equal(t, "TFR/plan/svc-a", got["name"])
	assert.Equal(t, "TFR/plan/svc-a", got["context"])
}

func runnerRMD() *runstream.TFRunMetadata {
	return &runstream.TFRunMetadata{
		RunID:                                "tfr-123-456",
		Organization:                         "zapier",
		Workspace:                            "services-example-staging-us-east-1",
		Action:                               runstream.PlanAction,
		CommitSHA:                            "0123456789abcdef0123456789abcdef01234567",
		MergeRequestProjectNameWithNamespace: "example/terraform",
		MergeRequestIID:                      42,
		VcsProvider:                          "gitlab",
		RootNoteID:                           11,
		DiscussionID:                         "disc-1",
	}
}

func TestRunnerRunStatusUsesTFRStatusAndPipelineURL(t *testing.T) {
	ctrl := gomock.NewController(t)
	testSuite := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{}, t)
	var got []vcs.WorkspaceStatus
	testSuite.MockGitClient.EXPECT().SetWorkspaceStatus(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, s vcs.WorkspaceStatus) error {
			got = append(got, s)
			return nil
		}).AnyTimes()
	testSuite.InitTestSuite()
	r := &RunStatusUpdater{cfg: config.C, tfc: testSuite.MockApiClient, client: testSuite.MockGitClient, rs: testSuite.MockStreamClient}

	require.NoError(t, r.updateCommitStatusForRun(context.Background(), &tfe.Run{ID: "tfr-123-456", Status: tfe.RunPlanning}, runnerRMD()))
	require.Len(t, got, 1)
	assert.Equal(t, runner.StatusPrefix, got[0].StatusPrefix)
	assert.Equal(t, "https://gitlab.com/example/terraform/-/pipelines/456", got[0].TargetURL)
	assert.Equal(t, "plan", got[0].Action)
	assert.Equal(t, vcs.CommitStateRunning, got[0].State)

	got = nil
	tfcRMD := runnerRMD()
	tfcRMD.RunID = "run-abc"
	require.NoError(t, r.updateCommitStatusForRun(context.Background(), &tfe.Run{ID: "run-abc", Status: tfe.RunPlanning}, tfcRMD))
	require.Len(t, got, 1)
	assert.Empty(t, got[0].StatusPrefix)
	assert.Contains(t, got[0].TargetURL, "app.terraform.io")
}

// statusRecorder keeps the last commit status per action.
func statusRecorder(t *testing.T) (*RunStatusUpdater, map[string]vcs.CommitState) {
	ctrl := gomock.NewController(t)
	testSuite := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{}, t)
	last := map[string]vcs.CommitState{}
	testSuite.MockGitClient.EXPECT().SetWorkspaceStatus(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, s vcs.WorkspaceStatus) error {
			last[s.StatusPrefix+s.Action] = s.State
			return nil
		}).AnyTimes()
	testSuite.InitTestSuite()
	return &RunStatusUpdater{cfg: config.C, tfc: testSuite.MockApiClient, client: testSuite.MockGitClient, rs: testSuite.MockStreamClient}, last
}

// The statuses runner.Client reports for a plan, in order.
func runnerPlanLifecycle(hasChanges bool) []*tfe.Run {
	return []*tfe.Run{
		{ID: "tfr-123-456", Status: tfe.RunPlanQueued},
		{ID: "tfr-123-456", Status: tfe.RunPlanning},
		{ID: "tfr-123-456", Status: tfe.RunPlannedAndFinished, HasChanges: hasChanges},
	}
}

func TestRunnerPlanWithoutChangesLeavesNoApplyStatus(t *testing.T) {
	r, last := statusRecorder(t)
	for _, run := range runnerPlanLifecycle(false) {
		require.NoError(t, r.updateCommitStatusForRun(context.Background(), run, runnerRMD()))
	}
	assert.Equal(t, map[string]vcs.CommitState{"TFR/plan": vcs.CommitStateSuccess}, last,
		"no TFR/apply status, as for a Terraform Cloud plan without changes")
}

func TestRunnerPlanWithChangesAwaitsApply(t *testing.T) {
	r, last := statusRecorder(t)
	for _, run := range runnerPlanLifecycle(true) {
		require.NoError(t, r.updateCommitStatusForRun(context.Background(), run, runnerRMD()))
	}
	assert.Equal(t, map[string]vcs.CommitState{
		"TFR/plan":  vcs.CommitStateSuccess,
		"TFR/apply": vcs.CommitStatePending,
	}, last)
}

func TestRunnerPlanWaitingForPipelineIsPending(t *testing.T) {
	r, last := statusRecorder(t)
	require.NoError(t, r.updateCommitStatusForRun(context.Background(), &tfe.Run{ID: "tfr-123-456", Status: tfe.RunPlanQueued}, runnerRMD()))
	assert.Equal(t, map[string]vcs.CommitState{"TFR/plan": vcs.CommitStatePending}, last,
		"a status for `tfc status` to see, and no apply status")
}

func TestRunnerApplyWaitingForPipelineIsPending(t *testing.T) {
	r, last := statusRecorder(t)
	rmd := runnerRMD()
	rmd.Action = runstream.ApplyAction
	require.NoError(t, r.updateCommitStatusForRun(context.Background(), &tfe.Run{ID: "tfr-123-456", Status: tfe.RunApplyQueued}, rmd))
	assert.Equal(t, map[string]vcs.CommitState{"TFR/apply": vcs.CommitStatePending}, last)
}

func TestTFCPendingStatusesAreUnchanged(t *testing.T) {
	rmd := runnerRMD()
	rmd.RunID = "run-abc"

	r, last := statusRecorder(t)
	require.NoError(t, r.updateCommitStatusForRun(context.Background(), &tfe.Run{ID: "run-abc", Status: tfe.RunPending}, rmd))
	assert.Equal(t, map[string]vcs.CommitState{"plan": vcs.CommitStatePending, "apply": vcs.CommitStateFailed}, last)

	r, last = statusRecorder(t)
	require.NoError(t, r.updateCommitStatusForRun(context.Background(), &tfe.Run{ID: "run-abc", Status: tfe.RunPlanQueued}, rmd))
	assert.Empty(t, last)

	r, last = statusRecorder(t)
	rmd.Action = runstream.ApplyAction
	require.NoError(t, r.updateCommitStatusForRun(context.Background(), &tfe.Run{ID: "run-abc", Status: tfe.RunPending}, rmd))
	assert.Equal(t, map[string]vcs.CommitState{"apply": vcs.CommitStatePending}, last)
}

func TestRunnerRunCommentUsesRunnerHeader(t *testing.T) {
	ctrl := gomock.NewController(t)
	testSuite := mocks.CreateTestSuite(ctrl, mocks.TestOverrides{}, t)
	var replies []string
	testSuite.MockGitClient.EXPECT().UpdateMergeRequestDiscussionNote(gomock.Any(), 42, 11, "example/terraform", "disc-1", gomock.Any()).
		Return(nil, nil)
	testSuite.MockGitClient.EXPECT().AddMergeRequestDiscussionReply(gomock.Any(), 42, "example/terraform", "disc-1", gomock.Any()).
		DoAndReturn(func(_ context.Context, _ int, _, _, body string) (vcs.MRNote, error) {
			replies = append(replies, body)
			return nil, nil
		})
	testSuite.InitTestSuite()
	r := &RunStatusUpdater{cfg: config.C, tfc: testSuite.MockApiClient, client: testSuite.MockGitClient, rs: testSuite.MockStreamClient}

	run := &tfe.Run{
		ID: "tfr-123-456", Status: tfe.RunPlanQueued,
		Workspace: &tfe.Workspace{Name: "services-example-staging-us-east-1", Organization: &tfe.Organization{Name: "zapier"}},
		Plan:      &tfe.Plan{ID: "tfr-123-456", LogReadURL: "https://gitlab.com/example/terraform/-/pipelines/456"},
	}
	r.postRunStatusComment(context.Background(), run, runnerRMD())
	require.Len(t, replies, 1)
	assert.Equal(t, gogitlabFormat(comment_formatter.MR_RUNNER_COMMENT_FORMAT, "Status: `plan_queued`<br>Waiting for the GitLab CI pipeline to start."), replies[0])
}

func gogitlabFormat(format, body string) string {
	return strings.Replace(format, "%s", body, 1)
}

func TestRunnerAPICreatePipelineRetriesRateLimit(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"id": 456, "project_id": 123, "status": "created"})
	}))
	defer srv.Close()

	p, err := newTestClient(t, srv.URL).RunnerAPI().CreatePipeline(context.Background(), "p", "b", nil)
	require.NoError(t, err)
	assert.Equal(t, 456, p.ID)
	assert.Equal(t, int32(2), calls.Load(), "GitLab refused the first request without acting on it, so it is retried")
}

func TestAllCommitJobStatusesAsksForSuperseded(t *testing.T) {
	var allParams []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/api/v4/projects/p/repository/commits/abc123/statuses", rawPath(r))
		allParams = append(allParams, r.URL.Query().Get("all"))
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode([]map[string]any{{"id": 1, "name": "tfr:plan", "status": "success", "pipeline_id": 7}})
	}))
	defer srv.Close()
	gl := newTestClient(t, srv.URL)

	all, err := gl.GetAllCommitJobStatuses(context.Background(), "p", "abc123")
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, 7, all[0].GetPipelineID())

	_, err = gl.GetCommitJobStatuses(context.Background(), "p", "abc123")
	require.NoError(t, err)
	assert.Equal(t, []string{"true", ""}, allParams, "only the new call asks for superseded statuses")
}

func applyServer(t *testing.T, applyUserID int, pipelineCode int) (*httptest.Server, *[]string) {
	t.Helper()
	var created []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		token := r.Header.Get("PRIVATE-TOKEN")
		switch rawPath(r) {
		case "/api/v4/user":
			id := 1
			if token == "apply-only-token" {
				id = applyUserID
			}
			json.NewEncoder(w).Encode(map[string]any{"id": id, "username": "u"})
		case "/api/v4/projects/example%2Fterraform/pipeline":
			created = append(created, token)
			if pipelineCode != http.StatusCreated {
				w.WriteHeader(pipelineCode)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{
				"id": 789, "project_id": 123, "status": "created", "ref": "my-branch",
				"sha": "0123456789abcdef0123456789abcdef01234567", "web_url": "https://gitlab.com/example/terraform/-/pipelines/789",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &created
}

func TestRunnerApplyAPICreatesWithApplyToken(t *testing.T) {
	srv, created := applyServer(t, 2, http.StatusCreated)
	apply, err := newTestClient(t, srv.URL).RunnerApplyAPI("apply-only-token")
	require.NoError(t, err)
	_, isFullAPI := apply.(runner.GitLabAPI)
	assert.False(t, isFullAPI, "the apply identity can only create pipelines")

	p, err := apply.CreatePipeline(context.Background(), "example/terraform", "my-branch", []runner.Variable{{Key: "TFR_ACTION", Value: "apply"}})
	require.NoError(t, err)
	assert.Equal(t, 789, p.ID)
	assert.Equal(t, []string{"apply-only-token"}, *created)
}

func TestRunnerApplyAPIRefusesTFBuddysOwnUser(t *testing.T) {
	srv, created := applyServer(t, 1, http.StatusCreated)
	apply, err := newTestClient(t, srv.URL).RunnerApplyAPI("apply-only-token")
	require.NoError(t, err)

	_, err = apply.CreatePipeline(context.Background(), "example/terraform", "my-branch", nil)
	require.ErrorIs(t, err, ErrSameApplyToken, "a second token of TFBuddy's own user is not a separate identity")
	assert.Empty(t, *created)
}

func TestRunnerApplyAPIRefusesWhenUserLookupFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NotEqual(t, http.MethodPost, r.Method, "no pipeline without a confirmed identity")
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	apply, err := newTestClient(t, srv.URL).RunnerApplyAPI("apply-only-token")
	require.NoError(t, err)

	_, err = apply.CreatePipeline(context.Background(), "example/terraform", "my-branch", nil)
	require.ErrorContains(t, err, "could not confirm the runner apply identity")
	assert.NotContains(t, err.Error(), "apply-only-token")
}

func TestRunnerApplyAPIRefusesMissingOrOwnToken(t *testing.T) {
	gl := newTestClient(t, "http://127.0.0.1:1")

	_, err := gl.RunnerApplyAPI("")
	require.ErrorIs(t, err, runner.ErrNoApplyIdentity)

	_, err = gl.RunnerApplyAPI("test-token")
	require.ErrorIs(t, err, ErrSameApplyToken)
	assert.NotContains(t, err.Error(), "test-token")
}

func TestRunnerApplyAPICreateIsNotRetried(t *testing.T) {
	srv, created := applyServer(t, 2, http.StatusBadGateway)
	apply, err := newTestClient(t, srv.URL).RunnerApplyAPI("apply-only-token")
	require.NoError(t, err)
	_, err = apply.CreatePipeline(context.Background(), "example/terraform", "my-branch", nil)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "apply-only-token")
	assert.Len(t, *created, 1)
}

func TestRunnerAPIGetFileIsCapped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v4/projects/p/repository/files/services%2Fa%2Fmain%2Etf/raw", rawPath(r))
		assert.Equal(t, "0123", r.URL.Query().Get("ref"))
		w.Write([]byte(`terraform {}`))
	}))
	defer srv.Close()
	api := newTestClient(t, srv.URL).RunnerAPI()

	b, err := api.GetFile(context.Background(), "p", "services/a/main.tf", "0123", 100)
	require.NoError(t, err)
	assert.Equal(t, "terraform {}", string(b))
}

func TestRunnerAPIGetFileStopsAtTheLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(strings.Repeat("#", 4096)))
	}))
	defer srv.Close()

	b, err := newTestClient(t, srv.URL).RunnerAPI().GetFile(context.Background(), "p", "main.tf", "0123", 101)
	require.NoError(t, err)
	assert.Len(t, b, 101, "an oversized file is cut at the limit, so the caller refuses it")
}

func TestRunnerAPIGetJobArtifactIsCapped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch rawPath(r) {
		case "/api/v4/projects/123/jobs/7/artifacts/tfr-summary.json":
			w.Write([]byte(strings.Repeat("{", 4096)))
		case "/api/v4/projects/123/jobs/8/artifacts/tfr-summary.json":
			w.WriteHeader(http.StatusForbidden)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	api := newTestClient(t, srv.URL).RunnerAPI()

	b, err := api.GetJobArtifact(context.Background(), 123, 7, "tfr-summary.json", 101)
	require.NoError(t, err)
	assert.Len(t, b, 101, "an oversized artifact is cut at the limit, so the caller refuses it")

	_, err = api.GetJobArtifact(context.Background(), 123, 8, "tfr-summary.json", 101)
	assert.True(t, errors.Is(err, runner.ErrNotFound), "got %v", err)
}

func jsonServer(t *testing.T, handle func(w http.ResponseWriter, r *http.Request) any) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := handle(w, r)
		if body == nil {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		require.NoError(t, json.NewEncoder(w).Encode(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestRunnerAPIGetMergeRequest(t *testing.T) {
	changes := "12"
	srv := jsonServer(t, func(w http.ResponseWriter, r *http.Request) any {
		require.Equal(t, "/api/v4/projects/example%2Fterraform/merge_requests/42", rawPath(r))
		if changes == "" {
			w.WriteHeader(http.StatusNotFound)
			return nil
		}
		return map[string]any{"state": "opened", "sha": "0123456789abcdef0123456789abcdef01234567",
			"project_id": 123, "source_project_id": 124, "target_branch": "trunk", "changes_count": changes,
			"detailed_merge_status": "approvals_syncing",
			"diff_refs": map[string]any{"base_sha": "5555555555555555555555555555555555555555", "head_sha": "0123456789abcdef0123456789abcdef01234567",
				"start_sha": "6666666666666666666666666666666666666666"}}
	})
	api := newTestClient(t, srv.URL).RunnerAPI()

	mr, err := api.GetMergeRequest(context.Background(), "example/terraform", 42)
	require.NoError(t, err)
	assert.Equal(t, runner.MergeRequest{State: "opened", SHA: "0123456789abcdef0123456789abcdef01234567", ProjectID: 123, SourceProjectID: 124, TargetBranch: "trunk",
		BaseSHA: "5555555555555555555555555555555555555555", DetailedMergeStatus: "approvals_syncing"}, *mr)

	changes = "1000+"
	mr, err = api.GetMergeRequest(context.Background(), "example/terraform", 42)
	require.NoError(t, err)
	assert.True(t, mr.Overflow, "GitLab lists only part of an overflowing diff")

	changes = ""
	_, err = api.GetMergeRequest(context.Background(), "example/terraform", 42)
	assert.ErrorIs(t, err, runner.ErrNotFound)
}

func TestRunnerAPIGetDefaultBranch(t *testing.T) {
	body := map[string]any{"id": 123, "default_branch": "trunk"}
	srv := jsonServer(t, func(w http.ResponseWriter, r *http.Request) any {
		require.Equal(t, "/api/v4/projects/example%2Fterraform", rawPath(r))
		if body == nil {
			w.WriteHeader(http.StatusNotFound)
		}
		return body
	})
	api := newTestClient(t, srv.URL).RunnerAPI()

	def, err := api.GetDefaultBranch(context.Background(), "example/terraform")
	require.NoError(t, err)
	assert.Equal(t, "trunk", def)

	body = map[string]any{"id": 123}
	def, err = api.GetDefaultBranch(context.Background(), "example/terraform")
	require.NoError(t, err)
	assert.Empty(t, def, "an empty project has no default branch")

	body = nil
	_, err = api.GetDefaultBranch(context.Background(), "example/terraform")
	assert.ErrorIs(t, err, runner.ErrNotFound)
}

func TestRunnerAPIApprovals(t *testing.T) {
	srv := jsonServer(t, func(w http.ResponseWriter, r *http.Request) any {
		switch rawPath(r) {
		case "/api/v4/projects/example%2Fterraform/merge_requests/42/approvals":
			return map[string]any{"approved": true}
		case "/api/v4/projects/example%2Fterraform/merge_requests/42/approval_state":
			return map[string]any{"rules": []map[string]any{
				{"name": "All Members", "rule_type": "any_approver", "approvals_required": 1, "approved": true,
					"approved_by": []map[string]any{{"id": 1}}},
				{"name": "/scripts/tfr/", "rule_type": "code_owner", "section": "codeowners", "approvals_required": 1, "approved": true,
					"approved_by": []map[string]any{{"id": 1}, {"id": 2}}},
				{"name": "/ci/", "rule_type": "code_owner", "section": "codeowners", "approvals_required": 1, "approved": false},
			}}
		}
		t.Errorf("unexpected request %s", rawPath(r))
		return nil
	})
	api := newTestClient(t, srv.URL).RunnerAPI()

	approved, err := api.MergeRequestApproved(context.Background(), "example/terraform", 42)
	require.NoError(t, err)
	assert.True(t, approved)

	rules, err := api.ListApprovalRules(context.Background(), "example/terraform", 42)
	require.NoError(t, err)
	assert.Equal(t, []runner.ApprovalRule{
		{Name: "All Members", ApprovalsRequired: 1, Approved: true, ApprovedBy: 1},
		{Name: "/scripts/tfr/", Section: "codeowners", CodeOwner: true, ApprovalsRequired: 1, Approved: true, ApprovedBy: 2},
		{Name: "/ci/", Section: "codeowners", CodeOwner: true, ApprovalsRequired: 1},
	}, rules)
}

func TestRunnerAPIListMergeRequestFiles(t *testing.T) {
	srv := jsonServer(t, func(w http.ResponseWriter, r *http.Request) any {
		require.Equal(t, "/api/v4/projects/example%2Fterraform/merge_requests/42/diffs", rawPath(r))
		if r.URL.Query().Get("page") == "1" {
			w.Header().Set("X-Next-Page", "2")
			return []map[string]any{
				{"old_path": "services/a/main.tf", "new_path": "services/a/main.tf"},
				{"old_path": "scripts/tfr/old.py", "new_path": "scripts/other.py", "renamed_file": true},
			}
		}
		return []map[string]any{{"old_path": "ci/tfr-env.sh", "new_path": "ci/tfr-env.sh", "deleted_file": true}}
	})
	files, err := newTestClient(t, srv.URL).RunnerAPI().ListMergeRequestFiles(context.Background(), "example/terraform", 42)
	require.NoError(t, err)
	assert.Equal(t, []string{"services/a/main.tf", "scripts/other.py", "scripts/tfr/old.py", "ci/tfr-env.sh"}, files,
		"a rename counts for the path it leaves too")
}

func TestRunnerAPICompareFiles(t *testing.T) {
	const from, to = "1234567890abcdef1234567890abcdef12345678", "5555555555555555555555555555555555555555"
	timeout := false
	srv := jsonServer(t, func(w http.ResponseWriter, r *http.Request) any {
		require.Equal(t, "/api/v4/projects/example%2Fterraform/repository/compare", rawPath(r))
		q := r.URL.Query()
		assert.Equal(t, from, q.Get("from"))
		assert.Equal(t, "true", q.Get("straight"), "the trees, not the diff from their merge base")
		if q.Get("to") != to {
			w.WriteHeader(http.StatusNotFound)
			return nil
		}
		return map[string]any{
			"commits": []any{},
			"diffs": []map[string]any{
				{"old_path": ".gitlab/tfr.yml", "new_path": ".gitlab/tfr.yml"},
				{"old_path": "ci/new.sh", "new_path": "ci/old.sh", "renamed_file": true},
			},
			"compare_timeout": timeout, "compare_same_ref": false,
		}
	})
	api := newTestClient(t, srv.URL).RunnerAPI()

	files, complete, err := api.CompareFiles(context.Background(), "example/terraform", from, to)
	require.NoError(t, err)
	assert.True(t, complete)
	assert.Equal(t, []string{".gitlab/tfr.yml", "ci/old.sh", "ci/new.sh"}, files, "a rename counts for both paths")

	timeout = true
	_, complete, err = api.CompareFiles(context.Background(), "example/terraform", from, to)
	require.NoError(t, err)
	assert.False(t, complete, "compare_timeout means the list may be missing files")

	_, _, err = api.CompareFiles(context.Background(), "example/terraform", from, "unknown")
	assert.ErrorIs(t, err, runner.ErrNotFound)
}

func TestRunnerAPIBranches(t *testing.T) {
	const branch = "tfr/apply/42-0123456789ab-a1b2c3d4"
	const sha = "0123456789abcdef0123456789abcdef01234567"
	var created struct {
		Branch string `json:"branch"`
		Ref    string `json:"ref"`
	}
	var deletes atomic.Int32
	srv := jsonServer(t, func(w http.ResponseWriter, r *http.Request) any {
		switch {
		case r.Method == http.MethodPost && rawPath(r) == "/api/v4/projects/example%2Fterraform/repository/branches":
			require.NoError(t, json.NewDecoder(r.Body).Decode(&created))
			return map[string]any{"name": created.Branch, "commit": map[string]any{"id": created.Ref}}
		case r.Method == http.MethodGet && rawPath(r) == "/api/v4/projects/example%2Fterraform/repository/branches/runner-migration":
			return map[string]any{"name": "runner-migration", "commit": map[string]any{"id": sha}}
		case r.Method == http.MethodDelete && rawPath(r) == "/api/v4/projects/123/repository/branches/tfr%2Fapply%2F42-0123456789ab-a1b2c3d4":
			if deletes.Add(1) > 1 {
				w.WriteHeader(http.StatusNotFound)
				return nil
			}
			w.WriteHeader(http.StatusNoContent)
			return nil
		case r.Method == http.MethodPost && rawPath(r) == "/api/v4/projects/123/pipelines/456/cancel":
			return map[string]any{"id": 456, "status": "canceled"}
		}
		t.Errorf("unexpected request %s %s", r.Method, rawPath(r))
		return nil
	})
	api := newTestClient(t, srv.URL).RunnerAPI()
	ctx := context.Background()

	at, err := api.CreateBranch(ctx, "example/terraform", branch, sha)
	require.NoError(t, err)
	assert.Equal(t, sha, at)
	assert.Equal(t, branch, created.Branch)
	assert.Equal(t, sha, created.Ref, "the branch is created at the commit, not at a branch name")

	tip, err := api.GetBranchCommit(ctx, "example/terraform", "runner-migration")
	require.NoError(t, err)
	assert.Equal(t, sha, tip)

	require.NoError(t, api.DeleteBranch(ctx, "123", branch))
	assert.ErrorIs(t, api.DeleteBranch(ctx, "123", branch), runner.ErrNotFound)

	require.NoError(t, api.CancelPipeline(ctx, 123, 456))
}

func TestRunnerAPICreateBranchIsNotRetried(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()

	_, err := newTestClient(t, srv.URL).RunnerAPI().CreateBranch(context.Background(), "example/terraform", "tfr/apply/x", "0123456789abcdef0123456789abcdef01234567")
	require.Error(t, err)
	assert.Equal(t, int32(1), calls.Load())
}

type fakeReleaser struct {
	runner.Router
	released []string
}

func (f *fakeReleaser) ReleaseRef(_ context.Context, runID string) error {
	f.released = append(f.released, runID)
	return errors.New("still running")
}

func TestRunStatusUpdaterReleasesApplyBranch(t *testing.T) {
	rel := &fakeReleaser{}
	p := &RunStatusUpdater{tfc: rel}
	p.releaseRunnerRef(context.Background(), "tfr-123-456", &runstream.TFRunMetadata{Action: "plan"})
	assert.Empty(t, rel.released, "a plan runs on the merge request's own branch")
	p.releaseRunnerRef(context.Background(), "tfr-123-789", &runstream.TFRunMetadata{Action: "apply"})
	assert.Equal(t, []string{"tfr-123-789"}, rel.released, "an error is only logged")

	p = &RunStatusUpdater{tfc: mocks.NewMockApiClient(gomock.NewController(t))}
	p.releaseRunnerRef(context.Background(), "tfr-123-789", &runstream.TFRunMetadata{Action: "apply"})
}
