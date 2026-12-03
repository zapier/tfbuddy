package hooks

import (
	"context"
	"errors"
	"fmt"

	gogithub "github.com/google/go-github/v69/github"
	"github.com/rs/zerolog/log"
	"github.com/zapier/tfbuddy/pkg/allow_list"
	"github.com/zapier/tfbuddy/pkg/comment_actions"
	"github.com/zapier/tfbuddy/pkg/tfc_trigger"
	"github.com/zapier/tfbuddy/pkg/utils"
	"github.com/zapier/tfbuddy/pkg/vcs/github"
	"go.opentelemetry.io/otel"
)

func (h *GithubHooksHandler) processIssueCommentEvent(msg *GithubIssueCommentEventMsg) error {
	ctx, span := otel.Tracer("hooks").Start(msg.Context, "processIssueCommentEvent")
	defer span.End()

	var commentErr error
	defer func() {
		if r := recover(); r != nil {
			log.Error().Msgf("Unrecoverable error in issue comment event processing %v", r)
			commentErr = nil
		}
	}()
	commentErr = h.processIssueComment(ctx, msg)
	return utils.EmitPermanentError(commentErr, func(err error) {
		log.Error().Msgf("got a permanent error attempting to process comment event: %s", err.Error())
	})
}

func (h *GithubHooksHandler) processIssueComment(ctx context.Context, msg *GithubIssueCommentEventMsg) error {
	ctx, span := otel.Tracer("hooks").Start(ctx, "processIssueComment")
	defer span.End()

	if msg == nil || msg.Payload == nil {
		return errors.New("msg is nil")
	}
	event := msg.Payload

	// Check if fullName is allowed
	log.Debug().Str("repo", *event.Repo.FullName).Msg("processIssueCommentEvent")
	fullName := event.Repo.FullName
	if !allow_list.IsGithubRepoAllowed(h.cfg, *fullName) {
		return nil
	}

	// Parse comment
	opts, err := comment_actions.ParseCommentCommand(*event.Comment.Body)
	if err != nil {
		// Pointing at tfc in a repository TFBuddy won't run would only lead to
		// the repository-not-allowed comment.
		if err == comment_actions.ErrOtherTFTool && allow_list.IsRunRepoAllowed(h.cfg, *fullName) {
			h.postPullRequestComment(ctx, event, "Use 'tfc' to interact with TFBuddy")
		}
		if err == comment_actions.ErrNotTFCCommand || err == comment_actions.ErrOtherTFTool {
			githubWebHookIgnored.WithLabelValues(
				"issue_comment_created",
				*fullName,
				"not-tfc-command",
			).Inc()
			return nil
		}
		return err
	}

	pr, err := h.vcs.GetMergeRequest(ctx, *event.Issue.Number, event.GetRepo().GetFullName())
	if err != nil {
		log.Error().Err(err).Msg("could not process GitHub IssueCommentEvent")
		return err
	}
	pullReq := pr.(*github.GithubPR)

	opts.TriggerOpts.Branch = pr.GetSourceBranch()
	opts.TriggerOpts.CommitSHA = pullReq.GetBase().GetSHA()
	opts.TriggerOpts.ProjectNameWithNamespace = event.GetRepo().GetFullName()
	opts.TriggerOpts.MergeRequestIID = *event.Issue.Number
	opts.TriggerOpts.TriggerSource = tfc_trigger.CommentTrigger
	opts.TriggerOpts.VcsProvider = "github"
	opts.TriggerOpts.DeliveryID = msg.DeliveryID

	cfg, err := tfc_trigger.NewTFCTriggerConfig(opts.TriggerOpts)
	if err != nil {
		log.Error().Err(err).Msg("could not create TFCTriggerConfig")
		return err
	}

	trigger := h.triggerCreation(h.cfg, h.vcs, h.tfc, h.runstream, cfg)

	// Checked before the apply gates, so a repository TFBuddy won't run gets
	// the reason it won't, not a request for approval. GitHub pull request
	// events don't plan automatically, so a command is the only way in.
	if !allow_list.IsRunRepoAllowed(h.cfg, *fullName) {
		githubWebHookIgnored.WithLabelValues("issue_comment_created", *fullName, "repo-not-allowed").Inc()
		return trigger.DeclineTFCEvents(ctx)
	}

	//// TODO: support additional commands and arguments (e.g. destroy, refresh, lock, unlock)
	//// TODO: this should be refactored and be agnostic to the VCS type
	switch opts.Args.Command {
	case "apply":
		log.Info().Msg("Got TFC apply command")
		if h.cfg.BlockApplyOnDraft && pullReq.IsDraft() {
			h.postPullRequestComment(ctx, event, draftApplyBlockedMessage)
			return nil
		}
		if !pullReq.IsApproved() {
			h.postPullRequestComment(ctx, event, ":no_entry: Apply failed. Pull Request requires approval.")
			return nil
		}

		if pullReq.HasConflicts() {
			h.postPullRequestComment(ctx, event, ":no_entry: Apply failed. Pull Request has conflicts that need to be resolved.")
			return nil
		}
	case "lock":
		log.Info().Msg("Got TFC lock command")
	case "plan":
		log.Info().Msg("Got TFC plan command")
	case "unlock":
		log.Info().Msg("Got TFC unlock command")
	default:
		return fmt.Errorf("could not parse command")
	}
	executedWorkspaces, tfError := trigger.TriggerTFCEvents(ctx)
	if tfError == nil && executedWorkspaces != nil && len(executedWorkspaces.Errored) > 0 {
		for _, failedWS := range executedWorkspaces.Errored {
			h.postPullRequestComment(ctx, event, fmt.Sprintf(":no_entry: %s could not be run because: %s", failedWS.Name, failedWS.Error))
		}
		return nil
	}
	return tfError
}

// draftApplyBlockedMessage is posted when an apply is refused because the PR
// is a Draft, which GitHub will not merge.
const draftApplyBlockedMessage = ":no_entry: Apply blocked: this PR is a Draft. Mark it ready for review, then run `tfc apply` again — TFBuddy merges it as soon as the apply succeeds."

func (h *GithubHooksHandler) postPullRequestComment(ctx context.Context, event *gogithub.IssueCommentEvent, body string) error {
	ctx, span := otel.Tracer("hooks").Start(ctx, "postPullRequestComment")
	defer span.End()

	log.Debug().Msg("postPullRequestComment")

	prID := event.GetIssue().GetNumber()
	log.Debug().Str("repo", event.GetRepo().GetFullName()).Int("PR", prID).Msg("postPullRequestComment")
	return h.vcs.CreateMergeRequestComment(ctx, prID, event.GetRepo().GetFullName(), body)
}
