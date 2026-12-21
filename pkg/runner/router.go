package runner

import (
	"context"
	"errors"

	"github.com/hashicorp/go-tfe"
	"github.com/zapier/tfbuddy/pkg/tfc_api"
)

// Backend is what the trigger needs from runner mode.
type Backend interface {
	IsRunnerWorkspace(org, name string) bool
	DetectBackend(ctx context.Context, project, dir, sha string) (Detection, error)
	// DetectRoot reads the root once: its backend and the exact Terraform version
	// it pins, "" when the job keeps its default image.
	DetectRoot(ctx context.Context, project, dir, sha string) (Root, error)
	StartPipeline(ctx context.Context, req PipelineRequest) (*tfe.Run, error)
	CanApply() error
	// CheckRunnerFiles refuses (ErrRefused) a merge request whose changed
	// runner files lack code owner approval at sha.
	CheckRunnerFiles(ctx context.Context, project string, iid int, sha string) error
	// CheckApprovedHead refuses (ErrRefused) unless the merge request is
	// open, comes from a branch of its own project, targets the default
	// branch, is approved by GitLab's verdict on all of its approval rules,
	// and its head is sha: what an apply checks before it creates its
	// pipeline.
	CheckApprovedHead(ctx context.Context, project string, iid int, sha string) error
	// GuardedFiles returns the files that match the guarded paths
	// (TFBUDDY_RUNNER_GUARDED_PATHS): the ones that decide what a runner
	// pipeline runs.
	GuardedFiles(files []string) []string
	Locks() LockStore
}

// RefReleaser deletes what a finished runner run no longer needs.
type RefReleaser interface {
	ReleaseRef(ctx context.Context, runID string) error
}

// ErrRunnerOff refuses runner work while runner mode is turned off.
var ErrRunnerOff = errors.New("runner mode is off")

// Router sends runner run IDs to runner mode and every other call to Terraform
// Cloud. With runner mode off it still reads runner runs, so runs that started
// before it was turned off are reported and cleaned up, but starts none.
type Router struct {
	tfc_api.ApiClient
	runner   *Client
	locks    LockStore
	settings Settings
}

var (
	_ tfc_api.ApiClient = (*Router)(nil)
	_ Backend           = (*Router)(nil)
	_ RefReleaser       = (*Router)(nil)
)

// NewRouter wraps the Terraform Cloud client.
func NewRouter(tfc tfc_api.ApiClient, runner *Client, locks LockStore, settings Settings) *Router {
	return &Router{ApiClient: tfc, runner: runner, locks: locks, settings: settings}
}

func (r *Router) GetRun(ctx context.Context, id string) (*tfe.Run, error) {
	if IsRunID(id) {
		return r.runner.GetRun(ctx, id)
	}
	return r.ApiClient.GetRun(ctx, id)
}

// GetPlanOutput returns a runner run's tfr-summary.json.
func (r *Router) GetPlanOutput(id string) ([]byte, error) {
	if IsRunID(id) {
		return r.runner.GetSummary(context.Background(), id)
	}
	return r.ApiClient.GetPlanOutput(id)
}

// GetCostEstimate has nothing for a runner run.
func (r *Router) GetCostEstimate(ctx context.Context, id string) (*tfe.CostEstimate, error) {
	if IsRunID(id) {
		return nil, nil
	}
	return r.ApiClient.GetCostEstimate(ctx, id)
}

func (r *Router) IsRunnerWorkspace(org, name string) bool {
	return r.settings.IsRunnerWorkspace(org, name)
}

func (r *Router) DetectBackend(ctx context.Context, project, dir, sha string) (Detection, error) {
	return r.runner.DetectBackend(ctx, project, dir, sha)
}

func (r *Router) DetectRoot(ctx context.Context, project, dir, sha string) (Root, error) {
	return r.runner.DetectRoot(ctx, project, dir, sha)
}

func (r *Router) CanApply() error {
	return r.runner.CanApply()
}

func (r *Router) StartPipeline(ctx context.Context, req PipelineRequest) (*tfe.Run, error) {
	if !r.settings.Enabled {
		return nil, ErrRunnerOff
	}
	return r.runner.StartPipeline(ctx, req)
}

func (r *Router) CheckRunnerFiles(ctx context.Context, project string, iid int, sha string) error {
	return r.runner.CheckRunnerFiles(ctx, project, iid, sha)
}

// CheckApprovedHead refuses everything while runner mode is off, like
// StartPipeline.
func (r *Router) CheckApprovedHead(ctx context.Context, project string, iid int, sha string) error {
	if !r.settings.Enabled {
		return ErrRunnerOff
	}
	return r.runner.CheckApprovedHead(ctx, project, iid, sha)
}

func (r *Router) GuardedFiles(files []string) []string {
	return r.settings.Guarded(files)
}

func (r *Router) ReleaseRef(ctx context.Context, runID string) error {
	if !IsRunID(runID) {
		return nil
	}
	return r.runner.ReleaseRef(ctx, runID)
}

func (r *Router) Locks() LockStore {
	return r.locks
}
