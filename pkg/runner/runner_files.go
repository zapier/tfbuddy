package runner

import (
	"context"
	"fmt"
	"path"
	"strings"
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

// CheckRunnerFiles refuses runner pipelines for a merge request that changes a
// guarded file until every code owner rule covering it is approved at sha. In
// a project listed in PlanApprovalRepos it also refuses them, plans included,
// until the merge request targets the default branch and is approved at sha:
// an approval on another branch may need no reviewer. The head, the changed
// files and the approvals all come from GitLab.
func (c *Client) CheckRunnerFiles(ctx context.Context, project string, iid int, sha string) error {
	mr, err := c.checkHead(ctx, project, iid, sha)
	if err != nil {
		return err
	}
	needApproval := c.settings.PlanNeedsApproval(project)
	var def string
	if needApproval {
		if def, err = c.defaultBranch(ctx, project); err != nil {
			return err
		}
		if err := checkTarget(mr, iid, def); err != nil {
			return err
		}
	}
	if mr.Overflow {
		return refuse(fmt.Errorf("merge request !%d changes more files than GitLab lists, so TFBuddy can't tell whether it changes runner files", iid))
	}
	files, err := c.api.ListMergeRequestFiles(ctx, project, iid)
	if err != nil {
		return fmt.Errorf("could not list the files of merge request !%d: %w", iid, err)
	}
	guarded := c.settings.Guarded(files)
	var rules []ApprovalRule
	if len(guarded) > 0 {
		if rules, err = c.api.ListApprovalRules(ctx, project, iid); err != nil {
			return fmt.Errorf("could not read the approval rules of merge request !%d: %w", iid, err)
		}
	}
	approved := true
	if needApproval {
		if approved, err = c.api.MergeRequestApproved(ctx, project, iid); err != nil {
			return fmt.Errorf("could not read the approvals of merge request !%d: %w", iid, err)
		}
	}
	// The files, rules and approval are sha's only if the head didn't move
	// meanwhile, and the approval counts only if the target didn't change.
	if mr, err = c.checkHead(ctx, project, iid, sha); err != nil {
		return err
	}
	if needApproval {
		if err := checkTarget(mr, iid, def); err != nil {
			return err
		}
	}
	if !approved {
		return refuse(fmt.Errorf("merge request !%d is %w at %s, and runner plans in %s wait for its approval", iid, ErrNotApproved, shortSHA(sha), project))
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
