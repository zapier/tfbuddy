package gitlab_hooks

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"

	"github.com/zapier/tfbuddy/pkg/vcs"
)

// A pending TFR/apply/<ws> status is how a runner plan asks for an apply, as
// TFC/apply/<ws> is for a Terraform Cloud plan. With runner mode on, the gate
// must treat it as TFBuddy's own, or `tfc apply` would block itself. With
// runner mode off, nothing changes: a TFR/ status is just another job.
func TestCheckPipelineStatusRunnerStatuses(t *testing.T) {
	mrPipeline := fakePipeline{id: 900, source: vcs.PipelineSourceMergeRequestEvent, status: "running"}
	statuses := []vcs.CommitJobStatus{
		fakeJobStatus{name: "lint", status: "success", pipelineID: 900},
		fakeJobStatus{name: vcs.RunnerCommitStatusPrefix + "apply/svc", status: "pending", pipelineID: 900},
		fakeJobStatus{name: vcs.CommitStatusPrefix + "apply/other", status: "pending", pipelineID: 900},
	}

	for _, tt := range []struct {
		name          string
		runnerEnabled bool
		want          bool
	}{
		{name: "runner mode on", runnerEnabled: true, want: true},
		{name: "runner mode off", runnerEnabled: false, want: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			f := newGateFixture(t, ctrl, true)
			f.worker.cfg.RunnerEnabled = tt.runnerEnabled
			f.client.EXPECT().GetProjectSettings(gomock.Any(), gateProject).Return(fakeProjectSettings{true}, nil)
			f.client.EXPECT().GetPipelinesForCommit(gomock.Any(), gateProject, gateCommitSHA).Return([]vcs.ProjectPipeline{mrPipeline}, nil)
			f.client.EXPECT().GetCommitJobStatuses(gomock.Any(), gateProject, gateCommitSHA).Return(statuses, nil)
			if !tt.want {
				f.client.EXPECT().CreateMergeRequestComment(gomock.Any(), gateMRIID, gateProject, gomock.Any()).Return(nil)
			}
			assert.Equal(t, tt.want, f.worker.checkPipelineStatus(context.Background(), f.event, gateCommitSHA))
		})
	}
}
