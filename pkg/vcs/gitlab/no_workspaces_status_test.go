package gitlab

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zapier/tfbuddy/pkg/vcs"
)

// noWorkspacesServer serves the pipelines pipelinesAt returns and the commit's
// job statuses, and records each status posted. Without jobs, reading the job
// statuses fails.
func noWorkspacesServer(t *testing.T, pipelinesAt func() []map[string]any, jobs ...map[string]any) (*httptest.Server, func() []map[string]any) {
	t.Helper()
	var mu sync.Mutex
	var posted []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.RawPath
		if path == "" {
			path = r.URL.Path
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(path, "/pipelines"):
			_ = json.NewEncoder(w).Encode(pipelinesAt())
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/repository/commits/abc123/statuses"):
			if r.URL.Query().Get("all") != "true" {
				t.Errorf("job statuses read without superseded ones: %s", r.URL.RawQuery)
			}
			if jobs == nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(jobs)
		case strings.Contains(path, "/statuses/"):
			var got map[string]any
			_ = json.NewDecoder(r.Body).Decode(&got)
			mu.Lock()
			posted = append(posted, got)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 1, "name": got["name"], "sha": "abc123", "status": got["state"],
				"author": map[string]any{"username": "tfbuddy"},
			})
		default:
			t.Errorf("unexpected request: %s %s", r.Method, path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return append([]map[string]any(nil), posted...)
	}
}

func TestSetNoWorkspacesStatusPostsSuccessOnTheCIPipeline(t *testing.T) {
	tests := []struct {
		name      string
		pipelines []map[string]any
		jobs      []map[string]any
		want      float64
	}{
		{name: "merge request pipeline", want: 41, pipelines: []map[string]any{
			{"id": 43, "source": "external", "status": "running"},
			{"id": 42, "source": "push", "status": "running"},
			{"id": 41, "source": "merge_request_event", "status": "running"},
		}},
		// GitLab lists pipelines newest first.
		{name: "newest pipeline GitLab did not create for statuses", want: 42, pipelines: []map[string]any{
			{"id": 43, "source": "external", "status": "success"},
			{"id": 42, "source": "push", "status": "running"},
			{"id": 41, "source": "push", "status": "failed"},
		}},
		// A runner pipeline from a `tfc plan -w` comment is TFBuddy's run,
		// not the project's CI.
		{name: "CI pipeline, not a newer runner pipeline", want: 42, pipelines: []map[string]any{
			{"id": 44, "source": "api", "status": "running"},
			{"id": 42, "source": "push", "status": "running"},
		}, jobs: []map[string]any{
			{"id": 1, "name": "tfr:plan", "status": "running", "pipeline_id": 44},
			{"id": 2, "name": "test", "status": "running", "pipeline_id": 42},
		}},
		{name: "CI pipeline, not a runner pipeline that applied", want: 42, pipelines: []map[string]any{
			{"id": 44, "source": "api", "status": "success"},
			{"id": 42, "source": "push", "status": "running"},
		}, jobs: []map[string]any{
			{"id": 1, "name": "tfr:apply", "status": "success", "pipeline_id": 44},
		}},
		// CI started through the API is still CI, even with a tfr job that
		// did not run.
		{name: "CI pipeline started through the API", want: 44, pipelines: []map[string]any{
			{"id": 44, "source": "api", "status": "running"},
			{"id": 42, "source": "push", "status": "success"},
		}, jobs: []map[string]any{
			{"id": 1, "name": "test", "status": "running", "pipeline_id": 44},
			{"id": 2, "name": "tfr:plan", "status": "manual", "pipeline_id": 44},
			{"id": 3, "name": "tfr:apply", "status": "skipped", "pipeline_id": 44},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, posted := noWorkspacesServer(t, func() []map[string]any { return tt.pipelines }, tt.jobs...)
			client := newTestClient(t, srv.URL)

			if err := client.SetNoWorkspacesStatus(context.Background(), testProject, "abc123", 101); err != nil {
				t.Fatal(err)
			}
			got := posted()
			if len(got) != 1 {
				t.Fatalf("posted %d statuses, want 1", len(got))
			}
			want := map[string]any{
				"name":        "TFC/no-workspaces",
				"context":     "TFC/no-workspaces",
				"state":       "success",
				"description": "TFBuddy saw this commit. It changes no Terraform workspace, so there is nothing to plan.",
				"pipeline_id": tt.want,
			}
			for k, v := range want {
				if got[0][k] != v {
					t.Errorf("%s = %v, want %v", k, got[0][k], v)
				}
			}
			if _, ok := got[0]["target_url"]; ok {
				t.Errorf("target_url = %v, want none", got[0]["target_url"])
			}
		})
	}
}

// Without a CI pipeline GitLab would create an "external" pipeline holding
// only this success, which could pass a "pipeline must succeed" merge check.
func TestSetNoWorkspacesStatusPostsNothingWithoutACIPipeline(t *testing.T) {
	for name, tt := range map[string]struct {
		pipelines []map[string]any
		jobs      []map[string]any
	}{
		"no pipeline":            {pipelines: []map[string]any{}},
		"only external pipeline": {pipelines: []map[string]any{{"id": 43, "source": "external", "status": "success"}}},
		"only a runner pipeline": {pipelines: []map[string]any{
			{"id": 44, "source": "api", "status": "success"},
			{"id": 43, "source": "external", "status": "success"},
		}, jobs: []map[string]any{
			{"id": 1, "name": "tfr:plan", "status": "success", "pipeline_id": 44},
		}},
		// Whether the API pipeline is a runner pipeline is unknown.
		"job statuses unreadable": {pipelines: []map[string]any{
			{"id": 44, "source": "api", "status": "success"},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			srv, posted := noWorkspacesServer(t, func() []map[string]any { return tt.pipelines }, tt.jobs...)
			client := newTestClient(t, srv.URL)
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()

			start := time.Now()
			err := client.SetNoWorkspacesStatus(ctx, testProject, "abc123", 101)
			if !errors.Is(err, vcs.ErrNoCIPipeline) {
				t.Fatalf("err = %v, want ErrNoCIPipeline", err)
			}
			if got := posted(); len(got) != 0 {
				t.Fatalf("posted %v, want nothing", got)
			}
			if elapsed := time.Since(start); elapsed > 5*time.Second {
				t.Fatalf("ignored the caller's deadline: took %s", elapsed)
			}
		})
	}
}

// GitLab can create the merge request pipeline after it sends the webhook.
func TestSetNoWorkspacesStatusWaitsForALatePipeline(t *testing.T) {
	visibleAfter := time.Now().Add(2 * time.Second)
	srv, posted := noWorkspacesServer(t, func() []map[string]any {
		if time.Now().Before(visibleAfter) {
			return []map[string]any{}
		}
		return []map[string]any{{"id": 77, "source": "merge_request_event", "status": "created"}}
	})
	client := newTestClient(t, srv.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if err := client.SetNoWorkspacesStatus(ctx, testProject, "abc123", 101); err != nil {
		t.Fatal(err)
	}
	if got := posted(); len(got) != 1 || got[0]["pipeline_id"] != float64(77) {
		t.Fatalf("posted %v, want one status on pipeline 77", got)
	}
}
