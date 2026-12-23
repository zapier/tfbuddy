package runner

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
)

// DefaultGuardedPaths are the files that decide what a runner pipeline runs
// and with which policies: the CI configuration and everything it includes,
// and the scripts the tfr jobs run.
var DefaultGuardedPaths = []string{".gitlab-ci.yml", ".gitlab/**", "scripts/tfr/**", "ci/**", "cells/**"}

// matchGuarded reports whether file matches a guarded path: "dir/**" is
// everything under dir, anything else is a path.Match pattern. A malformed
// pattern matches everything.
func matchGuarded(pattern, file string) bool {
	if dir, ok := strings.CutSuffix(pattern, "/**"); ok {
		return strings.HasPrefix(file, dir+"/")
	}
	ok, err := path.Match(pattern, file)
	return ok || err != nil
}

// Guarded returns the files that match a guarded path.
func (s Settings) Guarded(files []string) []string {
	var out []string
	for _, f := range files {
		f = strings.TrimPrefix(f, "/")
		for _, p := range s.GuardedPaths {
			if matchGuarded(p, f) {
				out = append(out, f)
				break
			}
		}
	}
	return out
}

// RunnerFilesError means a merge request changes guarded files whose code
// owners haven't approved it.
type RunnerFilesError struct {
	SHA   string
	Files []string
	// Unapproved are the code owner rules covering Files that aren't approved.
	Unapproved []string
	// Uncovered are the Files no code owner rule covers.
	Uncovered []string
}

func (e *RunnerFilesError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "this merge request changes files that decide what runner pipelines run (%s), so runner plans and applies wait for their code owners", listSome(e.Files))
	if len(e.Unapproved) > 0 {
		fmt.Fprintf(&b, ". At %s these code owner rules are not approved: %s", shortSHA(e.SHA), listSome(e.Unapproved))
	}
	if len(e.Uncovered) > 0 {
		fmt.Fprintf(&b, ". No code owner rule covers %s: CODEOWNERS on the target branch must name owners for them", listSome(e.Uncovered))
	}
	b.WriteString(". After the code owners approve, comment `tfc plan`")
	return b.String()
}

func listSome(items []string) string {
	const most = 5
	if len(items) <= most {
		return strings.Join(items, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(items[:most], ", "), len(items)-most)
}

// CheckRunnerFiles refuses runner pipelines, plans and applies, for a merge
// request that doesn't target the project's default branch: TFBuddy reads the
// guarded files a merge request changes from its diff against its target, so
// one into a branch that already changes them would show none, and approval
// rules usually cover only the default branch. It also refuses them for a
// merge request that changes a guarded file until every code owner rule
// covering it is approved at sha. In a project listed in GuardedRepos it also
// refuses plans until the merge request is approved at sha. The head, the
// target, the changed files and the approvals all come from GitLab.
func (c *Client) CheckRunnerFiles(ctx context.Context, project string, iid int, sha string) error {
	mr, err := c.checkHead(ctx, project, iid, sha)
	if err != nil {
		return err
	}
	def, err := c.defaultBranch(ctx, project)
	if err != nil {
		return err
	}
	if err := c.checkTarget(mr, project, iid, def); err != nil {
		return err
	}
	needApproval := c.settings.PlanNeedsApproval(project)
	if mr.Overflow {
		return refuse(fmt.Errorf("merge request !%d changes more files than GitLab lists, so TFBuddy can't tell whether it changes runner files", iid))
	}
	files, err := c.api.ListMergeRequestFiles(ctx, project, iid)
	if err != nil {
		return fmt.Errorf("could not list the files of merge request !%d: %w", iid, err)
	}
	guarded := c.settings.Guarded(files)
	approval := approvalRead{approved: true}
	if needApproval {
		// mr was read before the approval, so its status says whether
		// GitLab had settled the approvals when they were read.
		if approval, err = c.readApproval(ctx, project, iid, sha, def, mr.DetailedMergeStatus); err != nil {
			return err
		}
	}
	// The code owner rules are read after the approval, so a wait for
	// GitLab to settle the approvals also covers them: a push can remove a
	// code owner's approval while the merge request stays approved.
	var rules []ApprovalRule
	if len(guarded) > 0 && approval.approved {
		if rules, err = c.api.ListApprovalRules(ctx, project, iid); err != nil {
			return fmt.Errorf("could not read the approval rules of merge request !%d: %w", iid, err)
		}
	}
	// The files, rules and approval are sha's only if the head didn't move
	// meanwhile, and the files and the approval count only if the target
	// didn't change.
	if mr, err = c.checkHead(ctx, project, iid, sha); err != nil {
		return err
	}
	if err := c.checkTarget(mr, project, iid, def); err != nil {
		return err
	}
	if !approval.approved {
		err := fmt.Errorf("merge request !%d is %w at %s, and runner plans in %s wait for its approval", iid, ErrNotApproved, shortSHA(sha), project)
		if approval.unsettled != "" {
			err = &ApprovalSyncError{Status: approval.unsettled, Waited: approval.waited, Err: err}
		}
		return refuse(err)
	}
	if len(guarded) == 0 {
		return nil
	}
	unapproved, uncovered := codeOwnerVerdict(guarded, rules)
	if len(unapproved) == 0 && len(uncovered) == 0 {
		return nil
	}
	return refuse(&RunnerFilesError{SHA: sha, Files: guarded, Unapproved: unapproved, Uncovered: uncovered})
}

// GitLab's detailed merge statuses while it may still change its approval
// verdict: approvals_syncing until its approval-reset worker has run after a
// push, and the states before any merge check has run.
var approvalsSettlingStatuses = []string{"approvals_syncing", "checking", "unchecked", "preparing"}

func approvalsSettling(status string) bool {
	return slices.Contains(approvalsSettlingStatuses, status)
}

// Backoff between approval reads while GitLab settles the approvals.
const (
	approvalSyncFirstDelay = time.Second
	approvalSyncMaxDelay   = 5 * time.Second
	// approvalSyncReadGrace is how long the reads after the last sleep may
	// take, by default: the sleeps end at ApprovalSyncWait, and the wait's
	// reads at most this much later.
	approvalSyncReadGrace = 5 * time.Second
)

// ApprovalSyncError means a merge request was still not approved when TFBuddy
// stopped waiting for GitLab to settle its approvals after a push. GitLab may
// still keep them.
type ApprovalSyncError struct {
	// Status is GitLab's last detailed merge status.
	Status string
	Waited time.Duration
	// Err is the not-approved refusal.
	Err error
}

func (e *ApprovalSyncError) Error() string {
	msg := fmt.Sprintf("%v. GitLab was still syncing approvals after a push (`%s`)", e.Err, e.Status)
	if e.Waited > 0 {
		msg += fmt.Sprintf(" when TFBuddy stopped waiting after %s", e.Waited.Round(time.Second))
	}
	return msg
}

func (e *ApprovalSyncError) Unwrap() error { return e.Err }

// approvalRead is what readApproval found.
type approvalRead struct {
	approved bool
	// unsettled is GitLab's detailed merge status when TFBuddy stopped
	// waiting for it to settle; "" when GitLab had settled.
	unsettled string
	waited    time.Duration
}

// readApproval reads GitLab's verdict on the merge request's approval rules.
//
// For up to 15 s after a push GitLab reports the merge request as not
// approved while its approval-reset worker decides which approvals the new
// diff keeps (detailed_merge_status approvals_syncing). A push that doesn't
// change the diff keeps them. So a "not approved" read while GitLab is still
// settling is read again, with backoff, for up to ApprovalSyncWait. status is
// the detailed merge status read before the first approval read; each later
// approval read follows a fresh read of the head, target and status, so a
// head that moves during the wait is refused as moved. Only GitLab's own
// verdict counts, and the caller reads the head once more after it.
//
// The reads after the first one share the wait's deadline, ApprovalSyncWait
// plus approvalReadGrace, so a slow or stalled GitLab can't stretch the
// wait much past ApprovalSyncWait, and the last poll still has time to read.
// Running out of it while GitLab still reported a transient status ends the
// wait like the budget does. A canceled ctx is still an error, and so is a
// failed read once GitLab reported a settled status.
func (c *Client) readApproval(ctx context.Context, project string, iid int, sha, def, status string) (approvalRead, error) {
	start := c.now()
	waitCtx, cancel := context.WithTimeout(ctx, c.settings.ApprovalSyncWait+c.approvalReadGrace)
	defer cancel()
	stopped := func(reads int) (approvalRead, bool) {
		if ctx.Err() != nil || waitCtx.Err() == nil || !approvalsSettling(status) {
			return approvalRead{}, false
		}
		waited := c.now().Sub(start)
		log.Info().Str("project", project).Int("mergeRequestID", iid).Str("sha", sha).Str("status", status).
			Dur("waited", waited).Int("reads", reads).Msg("GitLab was still syncing the approvals when the wait's deadline passed")
		return approvalRead{unsettled: status, waited: waited}, true
	}
	delay := approvalSyncFirstDelay
	for reads := 1; ; reads++ {
		readCtx := ctx
		if reads > 1 {
			readCtx = waitCtx
		}
		approved, err := c.api.MergeRequestApproved(readCtx, project, iid)
		if err != nil {
			if reads > 1 {
				if r, ok := stopped(reads); ok {
					return r, nil
				}
			}
			return approvalRead{}, fmt.Errorf("could not read the approvals of merge request !%d: %w", iid, err)
		}
		waited := c.now().Sub(start)
		settling := approvalsSettling(status)
		if approved || !settling {
			if reads > 1 {
				log.Info().Str("project", project).Int("mergeRequestID", iid).Str("sha", sha).Bool("approved", approved).
					Str("status", status).Dur("waited", waited).Int("reads", reads).Msg("GitLab settled the approvals")
			}
			return approvalRead{approved: approved, waited: waited}, nil
		}
		left := c.settings.ApprovalSyncWait - waited
		if left <= 0 {
			log.Info().Str("project", project).Int("mergeRequestID", iid).Str("sha", sha).Str("status", status).
				Dur("waited", waited).Int("reads", reads).Msg("GitLab was still syncing the approvals when TFBuddy stopped waiting")
			return approvalRead{unsettled: status, waited: waited}, nil
		}
		if err := c.sleep(waitCtx, min(delay, left)); err != nil {
			if r, ok := stopped(reads); ok {
				return r, nil
			}
			return approvalRead{}, fmt.Errorf("stopped waiting for GitLab to sync the approvals of merge request !%d: %w", iid, err)
		}
		delay = min(2*delay, approvalSyncMaxDelay)
		mr, err := c.checkHead(waitCtx, project, iid, sha)
		if err != nil {
			if r, ok := stopped(reads); ok {
				return r, nil
			}
			return approvalRead{}, err
		}
		if err := c.checkTarget(mr, project, iid, def); err != nil {
			return approvalRead{}, err
		}
		status = mr.DetailedMergeStatus
	}
}

// A rule needs at least one approval even when the branch makes code owners
// optional.
func (r ApprovalRule) satisfied() bool {
	return r.Approved && r.ApprovedBy >= max(1, r.ApprovalsRequired)
}

func (r ApprovalRule) label() string {
	if r.Section != "" && r.Section != "codeowners" {
		return fmt.Sprintf("[%s] %s", r.Section, r.Name)
	}
	return r.Name
}

func codeOwnerVerdict(files []string, rules []ApprovalRule) (unapproved, uncovered []string) {
	seen := map[string]bool{}
	for _, f := range files {
		matched := codeOwnerRulesFor(f, rules)
		if len(matched) == 0 {
			uncovered = append(uncovered, f)
			continue
		}
		for _, r := range matched {
			if l := r.label(); !r.satisfied() && !seen[l] {
				seen[l] = true
				unapproved = append(unapproved, l)
			}
		}
	}
	return unapproved, uncovered
}

// codeOwnerRulesFor returns the code owner rules whose pattern matches file.
// GitLab only knows the last matching line of each section, which TFBuddy
// can't see, so every matching rule counts, except a catch-all next to a
// narrower rule of its section: a catch-all after a narrower line would have
// replaced that rule.
func codeOwnerRulesFor(file string, rules []ApprovalRule) []ApprovalRule {
	var matched []ApprovalRule
	narrow := map[string]bool{}
	for _, r := range rules {
		if r.CodeOwner && codeOwnerMatch(r.Name, file) {
			matched = append(matched, r)
			if !catchAll(r.Name) {
				narrow[r.Section] = true
			}
		}
	}
	out := matched[:0]
	for _, r := range matched {
		if !catchAll(r.Name) || !narrow[r.Section] {
			out = append(out, r)
		}
	}
	return out
}

func catchAll(pattern string) bool {
	switch strings.TrimSpace(pattern) {
	case "*", "**", "/**", "**/*", "/**/*":
		return true
	}
	return false
}

// codeOwnerMatch reports whether a CODEOWNERS pattern matches file the way
// GitLab matches it: a pattern without a leading slash matches at any depth,
// a trailing slash means everything below, and ** spans directories. A
// pattern naming a directory without the trailing slash also matches what is
// below it; matching more is the safe side.
func codeOwnerMatch(pattern, file string) bool {
	p := strings.TrimSpace(pattern)
	if p == "" {
		return false
	}
	if p == "*" {
		p = "/**/*"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/**/" + p
	}
	dir := strings.HasSuffix(p, "/")
	if dir {
		p += "**/*"
	}
	ps := strings.Split(strings.TrimPrefix(p, "/"), "/")
	fs := strings.Split(strings.TrimPrefix(file, "/"), "/")
	if globMatch(ps, fs) {
		return true
	}
	if last := ps[len(ps)-1]; !dir && !strings.ContainsAny(last, `*?[\`) {
		return globMatch(append(append([]string{}, ps...), "**", "*"), fs)
	}
	return false
}

// globMatch matches path segments; a "**" segment spans any number of them.
func globMatch(ps, fs []string) bool {
	for len(ps) > 0 {
		if ps[0] == "**" {
			for i := 0; i <= len(fs); i++ {
				if globMatch(ps[1:], fs[i:]) {
					return true
				}
			}
			return false
		}
		if len(fs) == 0 {
			return false
		}
		if ok, err := path.Match(ps[0], fs[0]); err != nil || !ok {
			return false
		}
		ps, fs = ps[1:], fs[1:]
	}
	return len(fs) == 0
}
