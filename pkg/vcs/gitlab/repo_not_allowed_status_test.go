package gitlab

import (
	"context"
	"testing"

	"github.com/hashicorp/go-tfe"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zapier/tfbuddy/internal/config"
	"github.com/zapier/tfbuddy/pkg/allow_list"
	"github.com/zapier/tfbuddy/pkg/mocks"
	"github.com/zapier/tfbuddy/pkg/runstream"
	"github.com/zapier/tfbuddy/pkg/vcs"
	"go.uber.org/mock/gomock"
)

// A plan started before its repository was taken off the run allow list can
// finish after. TFBuddy declines `tfc apply` there, so the apply status the
// plan leaves must be skipped: a pending one would block the merge for good.
func TestRunEventsDoNotLeaveApplyPendingInRepoNotOnRunAllowList(t *testing.T) {
	for _, tt := range []struct {
		name      string
		run       *tfe.Run
		allowList []string
		wantApply vcs.CommitState
		wantDesc  string
	}{
		{
			name:      "plan with changes in an unlisted repository",
			run:       &tfe.Run{Status: tfe.RunPlannedAndFinished, HasChanges: true},
			allowList: []string{"group/other"},
			wantApply: vcs.CommitStateSkipped,
			wantDesc:  allow_list.RunRepoNotAllowedStatus,
		},
		{
			name:      "targeted apply in an unlisted repository",
			run:       &tfe.Run{Status: tfe.RunApplied, TargetAddrs: []string{"module.a"}},
			allowList: []string{"group/other"},
			wantApply: vcs.CommitStateSkipped,
			wantDesc:  allow_list.RunRepoNotAllowedStatus,
		},
		{
			name:      "plan with changes in a listed repository",
			run:       &tfe.Run{Status: tfe.RunPlannedAndFinished, HasChanges: true},
			allowList: []string{"zapier/tfbuddy"},
			wantApply: vcs.CommitStatePending,
		},
		{
			name:      "plan with changes with the list unset",
			run:       &tfe.Run{Status: tfe.RunPlannedAndFinished, HasChanges: true},
			wantApply: vcs.CommitStatePending,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			client := mocks.NewMockGitClient(ctrl)
			var apply []vcs.WorkspaceStatus
			client.EXPECT().SetWorkspaceStatus(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, s vcs.WorkspaceStatus) error {
				if s.Action == "apply" {
					apply = append(apply, s)
				}
				return nil
			}).AnyTimes()

			cfg := config.C
			cfg.RunRepoAllowList = tt.allowList
			r := &RunStatusUpdater{cfg: cfg, client: client}
			err := r.updateCommitStatusForRun(context.Background(), tt.run, &runstream.TFRunMetadata{
				RunID:                                "run-123",
				Organization:                         "zapier",
				Workspace:                            "service-tfbuddy",
				Action:                               runstream.PlanAction,
				CommitSHA:                            "commit-123",
				MergeRequestProjectNameWithNamespace: "zapier/tfbuddy",
				MergeRequestIID:                      101,
			})
			require.NoError(t, err)
			require.Len(t, apply, 1)
			assert.Equal(t, tt.wantApply, apply[0].State)
			assert.Equal(t, tt.wantDesc, apply[0].Description)
		})
	}
}
