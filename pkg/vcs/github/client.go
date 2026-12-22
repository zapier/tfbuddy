package github

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cenkalti/backoff/v4"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp/sideband"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	gogithub "github.com/google/go-github/v69/github"
	"github.com/rs/zerolog/log"
	"github.com/zapier/tfbuddy/internal/config"
	zgit "github.com/zapier/tfbuddy/pkg/git"
	"github.com/zapier/tfbuddy/pkg/utils"
	"github.com/zapier/tfbuddy/pkg/vcs"
	"go.opentelemetry.io/otel"
	"golang.org/x/oauth2"
)

// ensure type complies with interface
var _ vcs.GitClient = (*Client)(nil)

func (c *Client) SupportsAggregateAutoMerge() bool {
	return false
}

func (c *Client) GetAuthenticatedAccountName(ctx context.Context) (string, error) {
	user, resp, err := c.client.Users.Get(ctx, "")
	if err := permanentError(resp, err); err != nil {
		return "", err
	}
	if user.GetName() != "" {
		return user.GetName(), nil
	}
	return user.GetLogin(), nil
}

// GetAuthenticatedUsername returns the login of the token's account.
func (c *Client) GetAuthenticatedUsername(ctx context.Context) (string, error) {
	user, resp, err := c.client.Users.Get(ctx, "")
	if err := permanentError(resp, err); err != nil {
		return "", err
	}
	return user.GetLogin(), nil
}

// permanentError classifies a GitHub API error by the response it came with.
// The response may be nil, which happens when a request fails before any
// response is received, so the status code is read defensively here rather
// than at each call site.
func permanentError(resp *gogithub.Response, err error) error {
	if err == nil {
		return nil
	}
	statusCode := 0
	if resp != nil && resp.Response != nil {
		statusCode = resp.StatusCode
	}
	return utils.CreatePermanentHTTPError(statusCode, err)
}

type Client struct {
	client *gogithub.Client
	ctx    context.Context
	token  string
	cfg    config.Config
}

const DefaultMaxRetries = 3

func createBackOffWithRetries() backoff.BackOff {
	exp := backoff.NewExponentialBackOff()
	exp.MaxElapsedTime = 30 * time.Second
	return backoff.WithMaxRetries(exp, DefaultMaxRetries)

}
func NewGithubClient(cfg config.Config) *Client {
	token := os.Getenv("GITHUB_TOKEN")
	ctx := context.Background()
	ts := oauth2.StaticTokenSource(
		&oauth2.Token{AccessToken: token},
	)
	tc := oauth2.NewClient(ctx, ts)

	return &Client{
		client: gogithub.NewClient(tc),
		ctx:    ctx,
		token:  token,
		cfg:    cfg,
	}
}

func (c *Client) GetMergeRequestApprovals(ctx context.Context, id int, project string) (vcs.MRApproved, error) {
	ctx, span := otel.Tracer("TFC").Start(ctx, "GetMergeRequestApprovals")
	defer span.End()

	pr, err := c.GetPullRequest(ctx, project, id)
	if err != nil {
		return nil, err
	}
	return pr, nil
}
func (c *Client) MergeMR(ctx context.Context, mrIID int, project string) error {
	projectParts, err := splitFullName(project)
	if err != nil {
		return utils.CreatePermanentError(err)
	}
	return backoff.Retry(func() error {
		_, resp, err := c.client.PullRequests.Merge(c.ctx, projectParts[0], projectParts[1], mrIID, "", nil)
		return permanentError(resp, err)
	}, createBackOffWithRetries())
}

// MergeMRAtSHA satisfies the shared VCS interface. GitHub auto-merge does not
// use the GitLab-only aggregate coordinator, so preserve its existing behavior.
func (c *Client) MergeMRAtSHA(ctx context.Context, mrIID int, project, _ string) error {
	return c.MergeMR(ctx, mrIID, project)
}

// GetOldRunUrls crawls PR comments authored by the bot, collects previous TFC
// run URLs into a collapsible block, and (when TFBUDDY_DELETE_OLD_COMMENTS is
// set) deletes old comments that belong to the same workspace+action combination.
// Comments for other workspaces or actions are left untouched.
//
// GitHub has no threads: the run's starting comment (rootCommentID) and each
// of its status updates are separate comments. Old comments are those posted
// before the starting comment, and the run's own status updates, found by
// runID. The starting comment itself is kept until a newer run cleans up.
//
// Two runs of one workspace can overlap, for example a push and a `tfc plan`
// comment in the same minute. A comment posted after the starting comment by
// another run is left alone: it belongs to a newer run, or to an older run
// that is still posting. When a newer run has already deleted this run's
// starting comment, the run is superseded: it only deletes its own status
// updates and returns vcs.ErrRunSuperseded, so it does not post a stale
// result after the newer one. PostRunResult covers a newer run that replaces
// this one after this check.
func (c *Client) GetOldRunUrls(ctx context.Context, prID int, fullName string, rootCommentID int, runID string, workspace string, action string) (string, error) {
	_, span := otel.Tracer("TFC").Start(ctx, "GetOldRunURLs")
	defer span.End()

	log.Debug().Str("workspace", workspace).Str("action", action).Msg("pruneComments")
	projectParts, err := splitFullName(fullName)
	if err != nil {
		return "", utils.CreatePermanentError(err)
	}
	comments, err := c.listIssueComments(projectParts[0], projectParts[1], prID)
	if err != nil {
		return "", err
	}

	currentUser, err := backoff.RetryWithData(func() (*gogithub.User, error) {
		u, resp, err := c.client.Users.Get(context.Background(), "")
		return u, permanentError(resp, err)
	}, createBackOffWithRetries())
	if err != nil {
		return "", err
	}

	rootID := int64(rootCommentID)
	superseded := false
	if rootID > 0 && !slices.ContainsFunc(comments, func(comment *gogithub.IssueComment) bool {
		return comment.GetID() == rootID
	}) {
		// Pages are read by offset: comments another run deletes meanwhile
		// shift later comments onto a page already read, so a comment
		// missing from the listing may still exist. Look it up directly.
		exists, err := c.commentExists(projectParts[0], projectParts[1], rootID)
		if err != nil {
			return "", err
		}
		superseded = !exists
	}

	var oldRunUrls []string
	var oldRunBlock string
	var matchingCommentIDs []int64
	for _, comment := range comments {
		if comment.GetUser().GetLogin() != currentUser.GetLogin() {
			continue
		}

		body := comment.GetBody()
		noteWS, noteAction, hasMarker := utils.ParseTFBuddyMarker(body)
		if !hasMarker || noteWS != workspace || noteAction != action {
			continue
		}

		runUrl := utils.CaptureSubstring(body, utils.URL_RUN_PREFIX, utils.URL_RUN_SUFFIX)
		commentRunID, runLink := utils.ParseRunLink(runUrl)

		ownStatus := runID != "" && commentRunID == runID
		if superseded {
			if ownStatus {
				matchingCommentIDs = append(matchingCommentIDs, comment.GetID())
			}
			continue
		}
		if comment.GetID() > rootID && !ownStatus {
			continue
		}

		// Only collect run URL info from comments that match workspace+action.
		runStatus := utils.CaptureSubstring(body, utils.URL_RUN_STATUS_PREFIX, utils.URL_RUN_SUFFIX)
		if runUrl != "" && runStatus != "" {
			oldRunUrls = append(oldRunUrls, fmt.Sprintf("|[%s](%s)|%s|%s|", commentRunID, runLink, runStatus, comment.CreatedAt))
		}

		oldRunBlockTest := utils.CaptureSubstring(body, utils.URL_RUN_GROUP_PREFIX, utils.URL_RUN_GROUP_SUFFIX)
		if oldRunBlockTest != "" {
			oldRunBlock = oldRunBlockTest
		}

		if comment.GetID() != rootID {
			matchingCommentIDs = append(matchingCommentIDs, comment.GetID())
		}
	}

	if c.cfg.DeleteOldComments && len(matchingCommentIDs) > 0 {
		for _, commentID := range matchingCommentIDs {
			log.Debug().Str("workspace", workspace).Str("action", action).Msgf("Deleting comment %d", commentID)
			if err := backoff.Retry(func() error {
				resp, err := c.client.Issues.DeleteComment(c.ctx, projectParts[0], projectParts[1], commentID)
				return permanentError(resp, err)
			}, createBackOffWithRetries()); err != nil {
				// Another run may have deleted it first.
				log.Warn().Err(err).Int64("commentID", commentID).Msg("could not delete comment, skipping")
			}
		}
	}

	if superseded {
		return "", vcs.ErrRunSuperseded
	}

	if len(oldRunUrls) > 0 {
		if oldRunBlock == "" {
			oldRunBlock = "\n"
		}
		return fmt.Sprintf("%s%s%s\n%s", utils.URL_RUN_GROUP_PREFIX, oldRunBlock, strings.Join(oldRunUrls, "\n"), utils.URL_RUN_GROUP_SUFFIX), nil
	}
	if strings.TrimSpace(oldRunBlock) == "" {
		return "", nil
	}
	return oldRunBlock, nil
}

// listIssueComments returns every comment on a pull request, oldest first.
// A comment missing from the list, such as a run's starting comment on a
// busy pull request, would be neither cleaned up nor found.
//
// Pages are read by offset, and another run may delete comments meanwhile,
// which moves later comments to earlier pages. So once the first page shows
// how many there are, the pages are read from the last back to the first: a
// comment that moves lands on a page that is still to be read, and none is
// skipped. Comments read twice are kept once.
func (c *Client) listIssueComments(owner, repo string, prID int) ([]*gogithub.IssueComment, error) {
	return backoff.RetryWithData(func() ([]*gogithub.IssueComment, error) {
		byID := map[int64]*gogithub.IssueComment{}
		read := func(page int) (*gogithub.Response, error) {
			comments, resp, err := c.client.Issues.ListComments(c.ctx, owner, repo, prID,
				&gogithub.IssueListCommentsOptions{ListOptions: gogithub.ListOptions{Page: page, PerPage: 100}})
			if err != nil {
				return nil, permanentError(resp, err)
			}
			for _, comment := range comments {
				byID[comment.GetID()] = comment
			}
			return resp, nil
		}

		resp, err := read(1)
		if err != nil {
			return nil, err
		}
		switch {
		case resp.LastPage > 1:
			for page := resp.LastPage; page >= 1; page-- {
				if _, err := read(page); err != nil {
					return nil, err
				}
			}
		case resp.NextPage != 0:
			// No last page given: read forward.
			for page := resp.NextPage; page != 0; {
				next, err := read(page)
				if err != nil {
					return nil, err
				}
				page = next.NextPage
			}
		}

		all := slices.Collect(maps.Values(byID))
		slices.SortFunc(all, func(a, b *gogithub.IssueComment) int { return cmp.Compare(a.GetID(), b.GetID()) })
		return all, nil
	}, createBackOffWithRetries())
}

// commentExists reports whether a comment is still on the pull request.
func (c *Client) commentExists(owner, repo string, id int64) (bool, error) {
	return backoff.RetryWithData(func() (bool, error) {
		_, resp, err := c.client.Issues.GetComment(c.ctx, owner, repo, id)
		if resp != nil && resp.StatusCode == http.StatusNotFound {
			return false, nil
		}
		if err != nil {
			return false, permanentError(resp, err)
		}
		return true, nil
	}, createBackOffWithRetries())
}

// PostRunResult posts a run's final comment. GetOldRunUrls only checks that
// the run is current before the result is posted: a newer run of the same
// workspace, handled on another replica, can delete this run's starting
// comment (rootCommentID) and post its own result in between. So once the
// result is posted, the starting comment is checked again. If it is gone,
// the result is stale and is deleted again, keeping the newer run's result
// last, and vcs.ErrRunSuperseded is returned.
func (c *Client) PostRunResult(ctx context.Context, prID int, fullName string, rootCommentID int, body string) error {
	projectParts, err := splitFullName(fullName)
	if err != nil {
		return utils.CreatePermanentError(err)
	}
	commentID, err := c.CreateMergeRequestCommentWithID(ctx, prID, fullName, body)
	if err != nil || rootCommentID <= 0 {
		return err
	}
	exists, err := c.commentExists(projectParts[0], projectParts[1], int64(rootCommentID))
	if err != nil {
		log.Warn().Err(err).Int("prID", prID).Int("rootCommentID", rootCommentID).Msg("could not check whether a newer run replaced this run, keeping its result")
		return nil
	}
	if exists {
		return nil
	}
	if err := backoff.Retry(func() error {
		resp, err := c.client.Issues.DeleteComment(c.ctx, projectParts[0], projectParts[1], commentID)
		return permanentError(resp, err)
	}, createBackOffWithRetries()); err != nil {
		return fmt.Errorf("could not delete the result of a run a newer run replaced: %w", err)
	}
	return vcs.ErrRunSuperseded
}

func (c *Client) CreateMergeRequestComment(ctx context.Context, prID int, fullName string, comment string) error {
	ctx, span := otel.Tracer("TFC").Start(ctx, "CreateMergeRequestComment")
	defer span.End()

	_, err := c.PostIssueComment(ctx, prID, fullName, comment)
	return err
}

func (c *Client) CreateMergeRequestCommentWithID(
	ctx context.Context,
	prID int,
	fullName,
	comment string,
) (int64, error) {
	issueComment, err := c.PostIssueComment(ctx, prID, fullName, comment)
	if err != nil {
		return 0, err
	}
	return issueComment.GetID(), nil
}

func (c *Client) UpdateMergeRequestComment(
	ctx context.Context,
	_ int,
	noteID int64,
	fullName,
	comment string,
) error {
	parts, err := splitFullName(fullName)
	if err != nil {
		return err
	}
	_, resp, err := c.client.Issues.EditComment(
		ctx,
		parts[0],
		parts[1],
		noteID,
		&gogithub.IssueComment{Body: &comment},
	)
	return permanentError(resp, err)
}

func (c *Client) CreateMergeRequestDiscussion(ctx context.Context, prID int, fullName string, comment string) (vcs.MRDiscussionNotes, error) {
	ctx, span := otel.Tracer("TFC").Start(ctx, "CreateMergeRequestDiscussion")
	defer span.End()

	// GitHub doesn't support discussion threads AFAICT.
	iss, err := c.PostIssueComment(ctx, prID, fullName, comment)
	return &GithubPRIssueComment{iss}, err
}

func (c *Client) GetMergeRequest(ctx context.Context, prID int, fullName string) (vcs.DetailedMR, error) {
	ctx, span := otel.Tracer("hooks").Start(ctx, "GetMergeRequest")
	defer span.End()

	pr, err := c.GetPullRequest(ctx, fullName, prID)
	if err != nil {
		return nil, err
	}
	return pr, nil
}

func (c *Client) GetRepoFile(ctx context.Context, fullName string, file string, ref string) ([]byte, error) {
	ctx, span := otel.Tracer("TFC").Start(ctx, "GetRepoFile")
	defer span.End()

	if ref == "" {
		ref = "HEAD"
	}
	parts, err := splitFullName(fullName)
	if err != nil {
		return nil, err
	}
	return backoff.RetryWithData(func() ([]byte, error) {
		fileContent, _, resp, err := c.client.Repositories.GetContents(c.ctx, parts[0], parts[1], file, &gogithub.RepositoryContentGetOptions{Ref: ref})
		if err != nil {
			return nil, permanentError(resp, err)
		}

		contents, err := fileContent.GetContent()
		if err != nil {
			return nil, utils.CreatePermanentError(err)
		}

		return []byte(contents), nil
	}, createBackOffWithRetries())
}

// contentsListingLimit is the most entries GitHub's contents API returns for
// one directory.
const contentsListingLimit = 1000

// ListRepoDirectories returns every directory below dir at ref, recursively,
// relative to the repo root. A dir that does not exist at ref yields nothing.
func (c *Client) ListRepoDirectories(ctx context.Context, fullName, dir, ref string) ([]string, error) {
	ctx, span := otel.Tracer("TFC").Start(ctx, "ListRepoDirectories")
	defer span.End()

	if ref == "" {
		ref = "HEAD"
	}
	parts, err := splitFullName(fullName)
	if err != nil {
		return nil, err
	}
	return backoff.RetryWithData(func() ([]string, error) {
		// The trees API takes a tree SHA or a ref, so a subdirectory is resolved
		// to its tree SHA through its parent's listing first.
		treeSHA := ref
		if dir != "" {
			parent := filepath.ToSlash(filepath.Dir(dir))
			if parent == "." {
				parent = ""
			}
			_, entries, resp, err := c.client.Repositories.GetContents(ctx, parts[0], parts[1], parent, &gogithub.RepositoryContentGetOptions{Ref: ref})
			if err != nil {
				if resp != nil && resp.StatusCode == http.StatusNotFound {
					return nil, nil
				}
				return nil, permanentError(resp, err)
			}
			treeSHA = ""
			for _, e := range entries {
				if e.GetPath() == dir && e.GetType() == "dir" {
					treeSHA = e.GetSHA()
				}
			}
			if treeSHA == "" {
				// The contents API returns at most contentsListingLimit entries
				// of a directory, so a full listing cannot show that dir is
				// absent; it may be among the entries left out.
				if len(entries) >= contentsListingLimit {
					return nil, backoff.Permanent(utils.CreatePermanentError(fmt.Errorf("%q has at least %d entries at %s, too many to tell whether %q exists", parent, contentsListingLimit, ref, dir)))
				}
				return nil, nil
			}
		}

		tree, resp, err := c.client.Git.GetTree(ctx, parts[0], parts[1], treeSHA, true)
		if err != nil {
			if resp != nil && resp.StatusCode == http.StatusNotFound {
				return nil, nil
			}
			return nil, permanentError(resp, err)
		}
		// A truncated tree would silently drop directories, and with them the
		// workspaces discovered from them. Neither this nor a capped listing
		// changes on retry.
		if tree.GetTruncated() {
			return nil, backoff.Permanent(utils.CreatePermanentError(fmt.Errorf("tree of %q at %s is too large to list", dir, ref)))
		}

		var dirs []string
		for _, e := range tree.Entries {
			if e.GetType() == "tree" {
				dirs = append(dirs, filepath.ToSlash(filepath.Join(dir, e.GetPath())))
			}
		}
		return dirs, nil
	}, createBackOffWithRetries())
}

func (c *Client) GetMergeRequestModifiedFiles(ctx context.Context, prID int, fullName string) ([]string, error) {
	ctx, span := otel.Tracer("TFC").Start(ctx, "GetMergeRequestModifiedFiles")
	defer span.End()

	pr, err := c.GetPullRequest(ctx, fullName, prID)
	if err != nil {
		return nil, err
	}

	opts := gogithub.ListOptions{
		PerPage: 300,
	}

	if pr.GetChangedFiles() > 0 {
		return backoff.RetryWithData(func() ([]string, error) {
			parts, err := splitFullName(fullName)
			if err != nil {
				return nil, utils.CreatePermanentError(err)
			}
			files, resp, err := c.client.PullRequests.ListFiles(c.ctx, parts[0], parts[1], prID, &opts)
			if err != nil {
				return nil, permanentError(resp, err)
			}
			modifiedFiles := make([]string, len(files))
			for i, file := range files {
				modifiedFiles[i] = file.GetFilename()
			}
			return modifiedFiles, nil
		}, createBackOffWithRetries())
	}
	return []string{}, nil
}

const GITHUB_CLONE_DEPTH_ENV = "TFBUDDY_GITHUB_CLONE_DEPTH"

func (c *Client) CloneMergeRequest(ctx context.Context, project string, mr vcs.MR, dest string) (vcs.GitRepo, error) {
	ctx, span := otel.Tracer("TFC").Start(ctx, "CloneMergeRequest")
	defer span.End()

	parts, err := splitFullName(project)
	if err != nil {
		return nil, err
	}

	repo, err := backoff.RetryWithData(func() (*gogithub.Repository, error) {
		r, resp, err := c.client.Repositories.Get(ctx, parts[0], parts[1])
		return r, permanentError(resp, err)
	}, createBackOffWithRetries())
	if err != nil {
		return nil, err
	}
	log.Debug().Msg(*repo.CloneURL)
	ref := plumbing.NewBranchReferenceName(mr.GetSourceBranch())
	auth := &githttp.BasicAuth{
		Username: parts[0],
		Password: c.token,
	}

	var progress sideband.Progress
	if log.Trace().Enabled() {
		progress = os.Stdout
	}
	cloneDepth := zgit.GetCloneDepth(c.cfg, GITHUB_CLONE_DEPTH_ENV)
	gitRepo, err := git.PlainClone(dest, false, &git.CloneOptions{
		Auth:          auth,
		URL:           *repo.CloneURL,
		ReferenceName: ref,
		SingleBranch:  true,
		Depth:         cloneDepth,
	})

	if err != nil && err != git.ErrRepositoryAlreadyExists {
		return nil, fmt.Errorf("could not clone MR: %v", err)
	}

	wt, _ := gitRepo.Worktree()
	err = wt.Pull(&git.PullOptions{
		//RemoteName:        "",
		ReferenceName: ref,
		//SingleBranch:      false,
		Depth: cloneDepth,
		Auth:  auth,
		//RecurseSubmodules: 0,
		Progress: progress,
		Force:    false,
	})
	if err != nil && err != git.NoErrAlreadyUpToDate {
		return nil, fmt.Errorf("could not pull MR: %v", err)
	}
	if log.Trace().Enabled() {
		// print contents of repo

		//nolint
		filepath.WalkDir(dest, zgit.WalkRepo)
	}
	return zgit.NewRepository(gitRepo, auth, dest), nil
}

func (c *Client) UpdateMergeRequestDiscussionNote(ctx context.Context, mrIID, noteID int, project, discussionID, comment string) (vcs.MRNote, error) {
	//TODO implement me
	//panic("implement me")
	return nil, nil
}

func (c *Client) ResolveMergeRequestDiscussion(ctx context.Context, s string, i int, s2 string) error {
	// This is a NoOp on GitHub
	return nil
}

func (c *Client) ResolveMergeRequestDiscussions(context.Context, string, int, string, string) error {
	return nil
}

func (c *Client) AddMergeRequestDiscussionReply(ctx context.Context, prID int, fullName, discussionID, comment string) (vcs.MRNote, error) {
	ctx, span := otel.Tracer("TFC").Start(ctx, "AddMergeRequestDiscussionReply")
	defer span.End()

	// GitHub doesn't support discussion threads AFAICT.
	iss, err := c.PostIssueComment(ctx, prID, fullName, comment)
	return &IssueComment{iss}, err
}

func (c *Client) SetCommitStatus(ctx context.Context, projectWithNS string, commitSHA string, status vcs.CommitStatusOptions) (vcs.CommitStatus, error) {
	//TODO implement me
	return nil, nil
}

// SetWorkspaceStatus is intentionally a no-op. GitHub commit statuses are not
// implemented (see SetCommitStatus above), so TFBuddy surfaces skipped and
// failed workspaces on GitHub through pull request comments instead.
func (c *Client) SetWorkspaceStatus(ctx context.Context, status vcs.WorkspaceStatus) error {
	log.Debug().Str("workspace", status.Workspace).Str("state", string(status.State)).
		Msg("GitHub commit statuses are not implemented; skipping workspace status")
	return nil
}

// SetNoWorkspacesStatus is not implemented for GitHub, like SetWorkspaceStatus.
func (c *Client) SetNoWorkspacesStatus(ctx context.Context, project, commitSHA string, mrIID int) error {
	log.Debug().Str("commitSHA", commitSHA).Msg("GitHub commit statuses are not implemented; skipping the no-workspaces status")
	return nil
}

func (c *Client) GetPipelinesForCommit(ctx context.Context, projectWithNS string, commitSHA string) ([]vcs.ProjectPipeline, error) {
	//TODO implement me
	return nil, nil
}

func (c *Client) GetCommitJobStatuses(ctx context.Context, projectWithNS string, commitSHA string) ([]vcs.CommitJobStatus, error) {
	//TODO implement me
	return nil, nil
}

func (c *Client) GetAllCommitJobStatuses(ctx context.Context, projectWithNS string, commitSHA string) ([]vcs.CommitJobStatus, error) {
	return nil, nil
}

func (c *Client) GetProjectSettings(ctx context.Context, projectWithNS string) (vcs.ProjectSettings, error) {
	//TODO implement me
	return nil, nil
}

// errAutoModeUnsupported is returned by the calls only Auto Mode makes. Auto Mode is
// GitLab-only: TFBuddy never puts a GitHub pull request in Auto Mode.
var errAutoModeUnsupported = utils.CreatePermanentError(fmt.Errorf("Auto Mode is not supported on GitHub"))

func (c *Client) GetMergeRequestCommits(ctx context.Context, mrIID int, project string) ([]vcs.MRCommit, error) {
	return nil, errAutoModeUnsupported
}

func (c *Client) GetPipelineJobs(ctx context.Context, projectWithNS string, pipelineID int) ([]vcs.PipelineJob, error) {
	return nil, errAutoModeUnsupported
}

func (c *Client) GetMergeRequestChanges(ctx context.Context, mrIID int, project string) (*vcs.MRChanges, error) {
	return nil, errAutoModeUnsupported
}

// SetClassStatus is a no-op, like SetWorkspaceStatus.
func (c *Client) SetClassStatus(ctx context.Context, status vcs.ClassStatus) error {
	return nil
}

func (c *Client) GetIssue(ctx context.Context, owner *gogithub.User, repo string, issueId int) (*gogithub.Issue, error) {
	ctx, span := otel.Tracer("TFC").Start(ctx, "GetIssue")
	defer span.End()

	owName, err := ResolveOwnerName(owner)
	if err != nil {
		return nil, utils.CreatePermanentError(err)
	}
	return backoff.RetryWithData(func() (*gogithub.Issue, error) {
		iss, resp, err := c.client.Issues.Get(ctx, owName, repo, issueId)
		return iss, permanentError(resp, err)
	}, createBackOffWithRetries())
}

func (c *Client) GetPullRequest(ctx context.Context, fullName string, prID int) (*GithubPR, error) {
	ctx, span := otel.Tracer("TFC").Start(ctx, "GetPullRequest")
	defer span.End()

	parts, err := splitFullName(fullName)
	if err != nil {
		return nil, err
	}
	return backoff.RetryWithData(func() (*GithubPR, error) {
		pr, resp, err := c.client.PullRequests.Get(ctx, parts[0], parts[1], prID)
		return &GithubPR{pr}, permanentError(resp, err)
	}, createBackOffWithRetries())
}

// PostIssueComment adds a comment to an existing Pull Request
func (c *Client) PostIssueComment(ctx context.Context, prId int, fullName string, body string) (*gogithub.IssueComment, error) {
	ctx, span := otel.Tracer("TFC").Start(ctx, "PostIssueComment")
	defer span.End()

	projectParts, err := splitFullName(fullName)
	if err != nil {
		return nil, utils.CreatePermanentError(err)
	}
	return backoff.RetryWithData(func() (*gogithub.IssueComment, error) {
		comment := &gogithub.IssueComment{
			Body: String(body),
		}
		iss, resp, err := c.client.Issues.CreateComment(ctx, projectParts[0], projectParts[1], prId, comment)
		if err != nil {
			log.Error().Err(err).Msg("github client: could not post issue comment")
		}

		return iss, permanentError(resp, err)
	}, createBackOffWithRetries())
}

// PostPullRequestComment adds a review comment to an existing PullRequest
func (c *Client) PostPullRequestComment(ctx context.Context, owner, repo string, prId int, body string) error {
	ctx, span := otel.Tracer("TFC").Start(ctx, "PostPullRequestComment")
	defer span.End()

	// TODO: this is broken
	return backoff.Retry(func() error {
		comment := &gogithub.PullRequestComment{
			//InReplyTo:           nil,
			Body: String(body),
		}
		_, resp, err := c.client.PullRequests.CreateComment(c.ctx, owner, repo, int(prId), comment)
		if err != nil {
			log.Error().Err(err).Msg("could not post pull request comment")
		}
		return permanentError(resp, err)
	}, createBackOffWithRetries())
}

func String(str string) *string {
	return &str
}

// ResolveOwnerName is a helper func to find a name for the repo owner, which
// could be in the `Name` field or `Login.
func ResolveOwnerName(owner *gogithub.User) (string, error) {
	name := owner.Name
	if name == nil {
		name = owner.Login
		if name == nil {
			log.Error().Msg("owner name/login is nil")
			return "", fmt.Errorf("owner name/login is nil. %w", utils.ErrPermanent)
		}
	}
	return *name, nil
}

func splitFullName(fullName string) ([]string, error) {
	parts := strings.Split(fullName, "/")
	if len(parts) != 2 {
		return nil, fmt.Errorf("github client: invalid repo format. %w", utils.ErrPermanent)
	}
	return parts, nil
}

// ensure type complies with interface
//var _ vcs.MRNote = (*PRComment)(nil)
//type PRComment struct {
//	*gogithub.IssueComment
//}
