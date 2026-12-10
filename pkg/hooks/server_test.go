package hooks

import (
	"fmt"
	"net"
	"testing"

	natstest "github.com/nats-io/nats-server/v2/test"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/zapier/tfbuddy/internal/config"
	"github.com/zapier/tfbuddy/pkg/mocks"
	"github.com/zapier/tfbuddy/pkg/runner"
	"github.com/zapier/tfbuddy/pkg/vcs/gitlab"
)

func testJetStream(t *testing.T) nats.JetStreamContext {
	t.Helper()
	opts := natstest.DefaultTestOptions
	opts.Port = -1
	opts.JetStream = true
	opts.StoreDir = t.TempDir()
	srv := natstest.RunServer(&opts)
	t.Cleanup(srv.Shutdown)
	addr, ok := srv.Addr().(*net.TCPAddr)
	require.True(t, ok)
	nc, err := nats.Connect(fmt.Sprintf("nats://127.0.0.1:%d", addr.Port))
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	js, err := nc.JetStream()
	require.NoError(t, err)
	return js
}

func TestGitlabAPIClientRunnerOffIsTFC(t *testing.T) {
	tfc := mocks.NewMockApiClient(gomock.NewController(t))
	cfg := config.Config{RunnerEnabled: false, RunnerApplyGitlabToken: "apply-only-token"}

	got := gitlabAPIClient(cfg, tfc, nil, nil, nil)
	assert.Same(t, tfc, got, "with runner mode off the GitLab side keeps the plain Terraform Cloud client")
	_, isRunner := got.(runner.Backend)
	assert.False(t, isRunner)
}

func TestGitlabAPIClientApplyIdentity(t *testing.T) {
	t.Setenv("GITLAB_TOKEN", "tfbuddy-own-token")
	gl := gitlab.NewGitlabClient(config.Config{})
	require.NotNil(t, gl)
	js := testJetStream(t)

	tests := []struct {
		name       string
		applyToken string
		canApply   bool
	}{
		{name: "no apply token refuses applies", applyToken: "", canApply: false},
		{name: "TFBuddy's own token refuses applies", applyToken: "tfbuddy-own-token", canApply: false},
		{name: "a separate apply token allows applies", applyToken: "apply-only-token", canApply: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tfc := mocks.NewMockApiClient(gomock.NewController(t))
			cfg := config.Config{
				RunnerEnabled:          true,
				RunnerWorkspaces:       []string{"example/services-example-staging-us-east-1"},
				RunnerApplyGitlabToken: tt.applyToken,
			}

			b, ok := gitlabAPIClient(cfg, tfc, gl, nil, js).(runner.Backend)
			require.True(t, ok, "runner mode is wired in")
			if tt.canApply {
				assert.NoError(t, b.CanApply())
			} else {
				assert.ErrorIs(t, b.CanApply(), runner.ErrNoApplyIdentity)
			}
		})
	}
}
