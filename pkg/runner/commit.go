package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/rs/zerolog/log"
)

// ErrRefused marks a run TFBuddy refused to start. The error says why.
var ErrRefused = errors.New("refused")

// ErrNotApproved means the merge request is not approved at the commit.
var ErrNotApproved = errors.New("not approved")

type refusal struct{ err error }

func (r *refusal) Error() string   { return r.err.Error() }
func (r *refusal) Unwrap() []error { return []error{r.err, ErrRefused} }

func refuse(err error) error { return &refusal{err: err} }

// HeadMovedError means the merge request's head, or the branch a plan runs
// on, is no longer the commit TFBuddy was asked to run.
type HeadMovedError struct {
	Want, Head string
	// Branch is set when the source branch moved ahead of the merge request.
	Branch string
}

func (e *HeadMovedError) Error() string {
	if e.Branch != "" {
		return fmt.Sprintf("branch %s is at %s, not %s", e.Branch, shortSHA(e.Head), shortSHA(e.Want))
	}
	return fmt.Sprintf("the merge request's head is %s, not %s", shortSHA(e.Head), shortSHA(e.Want))
}

// PipelineCommitError means GitLab created the pipeline on another commit.
type PipelineCommitError struct {
	Pipeline  int
	Want, Got string
	// CancelErr is set when the pipeline could not be canceled.
	CancelErr error
}

func (e *PipelineCommitError) Error() string {
	got := shortSHA(e.Got)
	if got == "" {
		got = "an unknown commit"
	}
	if e.CancelErr != nil {
		return fmt.Sprintf("GitLab created pipeline %d on %s, not %s, and TFBuddy could not cancel it (%v): cancel it by hand",
			e.Pipeline, got, shortSHA(e.Want), e.CancelErr)
	}
	return fmt.Sprintf("GitLab created pipeline %d on %s, not %s, so TFBuddy canceled it", e.Pipeline, got, shortSHA(e.Want))
}

// TargetBranchError means the merge request doesn't target the project's
// default branch.
type TargetBranchError struct {
	IID             int
	Target, Default string
}

func (e *TargetBranchError) Error() string {
	return fmt.Sprintf("merge request !%d targets branch %s, not the default branch %s", e.IID, e.Target, e.Default)
}

func sameSHA(a, b string) bool {
	return a != "" && strings.EqualFold(a, b)
}

// checkHead refuses unless the merge request is open, from a branch of its
// own project, and its head is sha.
func (c *Client) checkHead(ctx context.Context, project string, iid int, sha string) (*MergeRequest, error) {
	mr, err := c.api.GetMergeRequest(ctx, project, iid)
	if err != nil {
		return nil, fmt.Errorf("could not read merge request !%d: %w", iid, err)
	}
	switch {
	case mr.State != "opened":
		return nil, refuse(fmt.Errorf("merge request !%d is %s", iid, mr.State))
	case mr.SourceProjectID != mr.ProjectID:
		return nil, refuse(fmt.Errorf("merge request !%d comes from a fork; runner mode runs only branches of %s", iid, project))
	case !sameSHA(mr.SHA, sha):
		return nil, refuse(&HeadMovedError{Want: sha, Head: mr.SHA})
	}
	return mr, nil
}

// checkApprovedHead refuses unless the merge request targets the default
// branch, is approved and its head is req.SHA. That means "approved at this
// head" only in a project that resets approvals on push
// (reset_approvals_on_push). It returns the default branch.
func (c *Client) checkApprovedHead(ctx context.Context, req PipelineRequest) (string, error) {
	mr, err := c.checkHead(ctx, req.Project, req.MergeRequestIID, req.SHA)
	if err != nil {
		return "", err
	}
	def, err := c.defaultBranch(ctx, req.Project)
	if err != nil {
		return "", err
	}
	if err := checkTarget(mr, req.MergeRequestIID, def); err != nil {
		return "", err
	}
	approved, err := c.api.MergeRequestApproved(ctx, req.Project, req.MergeRequestIID)
	if err != nil {
		return "", fmt.Errorf("could not read the approvals of merge request !%d: %w", req.MergeRequestIID, err)
	}
	if !approved {
		return "", refuse(fmt.Errorf("merge request !%d is %w at %s", req.MergeRequestIID, ErrNotApproved, shortSHA(req.SHA)))
	}
	return def, nil
}

// CheckApprovedHead refuses unless the merge request targets the default
// branch, is approved and its head is sha, as an apply checks before it
// creates its pipeline.
func (c *Client) CheckApprovedHead(ctx context.Context, project string, iid int, sha string) error {
	_, err := c.checkApprovedHead(ctx, PipelineRequest{Project: project, MergeRequestIID: iid, SHA: sha})
	return err
}

func (c *Client) defaultBranch(ctx context.Context, project string) (string, error) {
	def, err := c.api.GetDefaultBranch(ctx, project)
	if err != nil {
		return "", fmt.Errorf("could not read the default branch of %s: %w", project, err)
	}
	if def == "" {
		return "", refuse(fmt.Errorf("%s has no default branch", project))
	}
	return def, nil
}

// checkTarget refuses a merge request into any branch but the default one.
// Approval rules such as required code owners usually cover only the default
// branch, and an apply changes infrastructure before anything merges.
func checkTarget(mr *MergeRequest, iid int, def string) error {
	if mr.TargetBranch != def {
		return refuse(&TargetBranchError{IID: iid, Target: mr.TargetBranch, Default: def})
	}
	return nil
}

// An apply runs on a branch of its own, created at the approved commit, so a
// push to the merge request's branch can't change what it runs. The random
// part keeps anyone from creating it first.
const pinnedBranchPrefix = "tfr/apply/"

var pinnedBranchPattern = regexp.MustCompile(`^tfr/apply/[0-9]+-[0-9a-f]{12}-[0-9a-f]{8}$`)

// IsPinnedBranch reports whether ref is a branch TFBuddy created for an
// apply.
func IsPinnedBranch(ref string) bool {
	return pinnedBranchPattern.MatchString(ref)
}

func pinnedBranchName(iid int, sha, nonce string) string {
	return fmt.Sprintf("%s%d-%s-%s", pinnedBranchPrefix, iid, strings.ToLower(sha)[:12], nonce)
}

func randomNonce() string {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("crypto/rand failed: %v", err))
	}
	return hex.EncodeToString(b)
}

// startApply creates the apply pipeline on a branch pinned to req.SHA, and
// only while the merge request is approved at that commit.
func (c *Client) startApply(ctx context.Context, req PipelineRequest) (*Pipeline, error) {
	if c.apply == nil {
		return nil, ErrNoApplyIdentity
	}
	def, err := c.checkApprovedHead(ctx, req)
	if err != nil {
		return nil, err
	}
	sha := strings.ToLower(req.SHA)
	branch := pinnedBranchName(req.MergeRequestIID, sha, c.nonce())
	at, err := c.api.CreateBranch(ctx, req.Project, branch, sha)
	if err != nil {
		return nil, fmt.Errorf("could not create branch %s at %s: %w", branch, shortSHA(sha), err)
	}
	if !sameSHA(at, sha) {
		c.deleteBranch(ctx, req.Project, branch)
		return nil, fmt.Errorf("GitLab created branch %s at %s, not %s", branch, shortSHA(at), shortSHA(sha))
	}
	// Read again, so a push or a retarget during the approval read is caught.
	mr, err := c.checkHead(ctx, req.Project, req.MergeRequestIID, sha)
	if err == nil {
		err = checkTarget(mr, req.MergeRequestIID, def)
	}
	if err != nil {
		c.deleteBranch(ctx, req.Project, branch)
		return nil, err
	}
	p, err := c.apply.CreatePipeline(ctx, req.Project, branch, req.Variables())
	if err != nil {
		c.deleteBranch(ctx, req.Project, branch)
		return nil, err
	}
	if err := c.checkPipelineCommit(ctx, ActionApply, p, sha); err != nil {
		c.deleteBranch(ctx, req.Project, branch)
		return nil, err
	}
	return p, nil
}

// startPlan creates the plan pipeline on the merge request's branch, which
// must still be at req.SHA.
func (c *Client) startPlan(ctx context.Context, req PipelineRequest) (*Pipeline, error) {
	tip, err := c.api.GetBranchCommit(ctx, req.Project, req.Ref)
	if err != nil {
		return nil, fmt.Errorf("could not read branch %s: %w", req.Ref, err)
	}
	if !sameSHA(tip, req.SHA) {
		return nil, refuse(&HeadMovedError{Want: req.SHA, Head: tip, Branch: req.Ref})
	}
	p, err := c.api.CreatePipeline(ctx, req.Project, req.Ref, req.Variables())
	if err != nil {
		return nil, err
	}
	if err := c.checkPipelineCommit(ctx, ActionPlan, p, req.SHA); err != nil {
		return nil, err
	}
	return p, nil
}

// checkPipelineCommit cancels a pipeline GitLab created on any commit but
// sha. The CI job also checks it, but only after its before_script ran.
func (c *Client) checkPipelineCommit(ctx context.Context, action string, p *Pipeline, sha string) error {
	if p.ID <= 0 || p.ProjectID <= 0 {
		return fmt.Errorf("GitLab returned a pipeline without an ID")
	}
	if sameSHA(p.SHA, sha) {
		return nil
	}
	perr := &PipelineCommitError{Pipeline: p.ID, Want: sha, Got: p.SHA}
	if err := c.api.CancelPipeline(ctx, p.ProjectID, p.ID); err != nil {
		perr.CancelErr = err
	}
	log.Error().Int("project", p.ProjectID).Int("pipeline", p.ID).Str("pipelineSHA", p.SHA).Str("sha", sha).
		Bool("canceled", perr.CancelErr == nil).Msg("runner pipeline was created on another commit")
	pipelinesCanceled.WithLabelValues(action).Inc()
	return refuse(perr)
}

func (c *Client) deleteBranch(ctx context.Context, project, branch string) {
	if err := c.api.DeleteBranch(ctx, project, branch); err != nil && !errors.Is(err, ErrNotFound) {
		log.Error().Err(err).Str("project", project).Str("branch", branch).Msg("could not delete the runner apply branch")
	}
}

// ReleaseRef deletes the branch an apply ran on once its job has finished.
// The branch stays while the job may still fetch it, whatever the pipeline's
// status says: TFBuddy's own failed status can finish the pipeline while the
// job still waits for its resource group.
func (c *Client) ReleaseRef(ctx context.Context, runID string) error {
	projectID, pipelineID, err := ParseRunID(runID)
	if err != nil {
		return err
	}
	p, err := c.api.GetPipeline(ctx, projectID, pipelineID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("could not read pipeline %d: %w", pipelineID, err)
	}
	if !IsPinnedBranch(p.Ref) {
		return nil
	}
	job, err := c.job(ctx, projectID, pipelineID, ActionApply)
	if err != nil {
		return err
	}
	switch {
	case job != nil && !finishedStatuses[job.Status]:
		return fmt.Errorf("the %s job of pipeline %d is still %s, so branch %s stays", JobName(ActionApply), pipelineID, job.Status, p.Ref)
	case job == nil && !finishedStatuses[p.Status]:
		return fmt.Errorf("pipeline %d is still %s and has no %s job yet, so branch %s stays", pipelineID, p.Status, JobName(ActionApply), p.Ref)
	}
	err = c.api.DeleteBranch(ctx, strconv.Itoa(projectID), p.Ref)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return fmt.Errorf("could not delete branch %s: %w", p.Ref, err)
	}
	return nil
}
