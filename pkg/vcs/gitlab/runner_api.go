package gitlab

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/cenkalti/backoff/v4"
	"github.com/zapier/tfbuddy/pkg/runner"
	gogitlab "gitlab.com/gitlab-org/api/client-go"
	"go.opentelemetry.io/otel"
)

// WebBaseURL is the GitLab web root. NewGitlabClient uses the client
// library's default API URL, https://gitlab.com/api/v4/, so the web root is
// gitlab.com; runner mode links commit statuses to pipelines under it.
const WebBaseURL = "https://gitlab.com"

// RunnerAPI returns the GitLab access runner mode needs.
func (c *GitlabClient) RunnerAPI() runner.GitLabAPI {
	return &runnerAPI{client: c.client}
}

type runnerAPI struct {
	client *gogitlab.Client
}

var _ runner.GitLabAPI = (*runnerAPI)(nil)

// ErrSameApplyToken means the runner apply token is TFBuddy's own GitLab
// token, which would let a plan pipeline pass a trust meant for applies.
var ErrSameApplyToken = errors.New("the runner apply token is TFBuddy's own GitLab token: runner applies need a separate GitLab identity")

// RunnerApplyAPI returns what runner mode creates apply pipelines with: a
// GitLab client of its own, on the same GitLab as c, authenticated with the
// apply-only identity's token. It can only create pipelines; runner mode
// reads every pipeline, job and artifact with TFBuddy's own client.
//
// It refuses an empty token (runner.ErrNoApplyIdentity) and TFBuddy's own
// token (ErrSameApplyToken), so an apply never runs as the identity that
// creates plan pipelines. Its errors never contain the token.
func (c *GitlabClient) RunnerApplyAPI(token string) (runner.PipelineCreator, error) {
	if token == "" {
		return nil, runner.ErrNoApplyIdentity
	}
	if token == c.token {
		return nil, ErrSameApplyToken
	}
	client, err := gogitlab.NewClient(token, gogitlab.WithBaseURL(c.client.BaseURL().String()))
	if err != nil {
		return nil, errors.New("could not create the runner apply GitLab client")
	}
	return runnerApplyAPI{api: &runnerAPI{client: client}}, nil
}

// runnerApplyAPI exposes only CreatePipeline of the apply identity's client.
type runnerApplyAPI struct {
	api *runnerAPI
}

func (a runnerApplyAPI) CreatePipeline(ctx context.Context, project, ref string, vars []runner.Variable) (*runner.Pipeline, error) {
	return a.api.CreatePipeline(ctx, project, ref, vars)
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
				if notFound(resp, err) {
					return nil, nil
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

func (a *runnerAPI) GetFile(ctx context.Context, project, file, ref string) ([]byte, error) {
	ctx, span := otel.Tracer("TFC").Start(ctx, "runner.GetFile")
	defer span.End()

	return backoff.RetryWithData(func() ([]byte, error) {
		b, resp, err := a.client.RepositoryFiles.GetRawFile(project, file, &gogitlab.GetRawFileOptions{Ref: &ref}, gogitlab.WithContext(ctx))
		return b, permanentError(resp, err)
	}, createBackOffWithRetries(ctx))
}

// noRetryAfterServerError replaces the client library's own retry check,
// which retries every 5xx. After a 5xx or a lost response GitLab may already
// have created the pipeline, and a retry would start a second plan or apply.
// Only 429 is retried: GitLab refused that request without acting on it.
func noRetryAfterServerError(ctx context.Context, resp *http.Response, err error) (bool, error) {
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	return err == nil && resp != nil && resp.StatusCode == http.StatusTooManyRequests, nil
}

// CreatePipeline is the one call here that is never retried after GitLab
// may have acted on it (see noRetryAfterServerError).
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
				jobs = append(jobs, runner.Job{ID: j.ID, Name: j.Name, Status: j.Status})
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

	return backoff.RetryWithData(func() ([]byte, error) {
		r, resp, err := a.client.Jobs.DownloadSingleArtifactsFile(projectID, jobID, file, gogitlab.WithContext(ctx))
		if err != nil {
			if notFound(resp, err) {
				return nil, backoff.Permanent(runner.ErrNotFound)
			}
			return nil, permanentError(resp, err)
		}
		b, err := io.ReadAll(io.LimitReader(r, maxBytes))
		if err != nil {
			return nil, backoff.Permanent(fmt.Errorf("could not read %s: %w", file, err))
		}
		return b, nil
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
	return out
}
