package gitlab

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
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

func (a *runnerAPI) CancelPipeline(ctx context.Context, projectID, pipelineID int) error {
	ctx, span := otel.Tracer("TFC").Start(ctx, "runner.CancelPipeline")
	defer span.End()

	return backoff.Retry(func() error {
		_, resp, err := a.client.Pipelines.CancelPipelineBuild(projectID, pipelineID, gogitlab.WithContext(ctx))
		return permanentError(resp, err)
	}, createBackOffWithRetries(ctx))
}

func (a *runnerAPI) GetMergeRequest(ctx context.Context, project string, iid int) (*runner.MergeRequest, error) {
	ctx, span := otel.Tracer("TFC").Start(ctx, "runner.GetMergeRequest")
	defer span.End()

	return backoff.RetryWithData(func() (*runner.MergeRequest, error) {
		mr, resp, err := a.client.MergeRequests.GetMergeRequest(project, iid, nil, gogitlab.WithContext(ctx))
		if err != nil {
			if notFound(resp, err) {
				return nil, backoff.Permanent(runner.ErrNotFound)
			}
			return nil, permanentError(resp, err)
		}
		return &runner.MergeRequest{
			State:           mr.State,
			SHA:             mr.SHA,
			ProjectID:       mr.ProjectID,
			SourceProjectID: mr.SourceProjectID,
			TargetBranch:    mr.TargetBranch,
			BaseSHA:         mr.DiffRefs.BaseSha,
			// GitLab writes "1000+" when the diff has more files than it keeps.
			Overflow:            strings.HasSuffix(mr.ChangesCount, "+"),
			DetailedMergeStatus: mr.DetailedMergeStatus,
		}, nil
	}, createBackOffWithRetries(ctx))
}

func (a *runnerAPI) GetDefaultBranch(ctx context.Context, project string) (string, error) {
	ctx, span := otel.Tracer("TFC").Start(ctx, "runner.GetDefaultBranch")
	defer span.End()

	return backoff.RetryWithData(func() (string, error) {
		p, resp, err := a.client.Projects.GetProject(project, nil, gogitlab.WithContext(ctx))
		if err != nil {
			if notFound(resp, err) {
				return "", backoff.Permanent(runner.ErrNotFound)
			}
			return "", permanentError(resp, err)
		}
		return p.DefaultBranch, nil
	}, createBackOffWithRetries(ctx))
}

func (a *runnerAPI) MergeRequestApproved(ctx context.Context, project string, iid int) (bool, error) {
	ctx, span := otel.Tracer("TFC").Start(ctx, "runner.MergeRequestApproved")
	defer span.End()

	return backoff.RetryWithData(func() (bool, error) {
		approvals, resp, err := a.client.MergeRequestApprovals.GetConfiguration(project, iid, gogitlab.WithContext(ctx))
		if err != nil {
			return false, permanentError(resp, err)
		}
		return approvals.Approved, nil
	}, createBackOffWithRetries(ctx))
}

func (a *runnerAPI) ListApprovalRules(ctx context.Context, project string, iid int) ([]runner.ApprovalRule, error) {
	ctx, span := otel.Tracer("TFC").Start(ctx, "runner.ListApprovalRules")
	defer span.End()

	return backoff.RetryWithData(func() ([]runner.ApprovalRule, error) {
		state, resp, err := a.client.MergeRequestApprovals.GetApprovalState(project, iid, gogitlab.WithContext(ctx))
		if err != nil {
			return nil, permanentError(resp, err)
		}
		rules := make([]runner.ApprovalRule, 0, len(state.Rules))
		for _, r := range state.Rules {
			rules = append(rules, runner.ApprovalRule{
				Name:              r.Name,
				Section:           r.Section,
				CodeOwner:         r.RuleType == "code_owner",
				ApprovalsRequired: r.ApprovalsRequired,
				Approved:          r.Approved,
				ApprovedBy:        len(r.ApprovedBy),
			})
		}
		return rules, nil
	}, createBackOffWithRetries(ctx))
}

func (a *runnerAPI) ListMergeRequestFiles(ctx context.Context, project string, iid int) ([]string, error) {
	ctx, span := otel.Tracer("TFC").Start(ctx, "runner.ListMergeRequestFiles")
	defer span.End()

	return backoff.RetryWithData(func() ([]string, error) {
		var files []string
		opts := &gogitlab.ListMergeRequestDiffsOptions{ListOptions: gogitlab.ListOptions{PerPage: 100, Page: 1}}
		for {
			diffs, resp, err := a.client.MergeRequests.ListMergeRequestDiffs(project, iid, opts, gogitlab.WithContext(ctx))
			if err != nil {
				return nil, permanentError(resp, err)
			}
			for _, d := range diffs {
				files = append(files, d.NewPath)
				if d.OldPath != "" && d.OldPath != d.NewPath {
					files = append(files, d.OldPath)
				}
			}
			if resp.NextPage == 0 {
				return files, nil
			}
			opts.Page = resp.NextPage
		}
	}, createBackOffWithRetries(ctx))
}

func (a *runnerAPI) CompareFiles(ctx context.Context, project, from, to string) ([]string, bool, error) {
	ctx, span := otel.Tracer("TFC").Start(ctx, "runner.CompareFiles")
	defer span.End()

	type result struct {
		files    []string
		complete bool
	}
	r, err := backoff.RetryWithData(func() (result, error) {
		opts := &gogitlab.CompareOptions{From: &from, To: &to, Straight: gogitlab.Ptr(true)}
		cmp, resp, err := a.client.Repositories.Compare(project, opts, gogitlab.WithContext(ctx))
		if err != nil {
			if notFound(resp, err) {
				return result{}, backoff.Permanent(fmt.Errorf("compare %s..%s: %w", from, to, runner.ErrNotFound))
			}
			return result{}, permanentError(resp, err)
		}
		var files []string
		for _, d := range cmp.Diffs {
			files = append(files, d.NewPath)
			if d.OldPath != "" && d.OldPath != d.NewPath {
				files = append(files, d.OldPath)
			}
		}
		// compare_timeout: the comparison went over GitLab's diff limits,
		// so the list may be missing files.
		return result{files: files, complete: !cmp.CompareTimeout}, nil
	}, createBackOffWithRetries(ctx))
	return r.files, r.complete, err
}

func (a *runnerAPI) GetBranchCommit(ctx context.Context, project, branch string) (string, error) {
	ctx, span := otel.Tracer("TFC").Start(ctx, "runner.GetBranchCommit")
	defer span.End()

	return backoff.RetryWithData(func() (string, error) {
		b, resp, err := a.client.Branches.GetBranch(project, branch, gogitlab.WithContext(ctx))
		if err != nil {
			if notFound(resp, err) {
				return "", backoff.Permanent(fmt.Errorf("branch %s: %w", branch, runner.ErrNotFound))
			}
			return "", permanentError(resp, err)
		}
		if b.Commit == nil {
			return "", backoff.Permanent(fmt.Errorf("GitLab returned branch %s without a commit", branch))
		}
		return b.Commit.ID, nil
	}, createBackOffWithRetries(ctx))
}

func (a *runnerAPI) CreateBranch(ctx context.Context, project, branch, sha string) (string, error) {
	ctx, span := otel.Tracer("TFC").Start(ctx, "runner.CreateBranch")
	defer span.End()

	b, resp, err := a.client.Branches.CreateBranch(project, &gogitlab.CreateBranchOptions{
		Branch: gogitlab.Ptr(branch),
		Ref:    gogitlab.Ptr(sha),
	}, gogitlab.WithContext(ctx), gogitlab.WithRequestRetry(noRetryAfterServerError))
	if err != nil {
		return "", permanentError(resp, err)
	}
	if b.Commit == nil {
		return "", fmt.Errorf("GitLab returned branch %s without a commit", branch)
	}
	return b.Commit.ID, nil
}

func (a *runnerAPI) DeleteBranch(ctx context.Context, project, branch string) error {
	ctx, span := otel.Tracer("TFC").Start(ctx, "runner.DeleteBranch")
	defer span.End()

	return backoff.Retry(func() error {
		resp, err := a.client.Branches.DeleteBranch(project, branch, gogitlab.WithContext(ctx))
		if err != nil {
			if notFound(resp, err) {
				return backoff.Permanent(runner.ErrNotFound)
			}
			return permanentError(resp, err)
		}
		return nil
	}, createBackOffWithRetries(ctx))
}
