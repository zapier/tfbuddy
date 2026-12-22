package vcs

import "context"

//go:generate mockgen -source interfaces.go -destination=../mocks/mock_vcs.go -package=mocks github.com/zapier/tfbuddy/pkg/vcs

type GitClient interface {
	SupportsAggregateAutoMerge() bool
	GetAuthenticatedAccountName(ctx context.Context) (string, error)
	// GetAuthenticatedUsername returns the username of the account TFBuddy's
	// token belongs to: the author of every commit status TFBuddy posts.
	GetAuthenticatedUsername(ctx context.Context) (string, error)
	GetMergeRequestApprovals(ctx context.Context, id int, project string) (MRApproved, error)
	CreateMergeRequestComment(ctx context.Context, id int, fullPath string, comment string) error
	CreateMergeRequestCommentWithID(ctx context.Context, id int, fullPath string, comment string) (int64, error)
	UpdateMergeRequestComment(ctx context.Context, id int, noteID int64, fullPath string, comment string) error
	CreateMergeRequestDiscussion(ctx context.Context, mrID int, fullPath string, comment string) (MRDiscussionNotes, error)
	GetMergeRequest(context.Context, int, string) (DetailedMR, error)
	GetRepoFile(context.Context, string, string, string) ([]byte, error)
	// ListRepoDirectories returns every directory below dir at ref, recursively,
	// as paths relative to the repo root. A dir that does not exist at ref yields
	// no paths rather than an error.
	ListRepoDirectories(ctx context.Context, project, dir, ref string) ([]string, error)
	GetMergeRequestModifiedFiles(ctx context.Context, mrIID int, projectID string) ([]string, error)
	CloneMergeRequest(context.Context, string, MR, string) (GitRepo, error)
	UpdateMergeRequestDiscussionNote(ctx context.Context, mrIID, noteID int, project, discussionID, comment string) (MRNote, error)
	ResolveMergeRequestDiscussion(context.Context, string, int, string) error
	ResolveMergeRequestDiscussions(ctx context.Context, project string, mrIID int, workspace, action string) error
	AddMergeRequestDiscussionReply(ctx context.Context, mrIID int, project, discussionID, comment string) (MRNote, error)
	SetCommitStatus(ctx context.Context, projectWithNS string, commitSHA string, status CommitStatusOptions) (CommitStatus, error)
	SetWorkspaceStatus(ctx context.Context, status WorkspaceStatus) error
	// SetNoWorkspacesStatus posts NoWorkspacesStatusName as a success on the
	// commit's CI pipeline. It never creates a pipeline for it: when the commit
	// has no CI pipeline it posts nothing and returns ErrNoCIPipeline, because
	// a pipeline holding only that success could pass a "pipeline must
	// succeed" merge check.
	SetNoWorkspacesStatus(ctx context.Context, project, commitSHA string, mrIID int) error
	GetPipelinesForCommit(ctx context.Context, projectWithNS string, commitSHA string) ([]ProjectPipeline, error)
	GetCommitJobStatuses(ctx context.Context, projectWithNS string, commitSHA string) ([]CommitJobStatus, error)
	// GetAllCommitJobStatuses also returns superseded statuses.
	GetAllCommitJobStatuses(ctx context.Context, projectWithNS string, commitSHA string) ([]CommitJobStatus, error)
	GetProjectSettings(ctx context.Context, projectWithNS string) (ProjectSettings, error)
	// GetOldRunUrls lists the earlier runs of a workspace and action for the
	// run's final comment and, when old comments are deleted, deletes them.
	// rootCommentID is the comment the trigger posted when it started the run
	// with ID runID. Comments of a newer run are left alone. It returns
	// ErrRunSuperseded when the run's own comments were already replaced.
	GetOldRunUrls(ctx context.Context, mrIID int, project string, rootCommentID int, runID string, workspace string, action string) (string, error)
	MergeMR(ctx context.Context, mrIID int, project string) error
	MergeMRAtSHA(ctx context.Context, mrIID int, project, expectedSHA string) error
	// GetMergeRequestCommits returns every commit on a merge request.
	GetMergeRequestCommits(ctx context.Context, mrIID int, project string) ([]MRCommit, error)
	// GetMergeRequestChanges returns the files a merge request changes and
	// the commits its diff is between, all from one version of its diff.
	GetMergeRequestChanges(ctx context.Context, mrIID int, project string) (*MRChanges, error)
	// SetClassStatus publishes the TFR/class commit status of an Auto Mode
	// merge request.
	SetClassStatus(ctx context.Context, status ClassStatus) error
	// GetPipelineJobs returns the latest run of every CI job in a pipeline.
	// Commit statuses posted through the API, TFBuddy's own included, are not
	// jobs and are not returned.
	GetPipelineJobs(ctx context.Context, projectWithNS string, pipelineID int) ([]PipelineJob, error)
}

// PipelineJob is one CI job of a pipeline, as GitLab ran it.
type PipelineJob interface {
	GetID() int
	GetName() string
	GetStatus() string
}
type GitRepo interface {
	FetchUpstreamBranch(string) error
	GetMergeBase(oldest, newest string) (string, error)
	GetModifiedFileNamesBetweenCommits(oldest, newest string) ([]string, error)
	GetLocalDirectory() string
}
type MRApproved interface {
	IsApproved() bool
	// GetApprovers returns the usernames of everyone whose approval the MR
	// currently has.
	GetApprovers() []string
}

type MRDiscussion interface {
	GetDiscussionID() string
}
type MRDiscussionNotes interface {
	GetMRNotes() []MRNote
	MRDiscussion
}
type MRNote interface {
	GetNoteID() int64
}
type DetailedMR interface {
	HasConflicts() bool
	// IsDraft reports whether the merge request is a Draft, which GitLab and
	// GitHub both refuse to merge.
	IsDraft() bool
	MR
	GetWebURL() string
	GetTitle() string
	GetState() string
	// GetHeadSHA returns the commit the merge request's diff ends at, as the
	// VCS last computed it.
	GetHeadSHA() string
}
type MR interface {
	MRBranches
	GetAuthor() MRAuthor
	GetInternalID() int
}
type MRBranches interface {
	GetSourceBranch() string
	GetTargetBranch() string
}
type MRAuthor interface {
	GetUsername() string
}

type CommitStatusOptions interface {
	GetName() string
	GetContext() string
	GetTargetURL() string
	GetDescription() string
	GetState() string
	GetPipelineID() int
}

type CommitStatus interface {
	Info() string
}

type ProjectPipeline interface {
	GetSource() string
	// GetRef returns the ref the pipeline ran for: a branch, or a merge
	// request's refs/merge-requests/<iid>/... ref.
	GetRef() string
	GetID() int
	GetStatus() string
	// GetWebURL returns the pipeline's browser URL, which may be empty.
	GetWebURL() string
}

// ProjectSettings exposes the repository settings TFBuddy reads to decide how
// strict to be, rather than duplicating them in TFBuddy's own configuration.
type ProjectSettings interface {
	OnlyAllowMergeIfPipelineSucceeds() bool
	// GetDefaultBranch returns the project's default branch, or "" for a
	// project without one (an empty repository).
	GetDefaultBranch() string
}

// CommitJobStatus is a single entry in a commit's status list: either a real CI
// job or an external status posted through the commit status API (which is how
// TFBuddy publishes its own TFC/* statuses).
type CommitJobStatus interface {
	// GetID returns the status's ID. GitLab gives a newer status a higher
	// ID, so it tells the latest of several statuses with one name apart.
	GetID() int
	GetName() string
	GetStatus() string
	GetPipelineID() int
	GetAllowFailure() bool
	// GetAuthor returns the username of whoever posted the status, or "" when
	// the API did not say. Anyone with Developer access can post a status
	// with any name, so only the author tells TFBuddy's own statuses apart.
	GetAuthor() string
}

type Project interface {
	GetPathWithNamespace() string
}
type MRCommentEvent interface {
	GetProject() Project
	GetMR() MR
	GetAttributes() MRAttributes
	GetLastCommit() Commit
}

type MRAttributes interface {
	GetNote() string
	GetType() string
	MRDiscussion
}

type Commit interface {
	GetSHA() string
}
