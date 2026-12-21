package gitlab_hooks

import (
	"context"

	"github.com/hashicorp/go-tfe"
	"github.com/zapier/tfbuddy/pkg/mocks"
	"github.com/zapier/tfbuddy/pkg/runner"
)

// hookRunner is the runner router the worker's Auto Mode decisions read:
// every workspace is a runner workspace whose root declares backend "s3".
// It starts no pipeline: these tests stub the trigger that would.
type hookRunner struct {
	*mocks.MockApiClient
	// notRunner makes every workspace a Terraform Cloud one.
	notRunner bool
}

var _ runner.Backend = (*hookRunner)(nil)

func (h *hookRunner) IsRunnerWorkspace(string, string) bool { return !h.notRunner }

func (h *hookRunner) DetectBackend(context.Context, string, string, string) (runner.Detection, error) {
	return runner.Detection{Backend: runner.BackendS3, File: "terraform.tf"}, nil
}

func (h *hookRunner) DetectRoot(ctx context.Context, project, dir, sha string) (runner.Root, error) {
	d, err := h.DetectBackend(ctx, project, dir, sha)
	return runner.Root{Detection: d}, err
}

func (h *hookRunner) StartPipeline(context.Context, runner.PipelineRequest) (*tfe.Run, error) {
	panic("the worker never starts a runner pipeline itself")
}

func (h *hookRunner) CanApply() error { return nil }

func (h *hookRunner) CheckRunnerFiles(context.Context, string, int, string) error { return nil }

func (h *hookRunner) CheckApprovedHead(context.Context, string, int, string) error { return nil }

func (h *hookRunner) GuardedFiles(files []string) []string {
	return runner.Settings{GuardedPaths: runner.DefaultGuardedPaths}.Guarded(files)
}

func (h *hookRunner) Locks() runner.LockStore { return runner.UnavailableLockStore{} }
