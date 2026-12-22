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

// ErrNotFound means the object doesn't exist or can no longer be read.
var ErrNotFound = errors.New("not found")

// Pipeline is the part of a GitLab pipeline runner mode reads.
type Pipeline struct {
	ID         int
	ProjectID  int
	Status     string
	Ref        string
	SHA        string
	WebURL     string
	CreatedAt  time.Time
	FinishedAt time.Time
}

// Job is the part of a GitLab CI job runner mode reads.
type Job struct {
	ID         int
	Name       string
	Status     string
	FinishedAt time.Time
}

// Variable is one pipeline variable.
type Variable struct {
	Key   string
	Value string
}

// MergeRequest is the part of a GitLab merge request runner mode checks.
type MergeRequest struct {
	State string
	// SHA is the head of the merge request's latest diff.
	SHA             string
	ProjectID       int
	SourceProjectID int
	TargetBranch    string
	// Overflow means the diff has more files than GitLab lists.
	Overflow bool
	// DetailedMergeStatus is GitLab's detailed_merge_status, such as
	// "approvals_syncing" while it settles the approvals after a push.
	DetailedMergeStatus string
}

// ApprovalRule is one rule of a merge request's approval state.
type ApprovalRule struct {
	// Name is the CODEOWNERS pattern of a code owner rule.
	Name              string
	Section           string
	CodeOwner         bool
	ApprovalsRequired int
	Approved          bool
	// ApprovedBy counts the rule's eligible approvers who approved.
	ApprovedBy int
}

// GitLabAPI is the GitLab access runner mode needs.
type GitLabAPI interface {
	// A missing or unreadable dir is an error, never an empty listing.
	ListDirectoryFiles(ctx context.Context, project, dir, ref string) ([]string, error)
	// Returns at most maxBytes bytes.
	GetFile(ctx context.Context, project, file, ref string, maxBytes int64) ([]byte, error)
	PipelineCreator
	// Returns ErrNotFound when the pipeline is gone or unreadable.
	GetPipeline(ctx context.Context, projectID, pipelineID int) (*Pipeline, error)
	ListPipelineJobs(ctx context.Context, projectID, pipelineID int) ([]Job, error)
	GetJobArtifact(ctx context.Context, projectID, jobID int, file string, maxBytes int64) ([]byte, error)
	CancelPipeline(ctx context.Context, projectID, pipelineID int) error

	GetMergeRequest(ctx context.Context, project string, iid int) (*MergeRequest, error)
	// Returns "" when the project has no default branch.
	GetDefaultBranch(ctx context.Context, project string) (string, error)
	// MergeRequestApproved is GitLab's verdict on all of the merge request's
	// approval rules.
	MergeRequestApproved(ctx context.Context, project string, iid int) (bool, error)
	ListApprovalRules(ctx context.Context, project string, iid int) ([]ApprovalRule, error)
	// Old and new paths of every file in the merge request's latest diff.
	ListMergeRequestFiles(ctx context.Context, project string, iid int) ([]string, error)

	// Returns the commit the branch points at.
	GetBranchCommit(ctx context.Context, project, branch string) (string, error)
	// Returns the commit the new branch points at. Not retried, like
	// CreatePipeline.
	CreateBranch(ctx context.Context, project, branch, sha string) (string, error)
	// Returns ErrNotFound when the branch is already gone. project is a path
	// or a numeric ID.
	DeleteBranch(ctx context.Context, project, branch string) error
}

// PipelineCreator creates pipelines.
type PipelineCreator interface {
	// Not retried: a retry after a lost response could start a second
	// pipeline.
	CreatePipeline(ctx context.Context, project, ref string, vars []Variable) (*Pipeline, error)
}

// PipelineRequest is one runner run TFBuddy asks for.
type PipelineRequest struct {
	Project string
	// Ref is the merge request's source branch. A plan runs there; an apply
	// runs on a branch TFBuddy creates at SHA.
	Ref             string
	Action          string
	Dir             string
	Organization    string
	Workspace       string
	MergeRequestIID int
	// SHA is the exact commit the job must run.
	SHA string
	// TerraformVersion is the exact x.y.z the workspace root pins in its
	// required_version, and empty when the job keeps its default image. The
	// job picks its image from it; a range never reaches here.
	TerraformVersion string
	// AutoMode marks a pipeline of an Auto Mode merge request, and Class is
	// its change class, which the job passes to its class policy as
	// TFR_CLASS. An Auto Mode pipeline is refused without a class, and a
	// class without AutoMode is refused too, so a Manual Mode pipeline never
	// carries one.
	AutoMode bool
	Class    string
}

var workspacePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// ClassPattern is what a change class may look like: lowercase letters,
// digits and dashes, starting with a letter or digit. A policy reads it from
// TFR_CLASS without any quoting.
var ClassPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// ClassVariable is the pipeline variable that carries the change class of an
// Auto Mode pipeline.
const ClassVariable = "TFR_CLASS"

// Validate refuses a request the CI job could misread.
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
	case r.AutoMode && r.Class == "":
		return errors.New("an Auto Mode pipeline needs a change class")
	case !r.AutoMode && r.Class != "":
		return fmt.Errorf("change class %q is only for an Auto Mode pipeline", r.Class)
	case r.Class != "" && !ClassPattern.MatchString(r.Class):
		return fmt.Errorf("change class %q has characters other than lowercase letters, digits and -", r.Class)
	}
	clean := path.Clean(r.Dir)
	if r.Dir == "" || clean == "." || clean != strings.TrimSuffix(r.Dir, "/") || path.IsAbs(clean) ||
		clean == ".." || strings.HasPrefix(clean, "../") {
		return fmt.Errorf("directory %q is not a clean path inside the repository", r.Dir)
	}
	if r.TerraformVersion != "" && !exactVersionPattern.MatchString(r.TerraformVersion) {
		return fmt.Errorf("terraform version %q is not an exact x.y.z", r.TerraformVersion)
	}
	return nil
}

// Variables returns the TFR_* pipeline variables in a fixed order.
func (r PipelineRequest) Variables() []Variable {
	vars := []Variable{
		{Key: "TFR_ACTION", Value: r.Action},
		{Key: "TFR_DIR", Value: path.Clean(r.Dir)},
		{Key: "TFR_WORKSPACE", Value: r.Workspace},
		{Key: "TFR_MR_IID", Value: strconv.Itoa(r.MergeRequestIID)},
		{Key: "TFR_SHA", Value: strings.ToLower(r.SHA)},
	}
	// Only for an Auto Mode pipeline: a job without it gets only the
	// policies every job enforces.
	if r.Class != "" {
		vars = append(vars, Variable{Key: ClassVariable, Value: r.Class})
	}
	// Only when the root pins one: the job files select an image with
	// `if: '$TFR_TERRAFORM_VERSION == "<version>"'`, and no variable means the
	// job's own default image.
	if r.TerraformVersion != "" {
		vars = append(vars, Variable{Key: "TFR_TERRAFORM_VERSION", Value: r.TerraformVersion})
	}
	return vars
}
