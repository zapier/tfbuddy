package tfc_trigger

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/zapier/tfbuddy/internal/config"
)

// Terraform Cloud is the default: the question is only whether the runner
// takes the workspace, and with runner mode off it never does.
func TestRunnerTakesWorkspaceLeavesEverythingElseToTerraformCloud(t *testing.T) {
	tr := &TFCTrigger{
		cfg:    &TFCTriggerOptions{Action: PlanAction, VcsProvider: "gitlab"},
		appCfg: config.Config{},
	}
	runner, err := tr.runnerTakesWorkspace(context.Background(), &TFCWorkspace{Name: "service-tfbuddy", Organization: "zapier-test"})
	require.NoError(t, err)
	assert.False(t, runner)
}

// Runner mode is GitLab only. Switched on where it is not implemented, it fails
// rather than letting an engine that cannot run the workspace try.
func TestRunnerTakesWorkspaceFailsForGitHub(t *testing.T) {
	tr := &TFCTrigger{
		cfg:    &TFCTriggerOptions{Action: PlanAction, VcsProvider: "github"},
		appCfg: config.Config{RunnerEnabled: true},
	}
	_, err := tr.runnerTakesWorkspace(context.Background(), &TFCWorkspace{Name: "service-tfbuddy", Organization: "zapier-test"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "runner mode is not implemented for github")
}
