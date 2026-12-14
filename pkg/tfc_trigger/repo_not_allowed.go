package tfc_trigger

import (
	"context"
	"fmt"
	"strings"

	"github.com/rs/zerolog/log"
	"github.com/zapier/tfbuddy/internal/config"
	"github.com/zapier/tfbuddy/pkg/allow_list"
	"github.com/zapier/tfbuddy/pkg/runstream"
	"github.com/zapier/tfbuddy/pkg/vcs"
	"go.opentelemetry.io/otel"
)

// repoNotAllowedStatus describes the TFC/* commit statuses TFBuddy marks
// skipped in a repository that is not on the run allow list.
const repoNotAllowedStatus = allow_list.RunRepoNotAllowedStatus

// DeclineTFCEvents is what TFBuddy does instead of TriggerTFCEvents in a
// repository that is not on the run allow list. It never clones the
// repository or creates a Terraform Cloud run. Instead it:
//
//   - for a merge request event, marks each workspace the merge request
//     changes as skipped, so the merge request shows what TFBuddy did not run
//     and a CI job that waits for a TFBuddy status (`tfc status`) still
//     passes;
//   - marks skipped any TFBuddy status still pending on the commit, left from
//     before the repository was taken off the list, since nothing would ever
//     resolve it and it would block a merge that needs a green pipeline;
//   - posts the repository-not-allowed comment, once per merge request.
//
// A merge request event that changes no workspace, including one in a
// repository without a .tfbuddy.yaml, gets no comment: TFBuddy would not have
// acted on it anyway, so there is nothing to explain. Its leftover pending
// statuses are still marked skipped, since an earlier `tfc plan -w` can leave
// one on a merge request that changes no workspace.
func (t *TFCTrigger) DeclineTFCEvents(ctx context.Context) error {
	ctx, span := otel.Tracer(t.tracerName()).Start(ctx, "DeclineTFCEvents")
	defer span.End()

	command := t.GetTriggerSource() == CommentTrigger
	explain := command
	if !command {
		mr, err := t.gl.GetMergeRequest(ctx, t.GetMergeRequestIID(), t.GetProjectNameWithNamespace())
		if err != nil {
			return fmt.Errorf("could not read MergeRequest data from VCS API: %w", err)
		}
		workspaces, _, err := t.getTriggeredWorkspacesForRequest(ctx, mr, false)
		if err != nil {
			return fmt.Errorf("could not read triggered workspaces: %w", err)
		}
		for _, ws := range workspaces {
			t.postWorkspaceStatus(ctx, ws, vcs.CommitStateSkipped, repoNotAllowedStatus)
		}
		explain = len(workspaces) > 0
	}
	t.skipPendingStatuses(ctx)
	if !explain {
		log.Debug().Str("project", t.GetProjectNameWithNamespace()).Msg("No Terraform changes found in changeset.")
		return nil
	}
	return t.postRepoNotAllowedNotice(ctx, command)
}

// skipPendingStatuses marks skipped every TFBuddy status that is pending on
// the trigger's commit. Failures are logged: the statuses are a convenience on
// top of the comment, not a reason to retry the event.
func (t *TFCTrigger) skipPendingStatuses(ctx context.Context) {
	if t.GetCommitSHA() == "" {
		return
	}
	statuses, err := t.gl.GetCommitJobStatuses(ctx, t.GetProjectNameWithNamespace(), t.GetCommitSHA())
	if err != nil {
		log.Warn().Err(err).Str("project", t.GetProjectNameWithNamespace()).Str("commitSHA", t.GetCommitSHA()).
			Msg("could not read commit statuses; pending TFBuddy statuses may stay pending")
		return
	}
	for _, status := range statuses {
		if status.GetStatus() != string(vcs.CommitStatePending) {
			continue
		}
		var prefix, statusPrefix string
		switch {
		case vcs.IsTFBuddyCommitStatus(status):
			prefix = vcs.CommitStatusPrefix
		case vcs.IsRunnerCommitStatus(status):
			prefix, statusPrefix = vcs.RunnerCommitStatusPrefix, vcs.RunnerCommitStatusPrefix
		default:
			continue
		}
		// TFBuddy names its statuses TFC/<action>/<workspace>.
		action, workspace, ok := strings.Cut(strings.TrimPrefix(status.GetName(), prefix), "/")
		if !ok || action == "" || workspace == "" {
			continue
		}
		statusCtx, cancel := context.WithTimeout(ctx, statusWriteBudget)
		err := t.gl.SetWorkspaceStatus(statusCtx, vcs.WorkspaceStatus{
			Project:         t.GetProjectNameWithNamespace(),
			CommitSHA:       t.GetCommitSHA(),
			MergeRequestIID: t.GetMergeRequestIID(),
			Workspace:       workspace,
			Action:          action,
			State:           vcs.CommitStateSkipped,
			Description:     repoNotAllowedStatus,
			StatusPrefix:    statusPrefix,
		})
		cancel()
		if err != nil {
			log.Error().Err(err).Str("ws", workspace).Str("action", action).
				Msg("could not mark a pending commit status skipped")
		}
	}
}

// postRepoNotAllowedNotice posts the repository-not-allowed comment unless it
// is already on the merge request. If the claim store can't be reached, a
// `tfc` command still gets its answer, since someone is waiting for one, while
// an automatic event leaves it to the next command rather than risk a comment
// on every push.
func (t *TFCTrigger) postRepoNotAllowedNotice(ctx context.Context, command bool) error {
	notice := runstream.MergeRequestNotice{
		VcsProvider:  t.GetVcsProvider(),
		Project:      t.GetProjectNameWithNamespace(),
		MergeRequest: t.GetMergeRequestIID(),
		Kind:         runstream.NoticeRepoNotAllowed,
	}
	logger := log.With().Str("project", notice.Project).Int("mergeRequestID", notice.MergeRequest).Logger()

	lease, claimed, err := t.runstream.ClaimMergeRequestNotice(notice)
	switch {
	case err != nil && !command:
		logger.Warn().Err(err).Msg("could not check whether the repository-not-allowed comment was posted; not posting it for an automatic event")
		return nil
	case err != nil:
		logger.Warn().Err(err).Msg("could not check whether the repository-not-allowed comment was posted; posting it for the tfc command")
	case !claimed:
		logger.Debug().Msg("repository-not-allowed comment already posted on this merge request")
		return nil
	}

	body := RepoNotAllowedMessage(t.appCfg, notice.Project)
	if err := t.gl.CreateMergeRequestComment(ctx, notice.MergeRequest, notice.Project, body); err != nil {
		if claimed {
			if releaseErr := t.runstream.ReleaseMergeRequestNotice(lease); releaseErr != nil {
				logger.Error().Err(releaseErr).Msg("could not release the repository-not-allowed comment claim; the next event after its lease ends will post it")
			}
		}
		return fmt.Errorf("could not post the repository-not-allowed comment: %w", err)
	}
	logger.Info().Msg("posted the repository-not-allowed comment")
	if claimed {
		if err := t.runstream.ConfirmMergeRequestNotice(notice); err != nil {
			logger.Warn().Err(err).Msg("could not record that the repository-not-allowed comment was posted; a later event may post it again")
		}
	}
	return nil
}

// RepoNotAllowedMessage renders the comment posted in a repository that is
// not on the run allow list.
func RepoNotAllowedMessage(cfg config.Config, repo string) string {
	msg := cfg.RepoNotAllowedMessage
	if strings.TrimSpace(msg) == "" {
		msg = config.DefaultRepoNotAllowedMessage
	}
	return strings.ReplaceAll(msg, config.RepoNotAllowedRepoPlaceholder, repo)
}
