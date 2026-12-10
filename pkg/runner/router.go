package runner

import (
	"context"

	"github.com/hashicorp/go-tfe"
	"github.com/zapier/tfbuddy/pkg/tfc_api"
)

// Backend is what the trigger needs from runner mode. The Router implements
// it, so a trigger finds runner mode by asking its tfc_api.ApiClient for a
// Backend: without runner mode the client is the plain Terraform Cloud one
// and the trigger takes its usual path.
type Backend interface {
	// IsRunnerWorkspace reports whether runner mode is on and the workspace
	// is on TFBUDDY_RUNNER_WORKSPACES.
	IsRunnerWorkspace(org, name string) bool
	// DetectBackend reads the root's backend at sha through the GitLab API.
	DetectBackend(ctx context.Context, project, dir, sha string) (Detection, error)
	// CanApply returns ErrNoApplyIdentity when runner mode has no apply-only
	// GitLab identity; every apply is then refused.
	CanApply() error
	// StartPipeline creates a runner pipeline and returns it as a pending run.
	StartPipeline(ctx context.Context, req PipelineRequest) (*tfe.Run, error)
	// Locks keeps the merge request locks of runner workspaces.
	Locks() LockStore
}

// Router is a tfc_api.ApiClient that sends runner run IDs to runner mode and
// every other call to Terraform Cloud unchanged.
type Router struct {
	tfc_api.ApiClient
	runner   *Client
	locks    LockStore
	settings Settings
}

var (
	_ tfc_api.ApiClient = (*Router)(nil)
	_ Backend           = (*Router)(nil)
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

// GetPlanOutput returns a runner run's tfr-summary.json instead of plan JSON.
// A runner run's Plan.ID is its run ID.
func (r *Router) GetPlanOutput(id string) ([]byte, error) {
	if IsRunID(id) {
		return r.runner.GetSummary(context.Background(), id)
	}
	return r.ApiClient.GetPlanOutput(id)
}

// GetCostEstimate has nothing for a runner run: there is no cost estimation.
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

func (r *Router) CanApply() error {
	return r.runner.CanApply()
}

func (r *Router) StartPipeline(ctx context.Context, req PipelineRequest) (*tfe.Run, error) {
	return r.runner.StartPipeline(ctx, req)
}

func (r *Router) Locks() LockStore {
	return r.locks
}
