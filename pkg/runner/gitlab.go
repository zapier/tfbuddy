package runner

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Actions a runner pipeline can run (TFR_ACTION).
const (
	ActionPlan  = "plan"
	ActionApply = "apply"
)

// JobName is the CI job that runs action and writes the summary artifact.
func JobName(action string) string {
	return "tfr:" + action
}

// ErrNotFound is returned by GitLabAPI when the object does not exist, or,
// for a pipeline, when TFBuddy can no longer read it.
var ErrNotFound = errors.New("not found")

// Pipeline is the part of a GitLab pipeline runner mode reads.
type Pipeline struct {
	ID        int
	ProjectID int
	Status    string
	Ref       string
	SHA       string
	WebURL    string
	CreatedAt time.Time
	// FinishedAt is zero until the pipeline finishes.
	FinishedAt time.Time
}

// Job is the part of a GitLab CI job runner mode reads.
type Job struct {
	ID     int
	Name   string
	Status string
	// FinishedAt is zero until the job finishes.
	FinishedAt time.Time
}

// Variable is one pipeline variable.
type Variable struct {
	Key   string
	Value string
}

// GitLabAPI is the GitLab access runner mode needs. The GitLab client
// implements it (gitlab.GitlabClient.RunnerAPI); tests use a fake.
type GitLabAPI interface {
	// ListDirectoryFiles returns the names of the files directly in dir at
	// ref, not recursively. A dir that does not exist, or a project or commit
	// it can't read, is an error, never an empty listing.
	ListDirectoryFiles(ctx context.Context, project, dir, ref string) ([]string, error)
	// GetFile returns a file's content at ref.
	GetFile(ctx context.Context, project, file, ref string) ([]byte, error)
	// CreatePipeline creates a pipeline on ref. It is not retried: a retry
	// after a lost response would start a second pipeline.
	CreatePipeline(ctx context.Context, project, ref string, vars []Variable) (*Pipeline, error)
	// GetPipeline returns ErrNotFound when the pipeline was deleted or can no
	// longer be read.
	GetPipeline(ctx context.Context, projectID, pipelineID int) (*Pipeline, error)
	// ListPipelineJobs returns the latest attempt of every job.
	ListPipelineJobs(ctx context.Context, projectID, pipelineID int) ([]Job, error)
	// GetJobArtifact returns one file of a job's artifacts, or ErrNotFound.
	GetJobArtifact(ctx context.Context, projectID, jobID int, file string, maxBytes int64) ([]byte, error)
}

// PipelineRequest is one runner run TFBuddy asks for.
type PipelineRequest struct {
	// Project is the merge request's project path; the pipeline runs there.
	Project string
	// Ref is the merge request's source branch.
	Ref             string
	Action          string
	Dir             string
	Organization    string
	Workspace       string
	MergeRequestIID int
	// SHA is the exact commit the job must plan or apply.
	SHA string
}

var workspacePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Validate refuses a request that the CI job could misread. Dir and
// Workspace come from the merge request's own .tfbuddy.yaml, as they do for
// Terraform Cloud runs, so they are checked for shape here and the job checks
// them again before it assumes any role.
func (r PipelineRequest) Validate() error {
	switch {
	case r.Project == "":
		return errors.New("no project")
	case r.Ref == "":
		return errors.New("no source branch")
	case r.Action != ActionPlan && r.Action != ActionApply:
		return fmt.Errorf("action %q is neither plan nor apply", r.Action)
	case !workspacePattern.MatchString(r.Workspace):
		return fmt.Errorf("workspace name %q has characters other than letters, digits, - and _", r.Workspace)
	case r.MergeRequestIID <= 0:
		return errors.New("no merge request")
	case !shaPattern.MatchString(strings.ToLower(r.SHA)):
		return fmt.Errorf("commit %q is not a full SHA", r.SHA)
	}
	clean := path.Clean(r.Dir)
	if r.Dir == "" || clean == "." || clean != strings.TrimSuffix(r.Dir, "/") || path.IsAbs(clean) ||
		clean == ".." || strings.HasPrefix(clean, "../") {
		return fmt.Errorf("directory %q is not a clean path inside the repository", r.Dir)
	}
	return nil
}

// Variables returns the TFR_* pipeline variables of contract section 2, in a
// fixed order.
func (r PipelineRequest) Variables() []Variable {
	return []Variable{
		{Key: "TFR_ACTION", Value: r.Action},
		{Key: "TFR_DIR", Value: path.Clean(r.Dir)},
		{Key: "TFR_WORKSPACE", Value: r.Workspace},
		{Key: "TFR_MR_IID", Value: strconv.Itoa(r.MergeRequestIID)},
		{Key: "TFR_SHA", Value: strings.ToLower(r.SHA)},
	}
}
