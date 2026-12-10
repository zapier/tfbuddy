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
			if tt.runnerEnabled {
				f.client.EXPECT().GetAllCommitJobStatuses(gomock.Any(), gateProject, gateCommitSHA).Return(statuses, nil)
			}
			f.client.EXPECT().GetCommitJobStatuses(gomock.Any(), gateProject, gateCommitSHA).Return(statuses, nil)
			if !tt.want {
				f.client.EXPECT().CreateMergeRequestComment(gomock.Any(), gateMRIID, gateProject, gomock.Any()).Return(nil)
			}
			assert.Equal(t, tt.want, f.worker.checkPipelineStatus(context.Background(), f.event, gateCommitSHA))
		})
	}
}

// Without a merge request pipeline the newest pipeline for the commit is
// the CI to judge. A runner pipeline is TFBuddy's own Terraform run, so it
// must not hide a failed push pipeline; another API-created pipeline is
// still the project's CI.
func TestCheckPipelineStatusSkipsRunnerPipelines(t *testing.T) {
	runnerPipeline := fakePipeline{id: 902, source: "api", status: "success"}
	apiCI := fakePipeline{id: 901, source: "api", status: "failed"}
	pushPipeline := fakePipeline{id: 900, source: "push", status: "failed"}

	olderRunner := fakePipeline{id: 901, source: "api", status: "success"}
	for _, tt := range []struct {
		name      string
		pipelines []vcs.ProjectPipeline
		statuses  []vcs.CommitJobStatus
		// all is every status, superseded ones included; nil means statuses.
		all []vcs.CommitJobStatus
	}{
		{
			name:      "newer runner pipeline does not hide a failed push pipeline",
			pipelines: []vcs.ProjectPipeline{runnerPipeline, pushPipeline},
			statuses: []vcs.CommitJobStatus{
				fakeJobStatus{name: "tfr:plan", status: "success", pipelineID: 902},
				fakeJobStatus{name: "lint", status: "failed", pipelineID: 900},
			},
		},
		{
			name:      "API-created CI that is not a runner pipeline is still judged",
			pipelines: []vcs.ProjectPipeline{runnerPipeline, apiCI, pushPipeline},
			statuses: []vcs.CommitJobStatus{
				fakeJobStatus{name: "tfr:apply", status: "success", pipelineID: 902},
				fakeJobStatus{name: "test", status: "failed", pipelineID: 901},
				fakeJobStatus{name: "lint", status: "success", pipelineID: 900},
			},
		},
		{
			// GitLab's latest statuses keep one tfr:plan, the newer one, so
			// the older runner pipeline is only found among all statuses.
			name:      "two runner plans at one commit do not hide a failed push pipeline",
			pipelines: []vcs.ProjectPipeline{runnerPipeline, olderRunner, pushPipeline},
			statuses: []vcs.CommitJobStatus{
				fakeJobStatus{name: "tfr:plan", status: "success", pipelineID: 902},
				fakeJobStatus{name: "lint", status: "failed", pipelineID: 900},
			},
			all: []vcs.CommitJobStatus{
				fakeJobStatus{name: "tfr:plan", status: "success", pipelineID: 902},
				fakeJobStatus{name: "tfr:plan", status: "success", pipelineID: 901},
				fakeJobStatus{name: "lint", status: "failed", pipelineID: 900},
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			f := newGateFixture(t, ctrl, true)
			f.worker.cfg.RunnerEnabled = true
			f.client.EXPECT().GetProjectSettings(gomock.Any(), gateProject).Return(fakeProjectSettings{true}, nil)
			f.client.EXPECT().GetPipelinesForCommit(gomock.Any(), gateProject, gateCommitSHA).Return(tt.pipelines, nil)
			all := tt.all
			if all == nil {
				all = tt.statuses
			}
			f.client.EXPECT().GetAllCommitJobStatuses(gomock.Any(), gateProject, gateCommitSHA).Return(all, nil)
			f.client.EXPECT().GetCommitJobStatuses(gomock.Any(), gateProject, gateCommitSHA).Return(tt.statuses, nil)
			f.client.EXPECT().CreateMergeRequestComment(gomock.Any(), gateMRIID, gateProject, gomock.Any()).Return(nil)
			assert.False(t, f.worker.checkPipelineStatus(context.Background(), f.event, gateCommitSHA), "failed CI must refuse the apply")
		})
	}
}
