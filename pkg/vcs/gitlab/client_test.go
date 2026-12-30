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

	"github.com/zapier/tfbuddy/pkg/mocks"
	"github.com/zapier/tfbuddy/pkg/utils"
	gogitlab "gitlab.com/gitlab-org/api/client-go"
	"go.uber.org/mock/gomock"
)

func TestMergeMRAtSHAPinsCommitAndUsesGitLabAutoMerge(t *testing.T) {
	const expectedSHA = "commit-123"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Errorf("expected PUT, got %s", r.Method)
		}
		if !strings.HasSuffix(r.URL.Path, "/merge_requests/101/merge") {
			t.Errorf("unexpected request path %s", r.URL.Path)
		}
		var body struct {
			SHA                       string `json:"sha"`
			MergeWhenPipelineSucceeds bool   `json:"merge_when_pipeline_succeeds"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if body.SHA != expectedSHA {
			t.Errorf("expected SHA %q, got %q", expectedSHA, body.SHA)
		}
		if !body.MergeWhenPipelineSucceeds {
			t.Error("expected GitLab auto-merge to wait for the pipeline")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"iid":101,"state":"opened"}`))
	}))
	t.Cleanup(server.Close)

	client := newNoRetryTestClient(t, server)
	if err := client.MergeMRAtSHA(context.Background(), 101, "example/project", expectedSHA); err != nil {
		t.Fatal(err)
	}
}

func TestMergeMRAtSHAOnlyExplicitRefusalIsPermanent(t *testing.T) {
	for _, code := range []int{0, http.StatusTemporaryRedirect, http.StatusRequestTimeout, http.StatusInternalServerError, http.StatusBadGateway, http.StatusMethodNotAllowed} {
		var requests atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if requests.Add(1) > 1 {
				// A retry might be rejected because the first request was accepted.
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			if code == 0 {
				panic(http.ErrAbortHandler) // connection lost after receiving the request
			}
			if code == http.StatusTemporaryRedirect {
				w.Header().Set("Location", "/redirected")
			}
			w.WriteHeader(code)
		}))
		client := newNoRetryTestClient(t, server)
		err := client.MergeMRAtSHA(t.Context(), 101, "example/project", "commit-123")
		server.Close()
		if err == nil || errors.Is(err, utils.ErrPermanent) != (code == http.StatusMethodNotAllowed) || requests.Load() != 1 {
			t.Errorf("response %d: got %v after %d requests, want one request and only 405 permanent", code, err, requests.Load())
		}
	}
}

// newNoRetryTestClient points a GitlabClient at server. go-gitlab's own HTTP retries
// are disabled so each test observes only TFBuddy's retry loop.
func newNoRetryTestClient(t *testing.T, server *httptest.Server) *GitlabClient {
	t.Helper()
	api, err := gogitlab.NewClient("token",
		gogitlab.WithBaseURL(server.URL+"/api/v4"),
		gogitlab.WithHTTPClient(server.Client()),
		gogitlab.WithoutRetries(),
	)
	if err != nil {
		t.Fatal(err)
	}
	mergeClient, err := newMergeClient("token", api)
	if err != nil {
		t.Fatal(err)
	}
	if api.BaseURL().Host != server.Listener.Addr().String() || mergeClient.BaseURL().String() != api.BaseURL().String() {
		t.Fatalf("unexpected test endpoints: %s, %s", api.BaseURL(), mergeClient.BaseURL())
	}
	return &GitlabClient{client: api, mergeClient: mergeClient}
}

func TestRetriesStopWhenContextIsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		// The caller gives up while the first attempt is in flight. Without
		// the context the retry loop would sleep and try again.
		cancel()
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)

	_, err := newNoRetryTestClient(t, server).GetRepoFile(ctx, "zapier/tfbuddy", "README.md", "main")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("expected 1 request after cancellation, got %d", got)
	}
}

func TestCloneMergeRequestRetriesProjectLookup(t *testing.T) {
	var projectRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/v4/projects/") {
			// The clone itself; failing it keeps the test off the network.
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if projectRequests.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":1,"http_url_to_repo":"` + "http://" + r.Host + `/zapier/tfbuddy.git"}`))
	}))
	t.Cleanup(server.Close)

	mr := mocks.NewMockMR(gomock.NewController(t))
	mr.EXPECT().GetSourceBranch().Return("feature").AnyTimes()

	_, err := newNoRetryTestClient(t, server).CloneMergeRequest(context.Background(), "zapier/tfbuddy", mr, t.TempDir())
	if got := projectRequests.Load(); got != 2 {
		t.Fatalf("expected the project lookup to be retried once, got %d requests", got)
	}
	if err != nil && strings.Contains(err.Error(), "unable to read project details") {
		t.Fatalf("project lookup should have succeeded on retry: %v", err)
	}
}

func TestListRepoDirectoriesPaginatesAndKeepsOnlyTrees(t *testing.T) {
	pages := map[string]string{
		"1": `[{"path":"services/api/staging","type":"tree"},{"path":"services/api/staging/main.tf","type":"blob"}]`,
		"2": `[{"path":"services/api/staging/main-us-west-2","type":"tree"}]`,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.EscapedPath(), "/projects/zapier%2Fterraform-services/repository/tree") {
			t.Errorf("unexpected request path %s", r.URL.EscapedPath())
		}
		q := r.URL.Query()
		if q.Get("path") != "services/api" || q.Get("ref") != "feature" || q.Get("recursive") != "true" {
			t.Errorf("unexpected query %s", r.URL.RawQuery)
		}
		page := q.Get("page")
		if page == "1" {
			w.Header().Set("X-Next-Page", "2")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(pages[page]))
	}))
	t.Cleanup(server.Close)

	dirs, err := newNoRetryTestClient(t, server).ListRepoDirectories(context.Background(), "zapier/terraform-services", "services/api", "feature")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"services/api/staging", "services/api/staging/main-us-west-2"}
	if strings.Join(dirs, ",") != strings.Join(want, ",") {
		t.Fatalf("expected %v, got %v", want, dirs)
	}
}

func TestListRepoDirectoriesMissingDirIsEmpty(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"404 Tree Not Found"}`))
	}))
	t.Cleanup(server.Close)

	dirs, err := newNoRetryTestClient(t, server).ListRepoDirectories(context.Background(), "zapier/terraform-services", "services/gone", "feature")
	if err != nil {
		t.Fatal(err)
	}
	if len(dirs) != 0 {
		t.Fatalf("expected no directories, got %v", dirs)
	}
}
