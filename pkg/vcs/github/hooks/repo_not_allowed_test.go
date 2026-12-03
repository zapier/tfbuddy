package hooks

import (
	"context"
	"testing"

	gogithub "github.com/google/go-github/v69/github"
	"github.com/stretchr/testify/assert"
	"github.com/zapier/tfbuddy/internal/config"
	"github.com/zapier/tfbuddy/pkg/mocks"
	"github.com/zapier/tfbuddy/pkg/runstream"
	"github.com/zapier/tfbuddy/pkg/tfc_api"
	"github.com/zapier/tfbuddy/pkg/tfc_trigger"
	"github.com/zapier/tfbuddy/pkg/vcs"
	"github.com/zapier/tfbuddy/pkg/vcs/github"
	"go.uber.org/mock/gomock"
)

// GitHub pull request events don't plan automatically, so a tfc command is
// the only way into a repository. One that isn't on the run allow list is
// declined before the apply gates: an unapproved PR gets the reason TFBuddy
// won't run, not a request for approval. The trigger mock fails the test on
// TriggerTFCEvents.
func TestProcessIssueCommentDeclinesRepoNotOnRunAllowList(t *testing.T) {
	for _, tt := range []struct {
		name        string
		allowList   []string
		body        string
		wantDecline bool
		wantTrigger bool
		wantComment string
	}{
		{name: "plan in an unlisted repository is declined", allowList: []string{"zapier/other-repo"}, body: "tfc plan", wantDecline: true},
		{name: "apply on an unapproved PR in an unlisted repository is declined", allowList: []string{"zapier/other-repo"}, body: "tfc apply", wantDecline: true},
		{name: "plan in a listed repository runs", allowList: []string{"zapier/service-tf-buddy"}, body: "tfc plan", wantTrigger: true},
		{name: "plan with the list unset runs", body: "tfc plan", wantTrigger: true},
		{name: "terraform in an unlisted repository gets no tfc hint", allowList: []string{"zapier/other-repo"}, body: "terraform plan"},
		{name: "terraform in a listed repository still gets the tfc hint", allowList: []string{"zapier/service-tf-buddy"}, body: "terraform plan", wantComment: "Use 'tfc' to interact with TFBuddy"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)

			// Not approved, so the apply gate would refuse it with a comment.
			pr := &github.GithubPR{PullRequest: &gogithub.PullRequest{
				Number: gogithub.Ptr(draftPR),
				Head:   &gogithub.PullRequestBranch{Ref: gogithub.Ptr("feature")},
				Base:   &gogithub.PullRequestBranch{SHA: gogithub.Ptr("abvc12345")},
			}}
			gh := mocks.NewMockGitClient(ctrl)
			gh.EXPECT().GetMergeRequest(gomock.Any(), draftPR, draftRepo).Return(pr, nil).AnyTimes()
			if tt.wantComment != "" {
				gh.EXPECT().CreateMergeRequestComment(gomock.Any(), draftPR, draftRepo, tt.wantComment).Return(nil)
			}

			trigger := mocks.NewMockTrigger(ctrl)
			if tt.wantDecline {
				trigger.EXPECT().DeclineTFCEvents(gomock.Any()).Return(nil)
			}
			if tt.wantTrigger {
				trigger.EXPECT().TriggerTFCEvents(gomock.Any()).Return(&tfc_trigger.TriggeredTFCWorkspaces{}, nil)
			}

			cfg := config.C
			cfg.GithubRepoAllowList = []string{"zapier/"}
			cfg.RunRepoAllowList = tt.allowList

			h := &GithubHooksHandler{
				cfg:       cfg,
				vcs:       gh,
				tfc:       mocks.NewMockApiClient(ctrl),
				runstream: mocks.NewMockStreamClient(ctrl),
				triggerCreation: func(config.Config, vcs.GitClient, tfc_api.ApiClient, runstream.StreamClient, *tfc_trigger.TFCTriggerOptions) tfc_trigger.Trigger {
					return trigger
				},
			}

			msg := &GithubIssueCommentEventMsg{Payload: &gogithub.IssueCommentEvent{
				Repo:    &gogithub.Repository{FullName: gogithub.Ptr(draftRepo)},
				Issue:   &gogithub.Issue{Number: gogithub.Ptr(draftPR)},
				Comment: &gogithub.IssueComment{Body: gogithub.Ptr(tt.body)},
			}}
			assert.NoError(t, h.processIssueComment(context.Background(), msg))
		})
	}
}
