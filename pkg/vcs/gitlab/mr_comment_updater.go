package gitlab

import (
	"context"
	"fmt"

	"github.com/zapier/tfbuddy/pkg/comment_formatter"
	"go.opentelemetry.io/otel"

	"github.com/hashicorp/go-tfe"
	"github.com/rs/zerolog/log"

	"github.com/zapier/tfbuddy/pkg/runner"
	"github.com/zapier/tfbuddy/pkg/runstream"
)

func (p *RunStatusUpdater) postRunStatusComment(ctx context.Context, run *tfe.Run, rmd runstream.RunMetadata) {
	ctx, span := otel.Tracer("TFC").Start(ctx, "postRunStatusComment")
	defer span.End()

	commentBody, topLevelNoteBody, resolveDiscussion := comment_formatter.FormatRunStatusCommentBody(ctx, p.cfg, p.tfc, run, rmd)

	var oldUrls string
	var err error

	if run.Status == tfe.RunErrored || run.Status == tfe.RunCanceled || run.Status == tfe.RunDiscarded || run.Status == tfe.RunPlannedAndFinished {
		oldUrls, err = p.client.GetOldRunUrls(ctx, rmd.GetMRInternalID(), rmd.GetMRProjectNameWithNamespace(), int(rmd.GetRootNoteID()), run.ID, run.Workspace.Name, rmd.GetAction())
		if err != nil {
			log.Error().Str("project", rmd.GetMRProjectNameWithNamespace()).Int("mergeRequestID", rmd.GetMRInternalID()).Err(err).Msg("could not retrieve old run urls")
		}
		if oldUrls != "" {
			topLevelNoteBody = fmt.Sprintf("%s\n\n%s", oldUrls, topLevelNoteBody)
		}
	}
	threadDeleted := false
	if topLevelNoteBody != "" {
		if _, err := p.client.UpdateMergeRequestDiscussionNote(
			ctx,
			rmd.GetMRInternalID(),
			int(rmd.GetRootNoteID()),
			rmd.GetMRProjectNameWithNamespace(),
			rmd.GetDiscussionID(),
			topLevelNoteBody,
		); err != nil {
			if isNotFound(err) {
				// When two runs of a workspace overlap, the newer run deletes
				// the older run's thread once it finishes, so the older run's
				// status no longer has a thread to go to. Someone may also
				// have deleted the thread by hand. Either way, replying to or
				// resolving the thread would fail the same way.
				threadDeleted = true
				log.Warn().Str("project", rmd.GetMRProjectNameWithNamespace()).Int("mergeRequestID", rmd.GetMRInternalID()).Str("discussionID", rmd.GetDiscussionID()).Str("runID", run.ID).Str("runStatus", string(run.Status)).
					Msg("the MR thread for this run no longer exists, most likely replaced by a newer run of the same workspace; skipping this status comment")
			} else {
				log.Error().Str("project", rmd.GetMRProjectNameWithNamespace()).Int("mergeRequestID", rmd.GetMRInternalID()).Str("discussionID", rmd.GetDiscussionID()).Err(err).Msg("could not update MR thread")
			}
		}
	}

	if commentBody != "" && !threadDeleted {
		format := MR_COMMENT_FORMAT
		if runner.IsRunID(run.ID) {
			format = comment_formatter.MR_RUNNER_COMMENT_FORMAT
		}
		p.postComment(ctx, fmt.Sprintf(format, fmt.Sprintf("Status: `%s`<br>%s", run.Status, commentBody)),
			rmd.GetMRProjectNameWithNamespace(),
			rmd.GetMRInternalID(),
			rmd.GetDiscussionID(),
		)
	}

	if resolveDiscussion && !threadDeleted {

		err := p.client.ResolveMergeRequestDiscussion(
			ctx,
			rmd.GetMRProjectNameWithNamespace(),
			rmd.GetMRInternalID(),
			rmd.GetDiscussionID(),
		)
		if err != nil {
			log.Error().Str("project", rmd.GetMRProjectNameWithNamespace()).Int("mergeRequestID", rmd.GetMRInternalID()).Str("discussionID", rmd.GetDiscussionID()).Err(err).Msg("Could not mark MR discussion thread as resolved.")
		}
	}

	if run.Status == tfe.RunApplied && rmd.GetAction() == runstream.ApplyAction && len(run.TargetAddrs) == 0 {
		if err := p.client.ResolveMergeRequestDiscussions(
			ctx,
			rmd.GetMRProjectNameWithNamespace(),
			rmd.GetMRInternalID(),
			run.Workspace.Name,
			runstream.PlanAction,
		); err != nil {
			log.Error().Str("project", rmd.GetMRProjectNameWithNamespace()).
				Int("mergeRequestID", rmd.GetMRInternalID()).
				Str("workspace", run.Workspace.Name).
				Err(err).
				Msg("Could not resolve completed plan discussions.")
		}
	}
}

// postComment posts content, already wrapped in its header format, as a reply
// in the run's thread, or as a comment when the run has no thread.
func (p *RunStatusUpdater) postComment(ctx context.Context, content, projectID string, mrIID int, discussionID string) error {
	ctx, span := otel.Tracer("TFC").Start(ctx, "postComment")
	defer span.End()

	if discussionID != "" {
		_, err := p.client.AddMergeRequestDiscussionReply(ctx, mrIID, projectID, discussionID, content)
		if isNotFound(err) {
			// The thread was deleted after its root note was updated; see
			// postRunStatusComment.
			log.Warn().Str("project", projectID).Int("mergeRequestID", mrIID).Str("discussionID", discussionID).Msg("the MR thread no longer exists, most likely replaced by a newer run of the same workspace; skipping the reply")
			return err
		}
		if err != nil {
			log.Error().Str("project", projectID).Int("mergeRequestID", mrIID).Str("discussionID", discussionID).Err(err).Msg("error posting Gitlab discussion reply")
			return err
		}
		return nil
	} else {
		err := p.client.CreateMergeRequestComment(ctx, mrIID, projectID, content)
		if err != nil {
			log.Error().Str("project", projectID).Int("mergeRequestID", mrIID).Err(err).Msg("error posting Gitlab comment to MR")
			return err
		}
		return nil
	}
}

const MR_COMMENT_FORMAT = `
### Terraform Cloud
%s
`
