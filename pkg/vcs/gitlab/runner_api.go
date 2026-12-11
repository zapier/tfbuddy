package gitlab

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"github.com/cenkalti/backoff/v4"
	"github.com/zapier/tfbuddy/pkg/runner"
	gogitlab "gitlab.com/gitlab-org/api/client-go"
	"go.opentelemetry.io/otel"
)

// WebBaseURL is the web root of NewGitlabClient's default API URL.
const WebBaseURL = "https://gitlab.com"

// RunnerAPI returns the GitLab access runner mode needs.
func (c *GitlabClient) RunnerAPI() runner.GitLabAPI {
	return &runnerAPI{client: c.client}
}

type runnerAPI struct {
	client *gogitlab.Client
}

var _ runner.GitLabAPI = (*runnerAPI)(nil)

// ErrSameApplyToken means the apply token belongs to TFBuddy's own user.
var ErrSameApplyToken = errors.New("the runner apply token belongs to TFBuddy's own GitLab user: runner applies need a separate GitLab identity")

// RunnerApplyAPI returns a pipeline creator for the apply identity, on the
// same GitLab as c. It refuses an empty token and TFBuddy's own token.
func (c *GitlabClient) RunnerApplyAPI(token string) (runner.PipelineCreator, error) {
	if token == "" {
		return nil, runner.ErrNoApplyIdentity
	}
	if token == c.token {
		return nil, ErrSameApplyToken
	}
	client, err := gogitlab.NewClient(token, gogitlab.WithBaseURL(c.client.BaseURL().String()))
	if err != nil {
		// The client library's error could carry request details; never the token.
		return nil, errors.New("could not create the runner apply GitLab client")
	}
	return &runnerApplyAPI{api: &runnerAPI{client: client}, own: c.client}, nil
}

// runnerApplyAPI can only create pipelines.
type runnerApplyAPI struct {
	api *runnerAPI
	own *gogitlab.Client

	mu      sync.Mutex
	checked bool
}

func (a *runnerApplyAPI) CreatePipeline(ctx context.Context, project, ref string, vars []runner.Variable) (*runner.Pipeline, error) {
	if err := a.checkSeparateUser(ctx); err != nil {
		return nil, err
	}
	return a.api.CreatePipeline(ctx, project, ref, vars)
}

// checkSeparateUser refuses a second token of TFBuddy's own GitLab user,
// which would let plan pipelines carry the apply identity.
func (a *runnerApplyAPI) checkSeparateUser(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.checked {
		return nil
	}
	own, _, err := a.own.Users.CurrentUser(gogitlab.WithContext(ctx))
	if err != nil {
		return fmt.Errorf("could not confirm the runner apply identity: %w", err)
	}
	apply, _, err := a.api.client.Users.CurrentUser(gogitlab.WithContext(ctx))
	if err != nil {
		return fmt.Errorf("could not confirm the runner apply identity: %w", err)
	}
	if own.ID == apply.ID {
		return ErrSameApplyToken
	}
	a.checked = true
	return nil
}

func notFound(resp *gogitlab.Response, err error) bool {
	return errors.Is(err, gogitlab.ErrNotFound) || (resp != nil && resp.StatusCode == http.StatusNotFound)
}

func (a *runnerAPI) ListDirectoryFiles(ctx context.Context, project, dir, ref string) ([]string, error) {
	ctx, span := otel.Tracer("TFC").Start(ctx, "runner.ListDirectoryFiles")
	defer span.End()

	return backoff.RetryWithData(func() ([]string, error) {
		var names []string
		opts := &gogitlab.ListTreeOptions{
			ListOptions: gogitlab.ListOptions{PerPage: 100, Page: 1},
			Path:        &dir,
			Ref:         &ref,
		}
		for {
			nodes, resp, err := a.client.Repositories.ListTree(project, opts, gogitlab.WithContext(ctx))
			if err != nil {
				// Fail closed: a 404 may also mean an unreadable project or
				// commit.
				if notFound(resp, err) {
					return nil, backoff.Permanent(fmt.Errorf("%s not found at %s: %w", dir, ref, runner.ErrNotFound))
				}
				return nil, permanentError(resp, err)
			}
			for _, n := range nodes {
				if n.Type == "blob" {
					names = append(names, n.Name)
				}
			}
			if resp.NextPage == 0 {
				return names, nil
			}
			opts.Page = resp.NextPage
		}
	}, createBackOffWithRetries(ctx))
}

// GetFile streams the raw file into a capped buffer, so an oversized file is
// never held in memory whole.
func (a *runnerAPI) GetFile(ctx context.Context, project, file, ref string, maxBytes int64) ([]byte, error) {
	ctx, span := otel.Tracer("TFC").Start(ctx, "runner.GetFile")
	defer span.End()

	u := fmt.Sprintf("projects/%s/repository/files/%s/raw", gogitlab.PathEscape(project), gogitlab.PathEscape(file))
	return backoff.RetryWithData(func() ([]byte, error) {
		req, err := a.client.NewRequest(http.MethodGet, u, &gogitlab.GetRawFileOptions{Ref: &ref}, []gogitlab.RequestOptionFunc{gogitlab.WithContext(ctx)})
		if err != nil {
			return nil, backoff.Permanent(err)
		}
		buf := &cappedBuffer{max: maxBytes}
		resp, err := a.client.Do(req, buf)
		if err != nil && !errors.Is(err, errCapReached) {
			return nil, permanentError(resp, err)
		}
		return buf.b.Bytes(), nil
	}, createBackOffWithRetries(ctx))
}

var errCapReached = errors.New("size limit reached")

type cappedBuffer struct {
	b   bytes.Buffer
	max int64
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	room := c.max - int64(c.b.Len())
	if int64(len(p)) <= room {
		return c.b.Write(p)
	}
	if room > 0 {
		c.b.Write(p[:room])
	}
	return int(max(room, 0)), errCapReached
}

// noRetryAfterServerError retries only 429: after a 5xx GitLab may already
// have created the pipeline.
func noRetryAfterServerError(ctx context.Context, resp *http.Response, err error) (bool, error) {
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	return err == nil && resp != nil && resp.StatusCode == http.StatusTooManyRequests, nil
}

func (a *runnerAPI) CreatePipeline(ctx context.Context, project, ref string, vars []runner.Variable) (*runner.Pipeline, error) {
	ctx, span := otel.Tracer("TFC").Start(ctx, "runner.CreatePipeline")
	defer span.End()

	variables := make([]*gogitlab.PipelineVariableOptions, 0, len(vars))
	for _, v := range vars {
		variables = append(variables, &gogitlab.PipelineVariableOptions{
			Key:          gogitlab.Ptr(v.Key),
			Value:        gogitlab.Ptr(v.Value),
			VariableType: gogitlab.Ptr(gogitlab.EnvVariableType),
		})
	}
	p, resp, err := a.client.Pipelines.CreatePipeline(project, &gogitlab.CreatePipelineOptions{
		Ref:       gogitlab.Ptr(ref),
		Variables: &variables,
	}, gogitlab.WithContext(ctx), gogitlab.WithRequestRetry(noRetryAfterServerError))
	if err != nil {
		return nil, permanentError(resp, err)
	}
	return toRunnerPipeline(p), nil
}

func (a *runnerAPI) GetPipeline(ctx context.Context, projectID, pipelineID int) (*runner.Pipeline, error) {
	ctx, span := otel.Tracer("TFC").Start(ctx, "runner.GetPipeline")
	defer span.End()

	return backoff.RetryWithData(func() (*runner.Pipeline, error) {
		p, resp, err := a.client.Pipelines.GetPipeline(projectID, pipelineID, gogitlab.WithContext(ctx))
		if err != nil {
			// Gone for good, so polling must stop.
			if notFound(resp, err) || (resp != nil && resp.StatusCode == http.StatusForbidden) {
				return nil, backoff.Permanent(runner.ErrNotFound)
			}
			return nil, permanentError(resp, err)
		}
		return toRunnerPipeline(p), nil
	}, createBackOffWithRetries(ctx))
}

func (a *runnerAPI) ListPipelineJobs(ctx context.Context, projectID, pipelineID int) ([]runner.Job, error) {
	ctx, span := otel.Tracer("TFC").Start(ctx, "runner.ListPipelineJobs")
	defer span.End()

	return backoff.RetryWithData(func() ([]runner.Job, error) {
		var jobs []runner.Job
		opts := &gogitlab.ListJobsOptions{ListOptions: gogitlab.ListOptions{PerPage: 100, Page: 1}}
		for {
			page, resp, err := a.client.Jobs.ListPipelineJobs(projectID, pipelineID, opts, gogitlab.WithContext(ctx))
			if err != nil {
				return nil, permanentError(resp, err)
			}
			for _, j := range page {
				job := runner.Job{ID: j.ID, Name: j.Name, Status: j.Status}
				if j.FinishedAt != nil {
					job.FinishedAt = *j.FinishedAt
				}
				jobs = append(jobs, job)
			}
			if resp.NextPage == 0 {
				return jobs, nil
			}
			opts.Page = resp.NextPage
		}
	}, createBackOffWithRetries(ctx))
}

func (a *runnerAPI) GetJobArtifact(ctx context.Context, projectID, jobID int, file string, maxBytes int64) ([]byte, error) {
	ctx, span := otel.Tracer("TFC").Start(ctx, "runner.GetJobArtifact")
	defer span.End()

	u := fmt.Sprintf("projects/%d/jobs/%d/artifacts/%s", projectID, jobID, file)
	return backoff.RetryWithData(func() ([]byte, error) {
		req, err := a.client.NewRequest(http.MethodGet, u, nil, []gogitlab.RequestOptionFunc{gogitlab.WithContext(ctx)})
		if err != nil {
			return nil, backoff.Permanent(err)
		}
		// Streamed into a capped buffer: the library's helper holds the whole
		// artifact in memory.
		buf := &cappedBuffer{max: maxBytes}
		resp, err := a.client.Do(req, buf)
		if err != nil && !errors.Is(err, errCapReached) {
			if notFound(resp, err) || (resp != nil && resp.StatusCode == http.StatusForbidden) {
				return nil, backoff.Permanent(runner.ErrNotFound)
			}
			return nil, permanentError(resp, err)
		}
		return buf.b.Bytes(), nil
	}, createBackOffWithRetries(ctx))
}

func toRunnerPipeline(p *gogitlab.Pipeline) *runner.Pipeline {
	out := &runner.Pipeline{
		ID:        p.ID,
		ProjectID: p.ProjectID,
		Status:    p.Status,
		Ref:       p.Ref,
		SHA:       p.SHA,
		WebURL:    p.WebURL,
	}
	if p.CreatedAt != nil {
		out.CreatedAt = *p.CreatedAt
	}
	if p.FinishedAt != nil {
		out.FinishedAt = *p.FinishedAt
	}
	return out
}
