package runner

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zapier/tfbuddy/internal/config"
)

const exampleWS = "services-example-staging-us-east-1"

func TestSettingsGuardedRepos(t *testing.T) {
	s := NewSettings(config.Config{RunnerGuardedRepos: []string{" Zapier/Terraform-Organization ", "", " "}})
	assert.Equal(t, []string{"zapier/terraform-organization"}, s.GuardedRepos)
	assert.True(t, s.PlanNeedsApproval("zapier/terraform-organization"))
	assert.True(t, s.PlanNeedsApproval("ZAPIER/terraform-organization"))
	assert.False(t, s.PlanNeedsApproval("zapier/terraform-services"))
	assert.False(t, s.PlanNeedsApproval("zapier/terraform-organization-other"), "no prefix match")
	assert.False(t, NewSettings(config.Config{}).PlanNeedsApproval("zapier/terraform-organization"), "empty by default")
}

func TestSettingsGating(t *testing.T) {
	tests := []struct {
		name string
		cfg  config.Config
		org  string
		ws   string
		want bool
	}{
		{
			name: "off by default, even for a listed workspace",
			cfg:  config.Config{RunnerWorkspaces: []string{exampleWS}, DefaultTFCOrganization: "zapier"},
			org:  "zapier", ws: exampleWS, want: false,
		},
		{
			name: "on and listed without an organization",
			cfg:  config.Config{RunnerEnabled: true, RunnerWorkspaces: []string{exampleWS}, DefaultTFCOrganization: "zapier"},
			org:  "zapier", ws: exampleWS, want: true,
		},
		{
			name: "on and listed with an organization, any case",
			cfg:  config.Config{RunnerEnabled: true, RunnerWorkspaces: []string{" Zapier/" + exampleWS + " "}},
			org:  "zapier", ws: exampleWS, want: true,
		},
		{
			name: "on but not listed",
			cfg:  config.Config{RunnerEnabled: true, RunnerWorkspaces: []string{exampleWS}, DefaultTFCOrganization: "zapier"},
			org:  "zapier", ws: "services-example-production-us-east-1", want: false,
		},
		{
			name: "on, listed name, other organization",
			cfg:  config.Config{RunnerEnabled: true, RunnerWorkspaces: []string{exampleWS}, DefaultTFCOrganization: "zapier"},
			org:  "other", ws: exampleWS, want: false,
		},
		{
			name: "on with an empty list takes every workspace",
			cfg:  config.Config{RunnerEnabled: true, DefaultTFCOrganization: "zapier"},
			org:  "other", ws: exampleWS, want: true,
		},
		{
			name: "on with only blank entries takes every workspace",
			cfg:  config.Config{RunnerEnabled: true, RunnerWorkspaces: []string{" ", ""}},
			org:  "zapier", ws: exampleWS, want: true,
		},
		{
			name: "on with * takes every workspace",
			cfg:  config.Config{RunnerEnabled: true, RunnerWorkspaces: []string{" * "}, DefaultTFCOrganization: "zapier"},
			org:  "other", ws: exampleWS, want: true,
		},
		{
			name: "* among named workspaces takes every workspace",
			cfg:  config.Config{RunnerEnabled: true, RunnerWorkspaces: []string{exampleWS, "*"}, DefaultTFCOrganization: "zapier"},
			org:  "zapier", ws: "services-example-production-us-east-1", want: true,
		},
		{
			name: "off with an empty list",
			cfg:  config.Config{DefaultTFCOrganization: "zapier"},
			org:  "zapier", ws: exampleWS, want: false,
		},
		{
			name: "off with *",
			cfg:  config.Config{RunnerWorkspaces: []string{"*"}},
			org:  "zapier", ws: exampleWS, want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, NewSettings(tt.cfg).IsRunnerWorkspace(tt.org, tt.ws))
		})
	}
}

func TestSettingsTimeout(t *testing.T) {
	assert.Equal(t, DefaultPipelineTimeout, NewSettings(config.Config{}).PipelineTimeout)
	assert.Equal(t, DefaultPipelineTimeout, NewSettings(config.Config{RunnerPipelineTimeout: -time.Minute}).PipelineTimeout)
	assert.Equal(t, 20*time.Minute, NewSettings(config.Config{RunnerPipelineTimeout: 20 * time.Minute}).PipelineTimeout)
}

func TestSettingsApprovalSyncWait(t *testing.T) {
	assert.Equal(t, 30*time.Second, NewSettings(config.Config{RunnerApprovalSyncWait: 30 * time.Second}).ApprovalSyncWait)
	assert.Zero(t, NewSettings(config.Config{}).ApprovalSyncWait, "0 doesn't wait")
	assert.Zero(t, NewSettings(config.Config{RunnerApprovalSyncWait: -time.Second}).ApprovalSyncWait)
	assert.Equal(t, MaxApprovalSyncWait, NewSettings(config.Config{RunnerApprovalSyncWait: time.Hour}).ApprovalSyncWait)
}

func TestConfigDefaults(t *testing.T) {
	cfg, err := config.Load()
	require.NoError(t, err)
	assert.False(t, cfg.RunnerEnabled, "runner mode must be off unless TFBUDDY_RUNNER_ENABLED is set")
	assert.Empty(t, cfg.RunnerWorkspaces)
	assert.Equal(t, 60*time.Minute, cfg.RunnerPipelineTimeout)
	assert.Equal(t, 30*time.Second, cfg.RunnerApprovalSyncWait)
	assert.Equal(t, 30*time.Second, NewSettings(cfg).ApprovalSyncWait)
}

func TestRunID(t *testing.T) {
	id := NewRunID(123, 456)
	assert.Equal(t, "tfr-123-456", id)
	assert.True(t, IsRunID(id))
	assert.False(t, IsRunID("run-abcdefghijklmnop"))

	p, q, err := ParseRunID(id)
	require.NoError(t, err)
	assert.Equal(t, 123, p)
	assert.Equal(t, 456, q)

	for _, bad := range []string{"run-123-456", "tfr-", "tfr-123", "tfr-x-1", "tfr-1-x", "tfr-0-1", "tfr-1--1"} {
		_, _, err := ParseRunID(bad)
		assert.Error(t, err, bad)
	}

	assert.Equal(t, "https://gitlab.com/example/terraform/-/pipelines/456",
		PipelineWebURL("https://gitlab.com/", "example/terraform", id))
	assert.Equal(t, "", PipelineWebURL("https://gitlab.com", "example/terraform", "run-1"))
	assert.Equal(t, "TFR/", StatusPrefix)
}
