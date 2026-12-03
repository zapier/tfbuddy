package gitlab_hooks

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/zapier/tfbuddy/internal/config"
	"github.com/zapier/tfbuddy/pkg/mocks"
	"github.com/zapier/tfbuddy/pkg/runstream"
	"github.com/zapier/tfbuddy/pkg/tfc_api"
	"github.com/zapier/tfbuddy/pkg/tfc_trigger"
	"github.com/zapier/tfbuddy/pkg/vcs"
	gogitlab "gitlab.com/gitlab-org/api/client-go"
	"go.uber.org/mock/gomock"
)

// runListWorker returns a worker whose run allow list leaves out
// zapier/tfbuddy, the project baseMergeEvent uses, unless allowed is set.
// Neither mock client has expectations, so the worker can only act through
// trigger.
func runListWorker(ctrl *gomock.Controller, trigger tfc_trigger.Trigger, allowed bool) *GitlabEventWorker {
	cfg := config.C
	cfg.GitlabProjectAllowList = []string{"zapier/"}
	cfg.RunRepoAllowList = []string{"zapier/other-repo"}
	if allowed {
		cfg.RunRepoAllowList = append(cfg.RunRepoAllowList, "zapier/tfbuddy")
	}
	cfg.SkipAutoPlanLabels = []string{"do-not-plan"}
	return &GitlabEventWorker{
		cfg:       cfg,
		gl:        mocks.NewMockGitClient(ctrl),
		tfc:       mocks.NewMockApiClient(ctrl),
		runstream: mocks.NewMockStreamClient(ctrl),
		triggerCreation: func(config.Config, vcs.GitClient, tfc_api.ApiClient, runstream.StreamClient, *tfc_trigger.TFCTriggerOptions) tfc_trigger.Trigger {
			return trigger
		},
	}
}

// Every event that would auto-plan is declined instead, including one with a
// skip-plan label, whose pending statuses would wait for a plan that never
// comes. The mock trigger fails the test on TriggerTFCEvents or SkipTFCEvents.
func TestProcessMergeRequestEventDeclinesRepoNotOnRunAllowList(t *testing.T) {
	for _, tt := range []struct {
		name   string
		action string
		labels []*gogitlab.EventLabel
	}{
		{name: "open", action: "open"},
		{name: "reopen", action: "reopen"},
		{name: "update with a new commit", action: "update"},
		{name: "open with a skip-plan label", action: "open", labels: []*gogitlab.EventLabel{{Title: "do-not-plan"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			trigger := mocks.NewMockTrigger(ctrl)
			trigger.EXPECT().DeclineTFCEvents(gomock.Any()).Return(nil)

			event := baseMergeEvent(tt.action)
			event.ObjectAttributes.Labels = tt.labels
			proj, err := runListWorker(ctrl, trigger, false).processMergeRequestEvent(&MergeRequestEventMsg{
				Payload: event, DeliveryID: "delivery-1", Context: context.Background(),
			})
			assert.NoError(t, err)
			assert.Equal(t, "zapier/tfbuddy", proj)
		})
	}
}

// A failure to decline, such as a comment GitLab rejected, is returned so the
// event is retried.
func TestProcessMergeRequestEventReturnsDeclineError(t *testing.T) {
	ctrl := gomock.NewController(t)
	trigger := mocks.NewMockTrigger(ctrl)
	trigger.EXPECT().DeclineTFCEvents(gomock.Any()).Return(assert.AnError)

	_, err := runListWorker(ctrl, trigger, false).processMergeRequestEvent(&MergeRequestEventMsg{
		Payload: baseMergeEvent("open"), DeliveryID: "delivery-1", Context: context.Background(),
	})
	assert.ErrorIs(t, err, assert.AnError)
}

// An update that adds no commit, such as an edited description, isn't a
// push, so it is neither planned nor declined.
func TestProcessMergeRequestEventIgnoresUpdateWithoutNewCommit(t *testing.T) {
	ctrl := gomock.NewController(t)
	event := baseMergeEvent("update")
	event.ObjectAttributes.OldRev = ""
	_, err := runListWorker(ctrl, mocks.NewMockTrigger(ctrl), false).processMergeRequestEvent(&MergeRequestEventMsg{
		Payload: event, DeliveryID: "delivery-1", Context: context.Background(),
	})
	assert.NoError(t, err)
}

// Merging or closing still releases the workspace locks the merge request
// holds, for example ones taken before the repository left the list.
func TestProcessMergeRequestEventCleansUpRepoNotOnRunAllowList(t *testing.T) {
	for _, action := range []string{"merge", "close"} {
		t.Run(action, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			trigger := mocks.NewMockTrigger(ctrl)
			trigger.EXPECT().TriggerCleanupEvent(gomock.Any()).Return(nil)

			_, err := runListWorker(ctrl, trigger, false).processMergeRequestEvent(&MergeRequestEventMsg{
				Payload: baseMergeEvent(action), DeliveryID: "delivery-1", Context: context.Background(),
			})
			assert.NoError(t, err)
		})
	}
}

func TestProcessMergeRequestEventPlansRepoOnRunAllowList(t *testing.T) {
	ctrl := gomock.NewController(t)
	trigger := mocks.NewMockTrigger(ctrl)
	trigger.EXPECT().TriggerTFCEvents(gomock.Any()).Return(&tfc_trigger.TriggeredTFCWorkspaces{}, nil)

	_, err := runListWorker(ctrl, trigger, true).processMergeRequestEvent(&MergeRequestEventMsg{
		Payload: baseMergeEvent("open"), DeliveryID: "delivery-1", Context: context.Background(),
	})
	assert.NoError(t, err)
}

// noteEvent builds a note on merge request 101 of zapier/tfbuddy.
func noteEvent(ctrl *gomock.Controller, note string) vcs.MRCommentEvent {
	project := mocks.NewMockProject(ctrl)
	project.EXPECT().GetPathWithNamespace().Return("zapier/tfbuddy").AnyTimes()
	mr := mocks.NewMockMR(ctrl)
	mr.EXPECT().GetInternalID().Return(101).AnyTimes()
	mr.EXPECT().GetSourceBranch().Return("feature-branch").AnyTimes()
	commit := mocks.NewMockCommit(ctrl)
	commit.EXPECT().GetSHA().Return("abc123").AnyTimes()
	attrs := mocks.NewMockMRAttributes(ctrl)
	attrs.EXPECT().GetNote().Return(note).AnyTimes()
	attrs.EXPECT().GetType().Return("DiffNote").AnyTimes()
	event := mocks.NewMockMRCommentEvent(ctrl)
	event.EXPECT().GetProject().Return(project).AnyTimes()
	event.EXPECT().GetMR().Return(mr).AnyTimes()
	event.EXPECT().GetLastCommit().Return(commit).AnyTimes()
	event.EXPECT().GetAttributes().Return(attrs).AnyTimes()
	return event
}

// Every tfc command is declined before the apply gates run: the GitLab mock
// has no expectations, so asking for approvals or pipelines fails the test.
func TestProcessNoteEventDeclinesRepoNotOnRunAllowList(t *testing.T) {
	for _, note := range []string{"tfc plan", "tfc apply", "tfc apply -w service-a", "tfc lock", "tfc unlock"} {
		t.Run(note, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			trigger := mocks.NewMockTrigger(ctrl)
			trigger.EXPECT().DeclineTFCEvents(gomock.Any()).Return(nil)

			proj, err := runListWorker(ctrl, trigger, false).processNoteEvent(context.Background(), noteEvent(ctrl, note))
			assert.NoError(t, err)
			assert.Equal(t, "zapier/tfbuddy", proj)
		})
	}
}

// Telling someone to use tfc in a repository where tfc does nothing would
// only send them to the repository-not-allowed comment.
func TestProcessNoteEventDoesNotSuggestTfcInRepoNotOnRunAllowList(t *testing.T) {
	ctrl := gomock.NewController(t)
	_, err := runListWorker(ctrl, mocks.NewMockTrigger(ctrl), false).processNoteEvent(context.Background(), noteEvent(ctrl, "terraform plan"))
	assert.NoError(t, err)
}

// Comments that aren't tfc commands are ignored as before.
func TestProcessNoteEventIgnoresOtherCommentsInRepoNotOnRunAllowList(t *testing.T) {
	ctrl := gomock.NewController(t)
	_, err := runListWorker(ctrl, mocks.NewMockTrigger(ctrl), false).processNoteEvent(context.Background(), noteEvent(ctrl, "looks good to me"))
	assert.NoError(t, err)
}
