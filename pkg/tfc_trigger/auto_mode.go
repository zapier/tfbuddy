package tfc_trigger

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/cenkalti/backoff/v4"
	"github.com/rs/zerolog/log"
	"github.com/zapier/tfbuddy/pkg/runner"
	"github.com/zapier/tfbuddy/pkg/utils"
	"github.com/zapier/tfbuddy/pkg/vcs"
	"go.opentelemetry.io/otel"
	"gopkg.in/yaml.v2"
)

// ClassNone is what ClassFor returns for a merge request that fits no class.
// Such a merge request falls back to Manual Mode: a code owner approves it and
// a person applies it with `tfc apply`.
const ClassNone = ""

// classNameRegex limits class names to what the runner passes to a policy as
// TFR_CLASS, unquoted.
var classNameRegex = runner.ClassPattern

// AutoModeConfig is the `autoMode` section of .tfbuddy.yaml. TFBuddy only ever
// reads it from the project's default branch, and only for a merge request
// that targets that branch, so an MR can neither add its author to the list
// nor widen a class, and neither can a branch nobody protects.
type AutoModeConfig struct {
	Authors []*AutoModeAuthor `yaml:"authors"`
	Classes []*AutoModeClass  `yaml:"classes"`
	// AutomaticApprovers are the users, such as an approval bot, whose
	// approval is automatic. For an MR that fell back to Manual Mode, neither
	// their approval nor an Auto Mode author's counts: `tfc apply` needs one
	// from anyone else.
	AutomaticApprovers []string `yaml:"automaticApprovers"`
	// RequiredJobs are CI jobs that must be in the head commit's pipeline,
	// and whose latest run must have succeeded, before an approval applies
	// an Auto Mode MR. A manual, skipped or allowed-to-fail job does not
	// count as succeeded. List the review jobs an automatic approver relies on.
	RequiredJobs []string `yaml:"requiredJobs"`
	// ProtectedDirs are more directory names that no Auto Mode merge request
	// may change, at any depth, on top of the built-in `.gitlab` directory and
	// `.gitlab-ci.yml` files. List the directories that configure the review
	// jobs Auto Mode relies on, such as an AI review's prompt directory.
	ProtectedDirs []string `yaml:"protectedDirs"`
}

// AutoModeAuthor is a GitLab user whose merge requests run in Auto Mode.
type AutoModeAuthor struct {
	// Username is matched against the merge request author read from the
	// GitLab API, never a note or commit author, which anyone can set.
	Username string `yaml:"username"`
	// CommitEmails are the git author and committer emails this user's commits
	// carry. A commit with any other email makes the merge request fall back to
	// Manual Mode.
	CommitEmails []string `yaml:"commitEmails"`
}

// AutoModeClass is a change class: a merge request has it when its author is one
// of Authors, every file it changes matches one of Paths, and every workspace
// it affects matches one of Workspaces.
type AutoModeClass struct {
	Name    string   `yaml:"name"`
	Authors []string `yaml:"authors"`
	Paths   []string `yaml:"paths"`
	// Workspaces are doublestar globs over workspace names, such as
	// `services-*`. A class without any matches no merge request.
	Workspaces []string `yaml:"workspaces"`
	// AllowedChanges, when set, are the only Terraform changes the class
	// takes: address patterns such as `module.*.version` (see
	// diffTerraformFile for addresses). Every changed attribute of every
	// changed `.tf` file must have a value change at an address one of them
	// matches; an added or removed block or attribute, and an added,
	// deleted, renamed or unparsable `.tf` file, never fits. Other files the
	// paths allow are not compared.
	AllowedChanges []string `yaml:"allowedChanges"`
	// RequiredFiles are file names, such as `.terraform.lock.hcl`, that must
	// exist at the head commit in the directory of every workspace the MR
	// affects.
	RequiredFiles []string `yaml:"requiredFiles"`
	// MergeOnly makes the class one that Auto Mode never applies. An
	// approved MR whose class plans all passed without changes is merged
	// without an apply, as for any class. A class plan with changes puts the
	// MR in Manual Mode, as a failed class plan does, and so does a `tfc
	// apply` comment.
	MergeOnly bool `yaml:"mergeOnly"`
}

// Class returns the class named name, or nil when there is none.
func (c *AutoModeConfig) Class(name string) *AutoModeClass {
	if c == nil {
		return nil
	}
	for _, class := range c.Classes {
		if class.Name == name {
			return class
		}
	}
	return nil
}

// MergeOnly reports whether the class named name is merge-only. A class the
// config does not have is not.
func (c *AutoModeConfig) MergeOnly(name string) bool {
	class := c.Class(name)
	return class != nil && class.MergeOnly
}

// MergeOnlyChangesReason is the Manual Mode reason of an MR of the merge-only
// class whose plans for workspaces have changes.
func MergeOnlyChangesReason(class string, workspaces []string) string {
	return fmt.Sprintf("class %s is merge-only, and the plan for %s has changes", class, strings.Join(workspaces, ", "))
}

// LoadAutoModeConfig reads the Auto Mode section of .tfbuddy.yaml from the
// project's default branch, for a merge request that targets targetBranch. It
// returns nil, and so puts no merge request in Auto Mode, when targetBranch is
// not the default branch, when the default branch has no .tfbuddy.yaml, or
// when the file has no Auto Mode section.
func LoadAutoModeConfig(ctx context.Context, gl vcs.GitClient, project, targetBranch string) (*AutoModeConfig, error) {
	cfg, _, err := loadDefaultBranchAutoModeConfig(ctx, gl, project, targetBranch, false)
	return cfg, err
}

// loadDefaultBranchAutoModeConfig reads the Auto Mode section of the
// project's default branch, and reports whether targetBranch is that branch.
// For any other target it reads nothing unless anyTarget is set: an MR into
// another branch never runs in Auto Mode, but it may have fallen back to
// Manual Mode before it was retargeted, and the fallback needs the config's
// automatic approvers.
func loadDefaultBranchAutoModeConfig(ctx context.Context, gl vcs.GitClient, project, targetBranch string, anyTarget bool) (*AutoModeConfig, bool, error) {
	ctx, span := otel.Tracer("TFC").Start(ctx, "LoadAutoModeConfig")
	defer span.End()

	if targetBranch == "" {
		return nil, false, utils.CreatePermanentError(errors.New("cannot read the Auto Mode config without a target branch"))
	}
	settings, err := gl.GetProjectSettings(ctx, project)
	if err != nil {
		return nil, false, fmt.Errorf("could not read the project's default branch: %w", err)
	}
	if settings == nil {
		return nil, false, utils.CreatePermanentError(errors.New("could not read the project's default branch: no project settings"))
	}
	defaultBranch := settings.GetDefaultBranch()
	targetsDefault := defaultBranch != "" && targetBranch == defaultBranch
	if !targetsDefault {
		// Only the default branch is protected the way Auto Mode needs: an MR
		// into any other branch is a Manual Mode MR, whatever that branch's
		// .tfbuddy.yaml says.
		log.Debug().Str("project", project).Str("targetBranch", targetBranch).Str("defaultBranch", defaultBranch).
			Msg("merge request does not target the default branch, so it has no Auto Mode")
		if !anyTarget || defaultBranch == "" {
			return nil, false, nil
		}
	}
	b, err := gl.GetRepoFile(ctx, project, ProjectConfigFilename, defaultBranch)
	if err != nil {
		// GitLab refused the read, most likely because the branch has no
		// file. Treating that as "no Auto Mode" fails safe: the MR takes the
		// normal flow and nothing applies without a `tfc apply`.
		if errors.Is(err, utils.ErrPermanent) {
			log.Debug().Err(err).Str("branch", defaultBranch).Msg("no Auto Mode config on the default branch")
			return nil, targetsDefault, nil
		}
		return nil, false, fmt.Errorf("could not read %s from %s: %w", ProjectConfigFilename, defaultBranch, err)
	}
	cfg, err := parseAutoModeConfig(b)
	return cfg, targetsDefault, err
}

func parseAutoModeConfig(b []byte) (*AutoModeConfig, error) {
	var file struct {
		AutoMode *AutoModeConfig `yaml:"autoMode"`
	}
	if err := yaml.Unmarshal(b, &file); err != nil {
		return nil, fmt.Errorf("could not parse the Auto Mode section of %s: %v. %w", ProjectConfigFilename, err, utils.ErrPermanent)
	}
	if file.AutoMode == nil {
		return nil, nil
	}
	if err := file.AutoMode.validate(); err != nil {
		return nil, utils.CreatePermanentError(fmt.Errorf("invalid Auto Mode section in %s: %w", ProjectConfigFilename, err))
	}
	return file.AutoMode, nil
}

func (c *AutoModeConfig) validate() error {
	for i, a := range c.Authors {
		if a == nil || a.Username == "" {
			return fmt.Errorf("authors[%d] has no username", i)
		}
	}
	for i, u := range c.AutomaticApprovers {
		if strings.TrimSpace(u) == "" {
			return fmt.Errorf("automaticApprovers[%d] is empty", i)
		}
	}
	for i, j := range c.RequiredJobs {
		if strings.TrimSpace(j) == "" {
			return fmt.Errorf("requiredJobs[%d] is empty", i)
		}
	}
	for i, d := range c.ProtectedDirs {
		if name := strings.Trim(d, "/"); name == "" || name == "." || name == ".." || strings.Contains(name, "/") {
			return fmt.Errorf("protectedDirs[%d] %q must be a single directory name", i, d)
		}
	}
	names := map[string]bool{}
	for i, class := range c.Classes {
		if class == nil {
			return fmt.Errorf("classes[%d] is empty", i)
		}
		if !classNameRegex.MatchString(class.Name) {
			return fmt.Errorf("classes[%d] name %q must match %s", i, class.Name, classNameRegex)
		}
		if names[class.Name] {
			return fmt.Errorf("classes[%d] repeats the name %q", i, class.Name)
		}
		names[class.Name] = true
		if len(class.Authors) == 0 || len(class.Paths) == 0 {
			return fmt.Errorf("class %q needs at least one author and one path", class.Name)
		}
		for _, p := range class.Paths {
			if !doublestar.ValidatePattern(p) {
				return fmt.Errorf("class %q has an invalid path pattern %q", class.Name, p)
			}
		}
		for _, p := range class.Workspaces {
			if !doublestar.ValidatePattern(p) {
				return fmt.Errorf("class %q has an invalid workspace pattern %q", class.Name, p)
			}
		}
		for _, p := range class.AllowedChanges {
			if why := validAddressPattern(p); why != "" {
				return fmt.Errorf("class %q allowedChanges pattern %q %s", class.Name, p, why)
			}
		}
		for _, f := range class.RequiredFiles {
			if name := strings.TrimSpace(f); name == "" || name == "." || name == ".." || strings.Contains(name, "/") {
				return fmt.Errorf("class %q requiredFiles entry %q must be a file name", class.Name, f)
			}
		}
	}
	return nil
}

// PersonApprover returns the first of approvers whose approval counts as a
// person's for an MR that fell back to Manual Mode: one who is neither an
// automatic approver nor an Auto Mode author. It returns "" when there is none.
func (c *AutoModeConfig) PersonApprover(approvers []string) string {
	for _, u := range approvers {
		if c.Author(u) == nil && !slices.ContainsFunc(c.AutomaticApprovers, func(a string) bool { return strings.EqualFold(a, u) }) {
			return u
		}
	}
	return ""
}

// Author returns the Auto Mode author with username, or nil when the user is not
// on the list.
func (c *AutoModeConfig) Author(username string) *AutoModeAuthor {
	if c == nil {
		return nil
	}
	for _, a := range c.Authors {
		if strings.EqualFold(a.Username, username) {
			return a
		}
	}
	return nil
}

// autoModeDeniedDirs are directories, at any depth, that no Auto Mode merge
// request may change, whatever .tfbuddy.yaml says: they decide what CI runs,
// including the review jobs Auto Mode relies on. `protectedDirs` in
// .tfbuddy.yaml adds more.
var autoModeDeniedDirs = []string{".gitlab"}

// autoModeDeniedFiles are file names, at any depth, that no Auto Mode merge
// request may change: `.gitlab-ci.yml` decides what CI runs, and
// `.tfbuddy.yaml`, which TFBuddy reads from the MR's own branch, maps changed
// files to workspaces and their organizations.
var autoModeDeniedFiles = []string{".gitlab-ci.yml", ProjectConfigFilename}

// AutoModeDeniedPath reports whether file is one that always puts a merge
// request in Manual Mode: under a built-in denied directory or one of
// protectedDirs, or named `.gitlab-ci.yml` or `.tfbuddy.yaml`. It matches
// names case-insensitively, so a checkout on a case-insensitive file system
// cannot turn it into a denied path.
func AutoModeDeniedPath(file string, protectedDirs []string) bool {
	denied := func(part string) bool {
		match := func(d string) bool { return strings.EqualFold(strings.Trim(d, "/"), part) }
		return slices.ContainsFunc(autoModeDeniedDirs, match) || slices.ContainsFunc(protectedDirs, match)
	}
	parts := strings.Split(path.Clean(strings.TrimPrefix(file, "/")), "/")
	for i, part := range parts {
		if denied(part) {
			return true
		}
		if i == len(parts)-1 && slices.ContainsFunc(autoModeDeniedFiles, func(f string) bool { return strings.EqualFold(part, f) }) {
			return true
		}
	}
	return false
}

// ClassFor returns the change class of a merge request by author that changes
// changedFiles in commits and affects workspaces, judged by authors, paths
// and workspaces only: resolveAutoMode also checks a class's allowedChanges
// and requiredFiles. The first class whose authors include author, whose
// paths match every changed file and whose workspaces match every affected
// workspace wins. Anything else, including a commit that does not carry
// author's commit emails, a change to a denied path (see AutoModeDeniedPath)
// and a merge request that affects no workspace, is ClassNone, and then
// reason says why.
func (c *AutoModeConfig) ClassFor(author *AutoModeAuthor, changedFiles []string, commits []vcs.MRCommit, workspaces []string) (class, reason string) {
	candidates, reason := c.classCandidates(author, changedFiles, commits, workspaces)
	if len(candidates) == 0 {
		return ClassNone, reason
	}
	return candidates[0].Name, ""
}

// classCandidates returns, in order, every class that ClassFor would accept,
// or none and why.
func (c *AutoModeConfig) classCandidates(author *AutoModeAuthor, changedFiles []string, commits []vcs.MRCommit, workspaces []string) ([]*AutoModeClass, string) {
	if len(changedFiles) == 0 {
		return nil, "it changes no files"
	}
	if len(workspaces) == 0 {
		return nil, "it affects no workspace"
	}
	if why := author.notMadeBy(commits); why != "" {
		return nil, why
	}
	if i := slices.IndexFunc(changedFiles, func(f string) bool { return AutoModeDeniedPath(f, c.ProtectedDirs) }); i >= 0 {
		return nil, fmt.Sprintf("it changes `%s`, and Auto Mode never applies a change to CI, review or TFBuddy config", changedFiles[i])
	}
	var candidates []*AutoModeClass
	for _, class := range c.Classes {
		if slices.ContainsFunc(class.Authors, func(a string) bool { return strings.EqualFold(a, author.Username) }) &&
			matchAll(class.Paths, changedFiles) && matchAll(class.Workspaces, workspaces) {
			candidates = append(candidates, class)
		}
	}
	if len(candidates) == 0 {
		return nil, fmt.Sprintf("its changed files and affected workspaces fit none of %s's Auto Mode classes", author.Username)
	}
	return candidates, ""
}

// notMadeBy returns why commits are not all a's, or "" when every commit
// carries one of a's commit emails as both its author and its committer. Git
// takes these from whoever makes the commit, so this is evidence rather than
// proof: anyone who can push to the MR's branch can write a commit that claims
// them.
func (a *AutoModeAuthor) notMadeBy(commits []vcs.MRCommit) string {
	if len(commits) == 0 {
		return "it has no commits"
	}
	owns := func(email string) bool {
		return slices.ContainsFunc(a.CommitEmails, func(e string) bool { return strings.EqualFold(e, email) })
	}
	for _, commit := range commits {
		if !owns(commit.AuthorEmail) || !owns(commit.CommitterEmail) {
			return fmt.Sprintf("commit %s was not authored and committed by %s's Auto Mode identity", shortSHA(commit.SHA), a.Username)
		}
	}
	return ""
}

func shortSHA(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

// matchAll reports whether every name matches one of patterns. No patterns
// match nothing, so a class that lists none fails closed.
func matchAll(patterns, names []string) bool {
	for _, name := range names {
		if !slices.ContainsFunc(patterns, func(p string) bool {
			match, err := doublestar.Match(p, name)
			return err == nil && match
		}) {
			return false
		}
	}
	return true
}

// autoModeOn reports whether Auto Mode can decide anything for this trigger:
// it is turned on, the trigger is for GitLab, and runner mode, the only place
// Auto Mode runs, is on and wired in. With any of them off, an Auto Mode
// author's MR takes the normal flow and is not marked as Manual Mode, so
// turning Auto Mode or runner mode back on brings it back.
func (t *TFCTrigger) autoModeOn() bool {
	if !t.appCfg.AutoModeEnabled || !t.appCfg.RunnerEnabled || t.GetVcsProvider() != "gitlab" {
		return false
	}
	_, ok := t.runnerBackend()
	return ok
}

// defaultBranchConfig is the default branch's Auto Mode config, and whether
// the MR targets that branch.
type defaultBranchConfig struct {
	autoMode       *AutoModeConfig
	targetsDefault bool
}

// defaultBranchAutoModeConfig reads the default branch's Auto Mode config
// once for the trigger, whatever the MR's target (see
// loadDefaultBranchAutoModeConfig). An error is not kept: the next call
// reads again.
func (t *TFCTrigger) defaultBranchAutoModeConfig(ctx context.Context, targetBranch string) (*AutoModeConfig, bool, error) {
	if t.defaultConfig == nil {
		autoMode, targetsDefault, err := loadDefaultBranchAutoModeConfig(ctx, t.gl, t.GetProjectNameWithNamespace(), targetBranch, true)
		if err != nil {
			return nil, false, err
		}
		t.defaultConfig = &defaultBranchConfig{autoMode: autoMode, targetsDefault: targetsDefault}
	}
	return t.defaultConfig.autoMode, t.defaultConfig.targetsDefault, nil
}

// autoModeCandidate reports whether resolveAutoMode may decide a class for
// mr: Auto Mode is on, the trigger plans or applies mr's head, mr targets
// the default branch, and its author is listed there. A config that cannot
// be read makes it no candidate: resolveAutoMode reads it again and decides
// nothing while it cannot.
func (t *TFCTrigger) autoModeCandidate(ctx context.Context, mr vcs.DetailedMR) bool {
	if !t.autoModeOn() || (t.GetAction() != PlanAction && t.GetAction() != ApplyAction) {
		return false
	}
	autoMode, targetsDefault, err := t.defaultBranchAutoModeConfig(ctx, mr.GetTargetBranch())
	if err != nil {
		log.Warn().Err(err).Str("project", t.GetProjectNameWithNamespace()).Int("mergeRequestID", t.GetMergeRequestIID()).
			Msg("could not read the Auto Mode config before workspace discovery")
		return false
	}
	return targetsDefault && autoMode.Author(mr.GetAuthor().GetUsername()) != nil &&
		strings.EqualFold(mr.GetHeadSHA(), t.GetCommitSHA())
}

// mrChangesRetries and mrChangesBackOff bound the wait for GitLab to update
// an MR's diff after a push: a few seconds, inside the webhook handler's
// AckWait. After that nothing is decided, and the MR's event is handled
// again later.
const mrChangesRetries = 4

func mrChangesBackOff() *backoff.ExponentialBackOff {
	b := backoff.NewExponentialBackOff()
	b.InitialInterval = 250 * time.Millisecond
	b.MaxInterval = time.Second
	return b
}

// errStaleMRDiff marks a diff GitLab has not updated for the commit yet.
var errStaleMRDiff = errors.New("GitLab has not updated the MR's diff for the commit yet")

// autoModeChanges returns the one snapshot of the MR's diff that decides its
// class: its workspaces, the class path and guarded file checks, and the
// Terraform changes allowedChanges compares. GitLab updates an MR's diff
// shortly after a push and serves the last commit's diff until then, so a
// snapshot is only used when its head is the trigger's commit. It is read
// again while it is not, a few times; after that it returns an error that is
// not permanent, and nothing is decided until the MR's event is handled
// again.
func (t *TFCTrigger) autoModeChanges(ctx context.Context) (*vcs.MRChanges, error) {
	if t.mrChanges != nil {
		return t.mrChanges, nil
	}
	var stale *vcs.MRChanges
	mrc, err := backoff.RetryWithData(func() (*vcs.MRChanges, error) {
		mrc, err := t.gl.GetMergeRequestChanges(ctx, t.GetMergeRequestIID(), t.GetProjectNameWithNamespace())
		if err != nil {
			// The client already retried what it could.
			return nil, backoff.Permanent(fmt.Errorf("could not list the MR's changes: %w", err))
		}
		if !strings.EqualFold(mrc.HeadSHA, t.GetCommitSHA()) {
			stale = mrc
			return nil, errStaleMRDiff
		}
		return mrc, nil
	}, backoff.WithContext(backoff.WithMaxRetries(mrChangesBackOff(), mrChangesRetries), ctx))
	if errors.Is(err, errStaleMRDiff) && stale != nil {
		return nil, fmt.Errorf("the MR's diff is for commit %s, not %s: %w, so nothing was decided", shortSHA(stale.HeadSHA), shortSHA(t.GetCommitSHA()), err)
	}
	if err != nil {
		return nil, err
	}
	t.mrChanges = mrc
	return mrc, nil
}

// resolveAutoMode decides whether mr runs in Auto Mode and, when it does, records its
// change class on the trigger, so that every runner pipeline created for it
// carries the class as TFR_CLASS. affected are the workspaces whose plans
// decide TFR/class; they and triggered, the workspaces this trigger runs,
// must all be in the class, and must all run in runner mode. Lock and unlock
// create no run, so they skip it: `tfc unlock` must keep working when the
// Auto Mode config cannot be read.
func (t *TFCTrigger) resolveAutoMode(ctx context.Context, mr vcs.DetailedMR, triggered, affected []*TFCWorkspace) error {
	if !t.autoModeOn() || (t.GetAction() != PlanAction && t.GetAction() != ApplyAction) {
		return nil
	}
	ctx, span := otel.Tracer(t.tracerName()).Start(ctx, "resolveAutoMode")
	defer span.End()

	// The default branch's config is read whatever the target, so that a
	// fallen-back MR retargeted to another branch still needs a person's
	// approval for `tfc apply`.
	autoMode, targetsDefault, err := t.defaultBranchAutoModeConfig(ctx, mr.GetTargetBranch())
	if err != nil {
		return err
	}
	author := autoMode.Author(mr.GetAuthor().GetUsername())
	if author == nil {
		// The author may have been removed from the config after the MR
		// fell back: its apply still needs a person's approval. A plan is
		// harmless, so a mark that cannot be read blocks only an apply.
		if err := t.readFallbackOfUnlistedAuthor(ctx, autoMode); err != nil {
			if t.GetAction() == ApplyAction {
				return err
			}
			log.Warn().Err(err).Str("project", t.GetProjectNameWithNamespace()).Int("mergeRequestID", t.GetMergeRequestIID()).
				Msg("could not read whether the MR fell back to Manual Mode; planning it without a class")
		}
		return nil
	}
	t.autoModeConfig = autoMode
	// Once an MR has fallen back to Manual Mode it stays there, whatever its
	// target, author list, commits, files and plans look like now.
	manual, reason, err := t.runstream.IsAutoModeManual(t.autoModeRef())
	if err != nil {
		return fmt.Errorf("could not read whether the MR has fallen back to Manual Mode. %w", err)
	}
	if manual {
		t.fellBack = true
		log.Info().Str("project", t.GetProjectNameWithNamespace()).Int("mergeRequestID", t.GetMergeRequestIID()).
			Str("author", author.Username).Str("reason", reason).Msg("merge request has fallen back to Manual Mode")
		// Every commit is planned, so every commit of a fallen-back MR says
		// why it has no class, with a status that does not block the merge.
		if t.GetAction() == PlanAction {
			t.postClassStatus(ctx, vcs.CommitStateSkipped, ManualModeClassDescription(reason))
		}
		return nil
	}
	if !targetsDefault {
		return nil
	}
	// The class is decided from the MR's current files and commits, which
	// describe its head. A trigger for an older commit, such as a delayed
	// push event or comment, must not run that commit with the head's class.
	if head := mr.GetHeadSHA(); !strings.EqualFold(head, t.GetCommitSHA()) {
		return utils.CreatePermanentError(fmt.Errorf("refusing an Auto Mode %s of commit %s: the MR's head is now %s, and the class is decided from the head's changes",
			t.GetAction(), shortSHA(t.GetCommitSHA()), shortSHA(head)))
	}
	// The class is decided from the same checked snapshot of the MR's diff
	// that its workspaces came from, never from a diff nobody checked.
	if !t.workspacesFromChanges {
		return errors.New("refusing to decide the MR's class: its workspaces were not found from a diff checked to be the commit's")
	}
	mrc, err := t.autoModeChanges(ctx)
	if err != nil {
		return err
	}
	files := mrc.Paths()
	commits, err := t.gl.GetMergeRequestCommits(ctx, t.GetMergeRequestIID(), t.GetProjectNameWithNamespace())
	if err != nil {
		return fmt.Errorf("could not list the MR's commits. %w", err)
	}

	var workspaces []string
	var runWorkspaces []*TFCWorkspace
	for _, ws := range slices.Concat(affected, triggered) {
		if !slices.Contains(workspaces, ws.Name) {
			workspaces = append(workspaces, ws.Name)
			runWorkspaces = append(runWorkspaces, ws)
		}
	}
	candidates, reason := autoMode.classCandidates(author, files, commits, workspaces)
	if len(candidates) > 0 {
		why, err := t.autoModeRunnerBlocker(ctx, files, runWorkspaces)
		if err != nil {
			return err
		}
		if why != "" {
			candidates, reason = nil, why
		}
	}
	class := ClassNone
	mergeOnly := false
	content := &classContentCheck{t: t, affected: affected}
	for _, c := range candidates {
		why, err := content.blocker(ctx, c)
		if err != nil {
			return fmt.Errorf("could not check the MR's changes for class %s. %w", c.Name, err)
		}
		if why == "" {
			class, mergeOnly, reason = c.Name, c.MergeOnly, ""
			break
		}
		if reason == "" {
			reason = fmt.Sprintf("it fits the paths of class %s, but %s", c.Name, why)
		}
	}
	if class == ClassNone {
		log.Info().Str("project", t.GetProjectNameWithNamespace()).Int("mergeRequestID", t.GetMergeRequestIID()).
			Str("author", author.Username).Str("reason", reason).Msg("merge request fits no Auto Mode class, falls back to Manual Mode")
		// The mark keeps it there: a later push that makes the MR fit again
		// must not bring Auto Mode back. A plan decided here is already a
		// Manual Mode plan; anything else asks for one, since the commit's
		// plans so far carried TFR_CLASS.
		t.fellBack = true
		return t.fallBackToManualMode(ctx, reason, t.GetAction() != PlanAction)
	}
	t.cfg.AutoMode = true
	t.cfg.AutoModeAuthor = author.Username
	t.cfg.ChangeClass = class
	t.cfg.MergeOnly = mergeOnly
	t.cfg.ClassWorkspaces = make([]string, 0, len(affected))
	for _, ws := range affected {
		t.cfg.ClassWorkspaces = append(t.cfg.ClassWorkspaces, ws.Name)
	}
	slices.Sort(t.cfg.ClassWorkspaces)
	log.Info().Str("project", t.GetProjectNameWithNamespace()).Int("mergeRequestID", t.GetMergeRequestIID()).
		Str("author", author.Username).Str("class", t.cfg.ChangeClass).Msg("merge request runs in Auto Mode")
	return nil
}

// autoModeRunnerBlocker returns why an MR that changes files and runs
// workspaces cannot run in Auto Mode on the runner, or "" when it can. Auto
// Mode runs only in runner mode: its class reaches the class policy as the
// TFR_CLASS pipeline variable, and nothing passes it to Terraform Cloud. So
// every workspace must run in runner mode, and no file may be one that
// decides what a runner pipeline runs (TFBUDDY_RUNNER_GUARDED_PATHS): the
// class check runs in the MR's own pipeline. It returns an error when a
// workspace's backend cannot be read, which decides nothing.
func (t *TFCTrigger) autoModeRunnerBlocker(ctx context.Context, files []string, workspaces []*TFCWorkspace) (string, error) {
	b, ok := t.runnerBackend()
	if !ok {
		return "runner mode is not available, and Auto Mode runs only in runner mode", nil
	}
	if guarded := b.GuardedFiles(files); len(guarded) > 0 {
		return fmt.Sprintf("it changes `%s`, which decides what runner pipelines run, and Auto Mode never applies a change to the runner", guarded[0]), nil
	}
	for _, ws := range workspaces {
		_, runnerMode, err := t.runnerModeFor(ctx, b, ws)
		if err != nil {
			return "", fmt.Errorf("could not decide the MR's mode: %w", err)
		}
		if !runnerMode {
			return fmt.Sprintf("workspace %s does not run in runner mode, and Auto Mode runs only in runner mode", ws.Name), nil
		}
	}
	return "", nil
}

// readFallbackOfUnlistedAuthor marks the trigger as fallen back when the MR,
// whose author autoMode does not list, has fallen back to Manual Mode anyway:
// its author was listed when it fell back.
func (t *TFCTrigger) readFallbackOfUnlistedAuthor(ctx context.Context, autoMode *AutoModeConfig) error {
	manual, reason, err := t.runstream.IsAutoModeManual(t.autoModeRef())
	if err != nil {
		return fmt.Errorf("could not read whether the MR has fallen back to Manual Mode. %w", err)
	}
	if manual {
		t.fellBack = true
		t.autoModeConfig = autoMode
		log.Info().Str("project", t.GetProjectNameWithNamespace()).Int("mergeRequestID", t.GetMergeRequestIID()).
			Str("reason", reason).Msg("merge request fell back to Manual Mode while its author was an Auto Mode author")
		if t.GetAction() == PlanAction {
			t.postClassStatus(ctx, vcs.CommitStateSkipped, ManualModeClassDescription(reason))
		}
	}
	return nil
}

// AutoModeClassForMR returns the change class that a plan or apply of mr in
// project would run with right now, or ClassNone when it would run in Manual
// Mode, and the Auto Mode config it decided with: for a class, the one read
// that decided it, so the class's settings, such as mergeOnly, and the
// required jobs come from the same config. It decides through the same
// code as TriggerTFCEvents, so an approval and the apply it starts reach the
// same answer. The apply decides again, and refuses to run outside Auto Mode,
// so this is a filter, not the gate. d.TFC must be the runner router: Auto
// Mode runs only in runner mode.
func AutoModeClassForMR(ctx context.Context, d AutoModeDeps, project string, mr vcs.DetailedMR) (string, *AutoModeConfig, error) {
	ctx, span := otel.Tracer("GitlabHandler").Start(ctx, "AutoModeClassForMR")
	defer span.End()

	t := &TFCTrigger{appCfg: d.AppCfg, gl: d.GL, tfc: d.TFC, runstream: d.RS, replanner: d.Replanner, cfg: &TFCTriggerOptions{
		Action:                   ApplyAction,
		Branch:                   mr.GetSourceBranch(),
		CommitSHA:                mr.GetHeadSHA(),
		ProjectNameWithNamespace: project,
		MergeRequestIID:          mr.GetInternalID(),
		TriggerSource:            MergeRequestEventTrigger,
		VcsProvider:              "gitlab",
	}}
	if !t.autoModeOn() {
		return ClassNone, nil, nil
	}
	// Most MRs are people's: settle those without reading the MR's files.
	autoMode, err := LoadAutoModeConfig(ctx, d.GL, project, mr.GetTargetBranch())
	if err != nil {
		return ClassNone, nil, err
	}
	if autoMode.Author(mr.GetAuthor().GetUsername()) == nil {
		return ClassNone, autoMode, nil
	}
	triggered, affected, err := t.getTriggeredWorkspacesForRun(ctx, mr)
	if err != nil {
		return ClassNone, autoMode, fmt.Errorf("could not read triggered workspaces. %w", err)
	}
	if len(triggered) == 0 {
		return ClassNone, autoMode, nil
	}
	if err := t.resolveAutoMode(ctx, mr, triggered, affected); err != nil {
		return ClassNone, autoMode, err
	}
	if !t.cfg.AutoMode {
		return ClassNone, autoMode, nil
	}
	return t.cfg.ChangeClass, t.autoModeConfig, nil
}

// requirePersonApproval refuses the apply of an MR that fell back to Manual
// Mode unless one of its current approvals is a person's. Automation such as
// an approval bot may have approved it while it was in Auto Mode, and as
// a code owner of the class files its approval alone can satisfy GitLab.
func (t *TFCTrigger) requirePersonApproval(ctx context.Context) error {
	if t.autoModeConfig == nil {
		// Without the config, an automatic approver cannot be told apart.
		return utils.CreatePermanentError(errors.New("refusing `tfc apply`: this MR fell back from Auto Mode to Manual Mode, and the default branch no longer has an Auto Mode config " +
			"to tell automatic approvers apart from people"))
	}
	approvals, err := t.gl.GetMergeRequestApprovals(ctx, t.GetMergeRequestIID(), t.GetProjectNameWithNamespace())
	if err != nil {
		return fmt.Errorf("could not read the MR's approvals to check for a person's: %w", err)
	}
	if approver := t.autoModeConfig.PersonApprover(approvals.GetApprovers()); approver != "" {
		log.Info().Str("project", t.GetProjectNameWithNamespace()).Int("mergeRequestID", t.GetMergeRequestIID()).
			Str("approver", approver).Msg("a person approved the Manual Mode MR")
		return nil
	}
	return utils.CreatePermanentError(errors.New("refusing `tfc apply`: this MR fell back from Auto Mode to Manual Mode, and none of its approvals is from a person. " +
		"Approvals from automatic approvers and Auto Mode authors do not count; a person must approve it"))
}

// postClassStatus publishes the MR's TFR/class status on this trigger's
// commit.
func (t *TFCTrigger) postClassStatus(ctx context.Context, state vcs.CommitState, description string) {
	postClassStatus(ctx, t.gl, vcs.ClassStatus{
		Project:         t.GetProjectNameWithNamespace(),
		CommitSHA:       t.GetCommitSHA(),
		MergeRequestIID: t.GetMergeRequestIID(),
		State:           state,
		Description:     description,
	})
}
