package vcs

import "errors"

// CommitState is the provider-agnostic state of a TFBuddy commit status.
// GitLab maps these onto gogitlab.BuildStateValue. The set is deliberately
// limited to the values GitLab's commit status API accepts:
//
//	values: %w[pending running success failed canceled skipped]
type CommitState string

const (
	CommitStatePending  CommitState = "pending"
	CommitStateRunning  CommitState = "running"
	CommitStateSuccess  CommitState = "success"
	CommitStateFailed   CommitState = "failed"
	CommitStateCanceled CommitState = "canceled"
	CommitStateSkipped  CommitState = "skipped"
)

// WorkspaceStatus is one TFC/<action>/<workspace> commit status. It carries
// everything a VCS needs to place the status on the right pipeline without
// exposing provider types to callers in pkg/tfc_trigger.
type WorkspaceStatus struct {
	Project         string // path with namespace
	CommitSHA       string
	MergeRequestIID int
	Workspace       string
	Action          string // "plan" or "apply"
	State           CommitState
	Description     string // optional; falls back to a per-state default
	TargetURL       string // optional; the TFC run URL once one exists
	// StatusPrefix replaces "TFC/" in the status name when set.
	StatusPrefix string
}

const (
	// NoWorkspacesStatusName names the commit status TFBuddy posts on a merge
	// request commit that changes no workspace, so a CI job that waits for a
	// TFBuddy status (`tfbuddy tfc status`) knows TFBuddy saw the commit.
	//
	// It starts with CommitStatusPrefix, which that job counts and the apply
	// gate skips like every other TFBuddy status. It has no workspace part, so
	// nothing reads it as a TFC/<action>/<workspace> status, and GitLab keys
	// commit statuses by name, so it never updates a plan or apply status.
	NoWorkspacesStatusName = CommitStatusPrefix + "no-workspaces"
	// NoWorkspacesStatusDescription is that status's description.
	NoWorkspacesStatusDescription = "TFBuddy saw this commit. It changes no Terraform workspace, so there is nothing to plan."
)

// ErrNoCIPipeline is returned when a commit has no CI pipeline to post a
// status onto.
var ErrNoCIPipeline = errors.New("the commit has no CI pipeline")
