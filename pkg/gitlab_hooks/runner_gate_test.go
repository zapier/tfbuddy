package gitlab_hooks

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"

	"github.com/zapier/tfbuddy/pkg/vcs"
)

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

func TestCheckPipelineStatusSkipsRunnerPipelines(t *testing.T) {
	runnerPipeline := fakePipeline{id: 902, source: "api", status: "success"}
	apiCI := fakePipeline{id: 901, source: "api", status: "failed"}
	pushPipeline := fakePipeline{id: 900, source: "push", status: "failed"}

	olderRunner := fakePipeline{id: 901, source: "api", status: "success"}
	mrWithManualRunnerJob := fakePipeline{id: 903, source: vcs.PipelineSourceMergeRequestEvent, status: "failed"}
	apiCIWithManualRunnerJob := fakePipeline{id: 904, source: "api", status: "failed"}
	for _, tt := range []struct {
		name      string
		pipelines []vcs.ProjectPipeline
		statuses  []vcs.CommitJobStatus
		all       []vcs.CommitJobStatus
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
		{
			name:      "API-created CI with a manual tfr job is still judged",
			pipelines: []vcs.ProjectPipeline{apiCIWithManualRunnerJob},
			statuses: []vcs.CommitJobStatus{
				fakeJobStatus{name: "tfr:plan", status: "manual", pipelineID: 904},
				fakeJobStatus{name: "test", status: "failed", pipelineID: 904},
			},
		},
		{
			name:      "CI pipeline with a manual tfr job is still judged",
			pipelines: []vcs.ProjectPipeline{mrWithManualRunnerJob},
			statuses: []vcs.CommitJobStatus{
				fakeJobStatus{name: "tfr:plan", status: "manual", pipelineID: 903},
				fakeJobStatus{name: "test", status: "failed", pipelineID: 903},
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
