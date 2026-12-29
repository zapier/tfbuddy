package runner

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zapier/tfbuddy/internal/config"
)

// The code owner rules GitLab reports for a merge request that changes the
// tfr files, when CODEOWNERS starts with a catch-all "*" line and then names
// other owners for the CI paths.
func tfrRules(approved ...string) []ApprovalRule {
	rules := []ApprovalRule{
		{Name: "All Members", ApprovalsRequired: 1},
		{Name: "/.gitlab/", Section: "codeowners", CodeOwner: true, ApprovalsRequired: 1},
		{Name: "/ci/", Section: "codeowners", CodeOwner: true, ApprovalsRequired: 1},
		{Name: "*", Section: "codeowners", CodeOwner: true, ApprovalsRequired: 1},
		{Name: "/scripts/tfr/", Section: "codeowners", CodeOwner: true, ApprovalsRequired: 1},
		{Name: "/.gitlab-ci.yml", Section: "codeowners", CodeOwner: true, ApprovalsRequired: 1},
	}
	for i := range rules {
		for _, a := range approved {
			if rules[i].Name == a {
				rules[i].Approved, rules[i].ApprovedBy = true, 1
			}
		}
	}
	return rules
}

func checkFiles(gl *fakeGitLab) error {
	return newTestClient(gl, ActionPlan).CheckRunnerFiles(context.Background(), "example/terraform", 42, testSHA)
}

func TestCheckRunnerFilesWithoutRunnerFiles(t *testing.T) {
	gl := &fakeGitLab{mrFiles: []string{"services/example/staging/us-east-1/main.tf", "scripts/other.py"}}
	require.NoError(t, checkFiles(gl))
	assert.Equal(t, []string{"GetMergeRequest", "GetDefaultBranch", "ListMergeRequestFiles", "GetBranchCommit main", "GetMergeRequest"}, gl.calls,
		"no approval rules are read when no runner file changed")
}

func TestCheckRunnerFilesRefusesUntilCodeOwnersApprove(t *testing.T) {
	gl := &fakeGitLab{
		mrFiles: []string{"services/example/staging/us-east-1/main.tf", ".gitlab/tfr.yml", "scripts/tfr/policy-sources"},
		rules:   tfrRules("/.gitlab/"),
	}
	err := checkFiles(gl)
	require.ErrorIs(t, err, ErrRefused)
	var ferr *RunnerFilesError
	require.ErrorAs(t, err, &ferr)
	assert.Equal(t, []string{".gitlab/tfr.yml", "scripts/tfr/policy-sources"}, ferr.Files)
	assert.Equal(t, []string{"/scripts/tfr/"}, ferr.Unapproved, "the catch-all * is not asked for next to the narrower rule")
	assert.Empty(t, ferr.Uncovered)
	assert.Contains(t, err.Error(), "(.gitlab/tfr.yml, scripts/tfr/policy-sources)")
	assert.Contains(t, err.Error(), "At 01234567 these code owner rules are not approved: /scripts/tfr/")
	assert.Contains(t, err.Error(), "comment `tfc plan`")

	gl = &fakeGitLab{
		mrFiles: []string{"services/example/staging/us-east-1/main.tf", ".gitlab/tfr.yml", "scripts/tfr/policy-sources"},
		rules:   tfrRules("/.gitlab/", "/scripts/tfr/"),
	}
	require.NoError(t, checkFiles(gl), "runs once the code owners approved")
}

func TestCheckRunnerFilesNeedsAnApprovalEvenWhenOptional(t *testing.T) {
	gl := &fakeGitLab{
		mrFiles: []string{".gitlab-ci.yml"},
		rules:   []ApprovalRule{{Name: "/.gitlab-ci.yml", Section: "codeowners", CodeOwner: true, ApprovalsRequired: 0, Approved: true}},
	}
	require.ErrorAs(t, checkFiles(gl), new(*RunnerFilesError), "an optional rule nobody approved does not count")

	gl.rules[0].ApprovedBy = 1
	require.NoError(t, checkFiles(gl))
}

func TestCheckRunnerFilesRefusesFilesWithoutCodeOwners(t *testing.T) {
	gl := &fakeGitLab{
		mrFiles: []string{"cells/staging/us-east-1.tfvars"},
		rules:   []ApprovalRule{{Name: "/ci/", Section: "codeowners", CodeOwner: true, Approved: true, ApprovedBy: 1}},
	}
	err := checkFiles(gl)
	var ferr *RunnerFilesError
	require.ErrorAs(t, err, &ferr)
	assert.Equal(t, []string{"cells/staging/us-east-1.tfvars"}, ferr.Uncovered)
	assert.Contains(t, err.Error(), "CODEOWNERS on the target branch must name owners")
}

func TestCheckRunnerFilesCatchAllAloneMustApprove(t *testing.T) {
	gl := &fakeGitLab{
		mrFiles: []string{"ci/tfr-env.sh"},
		rules:   []ApprovalRule{{Name: "*", Section: "codeowners", CodeOwner: true, ApprovalsRequired: 1}},
	}
	var ferr *RunnerFilesError
	require.ErrorAs(t, checkFiles(gl), &ferr)
	assert.Equal(t, []string{"*"}, ferr.Unapproved)
}

func TestCheckRunnerFilesEverySectionCounts(t *testing.T) {
	gl := &fakeGitLab{
		mrFiles: []string{"scripts/tfr/run.py"},
		rules: []ApprovalRule{
			{Name: "/scripts/tfr/", Section: "codeowners", CodeOwner: true, ApprovalsRequired: 1, Approved: true, ApprovedBy: 1},
			{Name: "*", Section: "Security", CodeOwner: true, ApprovalsRequired: 1},
		},
	}
	var ferr *RunnerFilesError
	require.ErrorAs(t, checkFiles(gl), &ferr)
	assert.Equal(t, []string{"[Security] *"}, ferr.Unapproved, "a catch-all in another section still applies")
}

func TestCheckRunnerFilesHeadMoved(t *testing.T) {
	gl := &fakeGitLab{mrs: []MergeRequest{{State: "opened", SHA: otherSHA, ProjectID: 123, SourceProjectID: 123}}}
	err := checkFiles(gl)
	require.ErrorAs(t, err, new(*HeadMovedError))
	assert.Equal(t, []string{"GetMergeRequest"}, gl.calls)

	gl = &fakeGitLab{
		mrFiles: []string{"services/example/staging/us-east-1/main.tf"},
		mrs: []MergeRequest{
			{State: "opened", SHA: testSHA, ProjectID: 123, SourceProjectID: 123, TargetBranch: "main"},
			{State: "opened", SHA: otherSHA, ProjectID: 123, SourceProjectID: 123, TargetBranch: "main"},
		},
	}
	require.ErrorAs(t, checkFiles(gl), new(*HeadMovedError), "files read while the head moved belong to another commit")
}

func TestCheckRunnerFilesFailsClosed(t *testing.T) {
	gl := &fakeGitLab{mrs: []MergeRequest{{State: "opened", SHA: testSHA, ProjectID: 123, SourceProjectID: 123, TargetBranch: "main", Overflow: true}}}
	err := checkFiles(gl)
	require.ErrorIs(t, err, ErrRefused)
	assert.ErrorContains(t, err, "more files than GitLab lists")

	gl = &fakeGitLab{mrFiles: []string{"main.tf"}, defaultErr: errors.New("502")}
	err = checkFiles(gl)
	require.ErrorContains(t, err, "could not read the default branch of example/terraform: 502")
	assert.NotErrorIs(t, err, ErrRefused)
	assert.NotContains(t, gl.calls, "ListMergeRequestFiles", "nothing more is read without the default branch")

	gl = &fakeGitLab{mrFilesErr: errors.New("502")}
	require.ErrorContains(t, checkFiles(gl), "could not list the files of merge request !42")

	gl = &fakeGitLab{mrFiles: []string{"ci/registry.py"}, rulesErr: errors.New("502")}
	require.ErrorContains(t, checkFiles(gl), "could not read the approval rules of merge request !42")

	gl = &fakeGitLab{mrs: []MergeRequest{{State: "opened", SHA: testSHA, ProjectID: 123, SourceProjectID: 7}}}
	require.ErrorContains(t, checkFiles(gl), "comes from a fork")
}

func checkFilesIn(gl *fakeGitLab, project string, guardedRepos ...string) error {
	c := newTestClient(gl, ActionPlan)
	c.settings.GuardedRepos = guardedRepos
	return c.CheckRunnerFiles(context.Background(), project, 42, testSHA)
}

func TestCheckRunnerFilesGuardedRepo(t *testing.T) {
	plain := []string{"services/example/staging/us-east-1/main.tf"}

	gl := &fakeGitLab{mrFiles: plain, notApproved: true}
	err := checkFilesIn(gl, "example/terraform", "example/terraform")
	require.ErrorIs(t, err, ErrRefused)
	require.ErrorIs(t, err, ErrNotApproved)
	assert.EqualError(t, err, "merge request !42 is not approved at 01234567, and runner plans in example/terraform wait for its approval")
	assert.Equal(t, []string{"GetMergeRequest", "GetDefaultBranch", "ListMergeRequestFiles", "GetBranchCommit main", "MergeRequestApproved", "GetMergeRequest"}, gl.calls,
		"the target is checked first, and the approval is read before the head is read again")

	gl = &fakeGitLab{mrFiles: plain}
	require.NoError(t, checkFilesIn(gl, "Example/Terraform", "example/terraform"), "runs once approved; paths compare without case")

	gl = &fakeGitLab{mrFiles: plain, notApproved: true}
	require.NoError(t, checkFilesIn(gl, "example/other", "example/terraform"), "other repositories plan before approval")
	assert.NotContains(t, gl.calls, "MergeRequestApproved")

	gl = &fakeGitLab{mrFiles: plain, notApproved: true}
	require.NoError(t, checkFiles(gl), "nothing changes when no repository is listed")
	assert.NotContains(t, gl.calls, "MergeRequestApproved")
}

func TestCheckRunnerFilesGuardedRepoStillNeedsCodeOwners(t *testing.T) {
	gl := &fakeGitLab{mrFiles: []string{".gitlab/tfr.yml"}, rules: tfrRules()}
	require.ErrorAs(t, checkFilesIn(gl, "example/terraform", "example/terraform"), new(*RunnerFilesError),
		"an approved merge request that changes runner files still waits for their code owners")
}

func TestCheckRunnerFilesGuardedRepoHeadMovedAndReadFailure(t *testing.T) {
	gl := &fakeGitLab{
		mrFiles:     []string{"services/example/staging/us-east-1/main.tf"},
		notApproved: true,
		mrs: []MergeRequest{
			{State: "opened", SHA: testSHA, ProjectID: 123, SourceProjectID: 123, TargetBranch: "main"},
			{State: "opened", SHA: otherSHA, ProjectID: 123, SourceProjectID: 123, TargetBranch: "main"},
		},
	}
	require.ErrorAs(t, checkFilesIn(gl, "example/terraform", "example/terraform"), new(*HeadMovedError),
		"an approval read while the head moved belongs to another commit")

	gl = &fakeGitLab{mrFiles: []string{"main.tf"}, approvedErr: errors.New("502 Bad Gateway")}
	err := checkFilesIn(gl, "example/terraform", "example/terraform")
	require.ErrorContains(t, err, "could not read the approvals of merge request !42: 502 Bad Gateway")
	assert.NotErrorIs(t, err, ErrRefused)
}

func TestCheckRunnerFilesTargetBranch(t *testing.T) {
	mr := func(target string) MergeRequest {
		return MergeRequest{State: "opened", SHA: testSHA, ProjectID: 123, SourceProjectID: 123, TargetBranch: target}
	}
	plain := []string{"services/example/staging/us-east-1/main.tf"}
	tests := []struct {
		name          string
		project       string
		defaultBranch string
		noDefault     bool
		mrs           []MergeRequest
		wantErr       string
	}{
		{name: "guarded: approved into the default branch", project: "example/terraform", mrs: []MergeRequest{mr("main")}},
		{name: "guarded: approved into a default branch with another name", project: "example/terraform", defaultBranch: "trunk", mrs: []MergeRequest{mr("trunk")}},
		{name: "guarded: approved into another branch", project: "example/terraform", mrs: []MergeRequest{mr("release")},
			wantErr: "merge request !42 targets branch release, not the default branch main"},
		{name: "guarded: retargeted after the approval was read", project: "example/terraform", mrs: []MergeRequest{mr("main"), mr("release")},
			wantErr: "merge request !42 targets branch release, not the default branch main"},
		{name: "guarded: no default branch", project: "example/terraform", noDefault: true, mrs: []MergeRequest{mr("main")},
			wantErr: "example/terraform has no default branch"},
		{name: "unguarded: into the default branch", project: "example/other", mrs: []MergeRequest{mr("main")}},
		{name: "unguarded: into a default branch with another name", project: "example/other", defaultBranch: "trunk", mrs: []MergeRequest{mr("trunk")}},
		{name: "unguarded: into another branch", project: "example/other", mrs: []MergeRequest{mr("feature")},
			wantErr: "merge request !42 targets branch feature, not the default branch main"},
		{name: "unguarded: into main where trunk is the default branch", project: "example/other", defaultBranch: "trunk", mrs: []MergeRequest{mr("main")},
			wantErr: "merge request !42 targets branch main, not the default branch trunk"},
		{name: "unguarded: retargeted away while the files were read", project: "example/other", mrs: []MergeRequest{mr("main"), mr("feature")},
			wantErr: "merge request !42 targets branch feature, not the default branch main"},
		{name: "unguarded: retargeted to the default branch while the files were read", project: "example/other", mrs: []MergeRequest{mr("feature"), mr("main")},
			wantErr: "merge request !42 targets branch feature, not the default branch main"},
		{name: "unguarded: no default branch", project: "example/other", noDefault: true, mrs: []MergeRequest{mr("main")},
			wantErr: "example/other has no default branch"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gl := &fakeGitLab{mrFiles: plain, defaultBranch: tt.defaultBranch, noDefault: tt.noDefault, mrs: tt.mrs}
			err := checkFilesIn(gl, tt.project, "example/terraform")
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, ErrRefused)
			assert.EqualError(t, err, tt.wantErr)
		})
	}

	// Refused before the files or the approval are read, in every project,
	// and the refusal says whether plans there also wait for approval.
	for _, tt := range []struct {
		project       string
		needsApproval bool
	}{{"example/terraform", true}, {"example/other", false}} {
		gl := &fakeGitLab{mrFiles: plain, mrs: []MergeRequest{mr("release")}}
		err := checkFilesIn(gl, tt.project, "example/terraform")
		var target *TargetBranchError
		require.ErrorAs(t, err, &target, tt.project)
		assert.Equal(t, TargetBranchError{IID: 42, Target: "release", Default: "main", PlanNeedsApproval: tt.needsApproval}, *target, tt.project)
		assert.Equal(t, []string{"GetMergeRequest", "GetDefaultBranch"}, gl.calls, tt.project)
	}

	// Into the default branch, an unguarded project reads no approval.
	gl := &fakeGitLab{mrFiles: plain, notApproved: true}
	require.NoError(t, checkFilesIn(gl, "example/other", "example/terraform"))
	assert.Equal(t, []string{"GetMergeRequest", "GetDefaultBranch", "ListMergeRequestFiles", "GetBranchCommit main", "GetMergeRequest"}, gl.calls)
}

// A merge request into a branch that already changes the runner files shows
// none in its own diff, so it would run them unreviewed: refused whatever its
// diff says or who approved it. The check is the same for plans and applies.
func TestCheckRunnerFilesRefusesStackedMergeRequests(t *testing.T) {
	stacked := []MergeRequest{{State: "opened", SHA: testSHA, ProjectID: 123, SourceProjectID: 123, TargetBranch: "change-ci"}}
	for _, files := range [][]string{
		{"services/example/staging/us-east-1/main.tf"},
		{".gitlab-ci.yml"},
	} {
		gl := &fakeGitLab{mrFiles: files, mrs: stacked, rules: tfrRules("/.gitlab-ci.yml")}
		err := checkFiles(gl)
		require.ErrorIs(t, err, ErrRefused, files)
		require.ErrorAs(t, err, new(*TargetBranchError), files)
		assert.NotContains(t, gl.calls, "ListMergeRequestFiles", files)
	}
}

// syncClient checks a merge request in the guarded repository
// example/terraform, waiting up to wait for GitLab to sync its approvals.
// Its sleeps only advance its clock, and are recorded in gl.calls.
func syncClient(gl *fakeGitLab, wait time.Duration) *Client {
	c := newTestClient(gl, ActionPlan)
	c.settings.GuardedRepos = []string{"example/terraform"}
	c.settings.ApprovalSyncWait = wait
	clock := now
	c.now = func() time.Time { return clock }
	c.sleep = func(_ context.Context, d time.Duration) error {
		gl.calls = append(gl.calls, "sleep "+d.String())
		clock = clock.Add(d)
		return nil
	}
	return c
}

func checkSync(c *Client, project string) error {
	return c.CheckRunnerFiles(context.Background(), project, 42, testSHA)
}

// mrsWithStatus are open merge requests into main at sha, with the given
// detailed merge statuses, one per read.
func mrsWithStatus(sha string, statuses ...string) []MergeRequest {
	var mrs []MergeRequest
	for _, s := range statuses {
		mrs = append(mrs, MergeRequest{State: "opened", SHA: sha, ProjectID: 123, SourceProjectID: 123, TargetBranch: "main", DetailedMergeStatus: s})
	}
	return mrs
}

func TestCheckRunnerFilesGuardedRepoWaitsForApprovalSync(t *testing.T) {
	plain := []string{"services/example/staging/us-east-1/main.tf"}

	// A push that kept the approvals: GitLab reports "not approved" until
	// its reset worker has run.
	gl := &fakeGitLab{
		mrFiles:   plain,
		mrs:       mrsWithStatus(testSHA, "approvals_syncing", "approvals_syncing", "need_rebase"),
		approvals: []bool{false, false, true},
	}
	require.NoError(t, checkSync(syncClient(gl, 30*time.Second), "example/terraform"), "plans once GitLab settles the approvals it kept")
	assert.Equal(t, []string{
		"GetMergeRequest", "GetDefaultBranch", "ListMergeRequestFiles", "GetBranchCommit main",
		"MergeRequestApproved", "sleep 1s",
		"GetMergeRequest", "MergeRequestApproved", "sleep 2s",
		"GetMergeRequest", "MergeRequestApproved",
		"GetMergeRequest",
	}, gl.calls, "each approval read follows a read of the head, and the head is read once more after the last one")

	// GitLab's verdict counts as soon as it says approved, whatever the
	// status.
	gl = &fakeGitLab{
		mrFiles:   plain,
		mrs:       mrsWithStatus(testSHA, "unchecked", "checking"),
		approvals: []bool{false, true},
	}
	require.NoError(t, checkSync(syncClient(gl, 30*time.Second), "example/terraform"))
	assert.Equal(t, 1, countCalls(gl.calls, "sleep "))
}

func TestCheckRunnerFilesGuardedRepoRefusesOnceApprovalsSettle(t *testing.T) {
	// A push that changed the diff: GitLab drops the approvals once its
	// worker has run.
	gl := &fakeGitLab{
		mrFiles:     []string{"main.tf"},
		mrs:         mrsWithStatus(testSHA, "approvals_syncing", "approvals_syncing", "not_approved"),
		notApproved: true,
	}
	err := checkSync(syncClient(gl, 30*time.Second), "example/terraform")
	require.ErrorIs(t, err, ErrRefused)
	require.ErrorIs(t, err, ErrNotApproved)
	assert.NotErrorAs(t, err, new(*ApprovalSyncError), "GitLab settled, so its verdict stands")
	assert.EqualError(t, err, "merge request !42 is not approved at 01234567, and runner plans in example/terraform wait for its approval")
	assert.Equal(t, 3, countCalls(gl.calls, "MergeRequestApproved"))
	assert.Equal(t, []string{"sleep 1s", "sleep 2s"}, callsWithPrefix(gl.calls, "sleep "))

	// A settled status before the first approval read means no wait.
	for _, status := range []string{"not_approved", "need_rebase", "draft_status", ""} {
		gl = &fakeGitLab{mrFiles: []string{"main.tf"}, mrs: mrsWithStatus(testSHA, status), notApproved: true}
		err = checkSync(syncClient(gl, 30*time.Second), "example/terraform")
		require.ErrorIs(t, err, ErrNotApproved, status)
		assert.NotErrorAs(t, err, new(*ApprovalSyncError), status)
		assert.Equal(t, []string{"GetMergeRequest", "GetDefaultBranch", "ListMergeRequestFiles", "GetBranchCommit main", "MergeRequestApproved", "GetMergeRequest"}, gl.calls, status)
	}
}

func TestCheckRunnerFilesGuardedRepoStopsWaitingForApprovalSync(t *testing.T) {
	gl := &fakeGitLab{
		mrFiles:     []string{"main.tf"},
		mrs:         mrsWithStatus(testSHA, "approvals_syncing"),
		notApproved: true,
	}
	err := checkSync(syncClient(gl, 30*time.Second), "example/terraform")
	require.ErrorIs(t, err, ErrRefused)
	require.ErrorIs(t, err, ErrNotApproved, "still a refusal for not being approved")
	var serr *ApprovalSyncError
	require.ErrorAs(t, err, &serr)
	assert.Equal(t, "approvals_syncing", serr.Status)
	assert.Equal(t, 30*time.Second, serr.Waited)
	assert.EqualError(t, err, "merge request !42 is not approved at 01234567, and runner plans in example/terraform wait for its approval. "+
		"GitLab was still syncing approvals after a push (`approvals_syncing`) when TFBuddy stopped waiting after 30s")
	assert.Equal(t, []string{"sleep 1s", "sleep 2s", "sleep 4s", "sleep 5s", "sleep 5s", "sleep 5s", "sleep 5s", "sleep 3s"},
		callsWithPrefix(gl.calls, "sleep "), "backoff up to 5s, never past the wait")
	assert.Equal(t, 9, countCalls(gl.calls, "MergeRequestApproved"), "read once more at the end of the wait")
	assert.Equal(t, "GetMergeRequest", gl.calls[len(gl.calls)-1])

	// With no wait, the refusal still says GitLab was syncing.
	gl = &fakeGitLab{mrFiles: []string{"main.tf"}, mrs: mrsWithStatus(testSHA, "checking"), notApproved: true}
	err = checkSync(syncClient(gl, 0), "example/terraform")
	require.ErrorAs(t, err, &serr)
	assert.EqualError(t, err, "merge request !42 is not approved at 01234567, and runner plans in example/terraform wait for its approval. "+
		"GitLab was still syncing approvals after a push (`checking`)")
	assert.Empty(t, callsWithPrefix(gl.calls, "sleep "))
}

func TestCheckRunnerFilesGuardedRepoHeadMovesDuringApprovalSync(t *testing.T) {
	// Another push during the wait: the new head is planned on its own
	// push, as when the head moves without a wait.
	gl := &fakeGitLab{
		mrFiles:     []string{"main.tf"},
		mrs:         append(mrsWithStatus(testSHA, "approvals_syncing", "approvals_syncing"), mrsWithStatus(otherSHA, "approvals_syncing")...),
		approvals:   []bool{false, false, true},
		notApproved: true,
	}
	err := checkSync(syncClient(gl, 30*time.Second), "example/terraform")
	var moved *HeadMovedError
	require.ErrorAs(t, err, &moved)
	assert.Equal(t, otherSHA, moved.Head)
	assert.NotErrorIs(t, err, ErrNotApproved)
	assert.Equal(t, 2, countCalls(gl.calls, "MergeRequestApproved"), "no approval is read for the moved head")
	assert.Equal(t, "GetMergeRequest", gl.calls[len(gl.calls)-1])

	// GitLab says approved, but the head moved after the approval read.
	gl = &fakeGitLab{
		mrFiles:   []string{"main.tf"},
		mrs:       append(mrsWithStatus(testSHA, "approvals_syncing", "need_rebase"), mrsWithStatus(otherSHA, "approvals_syncing")...),
		approvals: []bool{false, true},
	}
	require.ErrorAs(t, checkSync(syncClient(gl, 30*time.Second), "example/terraform"), &moved,
		"an approval read while the head moved belongs to another commit")

	// Retargeted during the wait.
	retargeted := mrsWithStatus(testSHA, "approvals_syncing", "approvals_syncing")
	retargeted[1].TargetBranch = "release"
	gl = &fakeGitLab{mrFiles: []string{"main.tf"}, mrs: retargeted, notApproved: true}
	require.ErrorAs(t, checkSync(syncClient(gl, 30*time.Second), "example/terraform"), new(*TargetBranchError))
	assert.Equal(t, []string{"sleep 1s"}, callsWithPrefix(gl.calls, "sleep "), "stops waiting at once")
	assert.Equal(t, 1, countCalls(gl.calls, "MergeRequestApproved"))
}

func TestCheckRunnerFilesGuardedRepoApprovalSyncFailures(t *testing.T) {
	gl := &fakeGitLab{mrFiles: []string{"main.tf"}, mrs: mrsWithStatus(testSHA, "approvals_syncing"), notApproved: true}
	c := syncClient(gl, 30*time.Second)
	c.sleep = func(context.Context, time.Duration) error { return context.Canceled }
	err := checkSync(c, "example/terraform")
	require.ErrorIs(t, err, context.Canceled)
	assert.NotErrorIs(t, err, ErrRefused, "a stopped wait is not a refusal")

	gl = &fakeGitLab{mrFiles: []string{"main.tf"}, mrs: mrsWithStatus(testSHA, "approvals_syncing"), notApproved: true}
	c = syncClient(gl, 30*time.Second)
	sleep := c.sleep
	c.sleep = func(ctx context.Context, d time.Duration) error {
		gl.approvedErr = errors.New("502 Bad Gateway")
		return sleep(ctx, d)
	}
	err = checkSync(c, "example/terraform")
	require.ErrorContains(t, err, "could not read the approvals of merge request !42: 502 Bad Gateway")
	assert.NotErrorIs(t, err, ErrRefused)
}

func TestCheckRunnerFilesApprovalSyncOnlyInGuardedRepos(t *testing.T) {
	// Other repositories plan before approval, so nothing waits.
	gl := &fakeGitLab{mrFiles: []string{"main.tf"}, mrs: mrsWithStatus(testSHA, "approvals_syncing"), notApproved: true}
	require.NoError(t, checkSync(syncClient(gl, 30*time.Second), "example/other"))
	assert.Equal(t, []string{"GetMergeRequest", "GetDefaultBranch", "ListMergeRequestFiles", "GetBranchCommit main", "GetMergeRequest"}, gl.calls)
}

func TestCheckRunnerFilesGuardedRepoReadsCodeOwnerRulesAfterApprovalSync(t *testing.T) {
	ciRules := func(approved bool) []ApprovalRule {
		r := ApprovalRule{Name: "/.gitlab-ci.yml", Section: "codeowners", CodeOwner: true, ApprovalsRequired: 1}
		if approved {
			r.Approved, r.ApprovedBy = true, 1
		}
		return []ApprovalRule{r}
	}
	ci := []string{".gitlab-ci.yml"}
	syncing := func() []MergeRequest {
		return mrsWithStatus(testSHA, "approvals_syncing", "approvals_syncing", "mergeable")
	}

	// The push removed the code owner's approval while the merge request
	// stayed approved: the rules count as GitLab reports them once it has
	// settled the approvals.
	gl := &fakeGitLab{mrFiles: ci, mrs: syncing(), approvals: []bool{false, false, true}}
	gl.rulesFn = func() []ApprovalRule { return ciRules(gl.approvalReads < 3) }
	var ferr *RunnerFilesError
	require.ErrorAs(t, checkSync(syncClient(gl, 30*time.Second), "example/terraform"), &ferr)
	assert.Equal(t, []string{"/.gitlab-ci.yml"}, ferr.Unapproved)
	assert.Equal(t, []string{"MergeRequestApproved", "ListApprovalRules", "GetMergeRequest"}, gl.calls[len(gl.calls)-3:],
		"the rules are read after the last approval read and before the last head read")

	// A code owner who approved during the wait counts.
	gl = &fakeGitLab{mrFiles: ci, mrs: syncing(), approvals: []bool{false, false, true}}
	gl.rulesFn = func() []ApprovalRule { return ciRules(gl.approvalReads >= 3) }
	require.NoError(t, checkSync(syncClient(gl, 30*time.Second), "example/terraform"))

	// Not approved: refused without reading the rules.
	gl = &fakeGitLab{mrFiles: ci, mrs: mrsWithStatus(testSHA, "not_approved"), notApproved: true, rules: ciRules(true)}
	require.ErrorIs(t, checkSync(syncClient(gl, 30*time.Second), "example/terraform"), ErrNotApproved)
	assert.NotContains(t, gl.calls, "ListApprovalRules")
}

func TestCheckRunnerFilesGuardedRepoApprovalSyncDeadline(t *testing.T) {
	// A stalled approval read ends the wait at its deadline instead of
	// holding the worker past it.
	gl := &fakeGitLab{mrFiles: []string{"main.tf"}, mrs: mrsWithStatus(testSHA, "approvals_syncing"), notApproved: true, blockApprovalsFrom: 2}
	c := syncClient(gl, 50*time.Millisecond)
	c.approvalReadGrace = 0
	started := time.Now()
	err := checkSync(c, "example/terraform")
	assert.Less(t, time.Since(started), 5*time.Second)
	require.ErrorIs(t, err, ErrRefused)
	var serr *ApprovalSyncError
	require.ErrorAs(t, err, &serr, "an expired deadline while GitLab syncs is still GitLab syncing")
	assert.Equal(t, "approvals_syncing", serr.Status)
	assert.Equal(t, 2, countCalls(gl.calls, "MergeRequestApproved"))
	assert.Equal(t, "GetMergeRequest", gl.calls[len(gl.calls)-1], "the head is still read once more after the wait")

	// GitLab had settled when the read timed out: the failed read is an
	// error, not a claim that GitLab was still syncing.
	gl = &fakeGitLab{mrFiles: []string{"main.tf"}, mrs: mrsWithStatus(testSHA, "approvals_syncing", "not_approved"), notApproved: true, blockApprovalsFrom: 2}
	c = syncClient(gl, 50*time.Millisecond)
	c.approvalReadGrace = 0
	err = checkSync(c, "example/terraform")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.ErrorContains(t, err, "could not read the approvals of merge request !42")
	assert.NotErrorIs(t, err, ErrRefused)

	// The caller's cancellation is still an error, not a refusal.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gl = &fakeGitLab{mrFiles: []string{"main.tf"}, mrs: mrsWithStatus(testSHA, "approvals_syncing"), notApproved: true, blockApprovalsFrom: 2}
	c = syncClient(gl, 30*time.Second)
	sleep := c.sleep
	c.sleep = func(sctx context.Context, d time.Duration) error {
		cancel()
		return sleep(sctx, d)
	}
	err = c.CheckRunnerFiles(ctx, "example/terraform", 42, testSHA)
	require.ErrorIs(t, err, context.Canceled)
	assert.NotErrorIs(t, err, ErrRefused)
}

func TestCheckRunnerFilesGuardedRepoPollsAtTheEndOfTheWait(t *testing.T) {
	// With the real clock and sleeper, the last sleep runs to the end of
	// the wait, and the poll after it still has time to read the head and
	// the approval, each a network round trip.
	gl := &fakeGitLab{
		mrFiles:   []string{"main.tf"},
		mrs:       mrsWithStatus(testSHA, "approvals_syncing", "approvals_syncing", "mergeable"),
		approvals: []bool{false, true},
		latency:   20 * time.Millisecond,
	}
	c := newTestClient(gl, ActionPlan)
	c.settings.GuardedRepos = []string{"example/terraform"}
	c.settings.ApprovalSyncWait = 200 * time.Millisecond
	c.now = time.Now
	c.sleep = sleepContext
	started := time.Now()
	require.NoError(t, checkSync(c, "example/terraform"), "GitLab settled during the wait")
	assert.GreaterOrEqual(t, time.Since(started), 200*time.Millisecond)
	assert.Equal(t, 2, countCalls(gl.calls, "MergeRequestApproved"))
}

func countCalls(calls []string, prefix string) int {
	return len(callsWithPrefix(calls, prefix))
}

func callsWithPrefix(calls []string, prefix string) []string {
	var out []string
	for _, c := range calls {
		if strings.HasPrefix(c, prefix) {
			out = append(out, c)
		}
	}
	return out
}

func TestGuardedPaths(t *testing.T) {
	s := NewSettings(config.Config{RunnerEnabled: true})
	assert.Equal(t, DefaultGuardedPaths, s.GuardedPaths)
	assert.Equal(t, []string{
		".gitlab-ci.yml", ".gitlab/tfr.yml", ".gitlab/tfr/staging.yml", ".gitlab/fixer.yml",
		"scripts/tfr/run.py", "scripts/tfr/policy-sources", "ci/tfr-env.sh", "cells/staging/x.tfvars",
	}, s.Guarded([]string{
		".gitlab-ci.yml", ".gitlab/tfr.yml", ".gitlab/tfr/staging.yml", ".gitlab/fixer.yml",
		"scripts/tfr/run.py", "scripts/tfr/policy-sources", "ci/tfr-env.sh", "cells/staging/x.tfvars",
		"scripts/tfrx/run.py", "services/ci/main.tf", "x.gitlab-ci.yml", ".gitlab-ci.yml.bak", "README.md",
	}))

	s = NewSettings(config.Config{RunnerEnabled: true, RunnerGuardedPaths: []string{" /.gitlab-ci.yml", "", "scripts/*.sh", ".tfbuddy.yaml"}})
	assert.Equal(t, []string{".gitlab-ci.yml", "scripts/*.sh", ".tfbuddy.yaml"}, s.GuardedPaths)
	assert.Equal(t, []string{".gitlab-ci.yml", "scripts/a.sh", ".tfbuddy.yaml"},
		s.Guarded([]string{".gitlab-ci.yml", "scripts/a.sh", "scripts/x/a.sh", ".gitlab/tfr.yml", ".tfbuddy.yaml"}))

	assert.True(t, matchGuarded("[", "anything"), "a malformed pattern guards everything")
}

func TestCodeOwnerMatch(t *testing.T) {
	tests := []struct {
		pattern, file string
		want          bool
	}{
		{"*", "README.md", true},
		{"*", "scripts/tfr/run.py", true},
		{"/.gitlab/", ".gitlab/tfr.yml", true},
		{"/.gitlab/", ".gitlab/tfr/staging.yml", true},
		{"/.gitlab/", "x/.gitlab/tfr.yml", false},
		{"/.gitlab-ci.yml", ".gitlab-ci.yml", true},
		{"/.gitlab-ci.yml", "sub/.gitlab-ci.yml", false},
		{"/scripts/tfr/", "scripts/tfr/run.py", true},
		{"/scripts/tfr/", "scripts/tfrx/run.py", false},
		{"/ci", "ci/tfr-env.sh", true},
		{"README.md", "docs/README.md", true},
		{"ci/", "ci/tfr-env.sh", true},
		{"ci/", "nested/ci/tfr-env.sh", true},
		{"*.sh", "ci/tfr-env.sh", true},
		{"/ci/*.sh", "ci/tfr-env.sh", true},
		{"/ci/*.sh", "ci/sub/tfr-env.sh", false},
		{"/ci/**/*.sh", "ci/sub/tfr-env.sh", true},
		{"/ci/**/*.sh", "ci/tfr-env.sh", true},
		{"services/mcpbackend/", "services/mcpbackend/production/main.tf", true},
		{"workspaces/*/*/tfbuddy.tf", "workspaces/production/global/tfbuddy.tf", true},
		{"/cells/", "ci/tfr-env.sh", false},
		{"", "ci/tfr-env.sh", false},
		{"/[", "ci/tfr-env.sh", false},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, codeOwnerMatch(tt.pattern, tt.file), "%s vs %s", tt.pattern, tt.file)
	}
}

// staleBase is a merge base the default branch has moved past.
const staleBase = "5555555555555555555555555555555555555555"

// The rule GitLab makes for a merge request that changes only a Terraform
// file, when CODEOWNERS starts with a catch-all line.
var catchAllOnly = []ApprovalRule{{Name: "*", Section: "codeowners", CodeOwner: true, ApprovalsRequired: 1, Approved: true, ApprovedBy: 1}}

// A branch cut before the default branch changed its CI configuration runs
// the old configuration, though its own diff changes only a Terraform file.
func TestCheckRunnerFilesRefusesBranchBehindOnRunnerFiles(t *testing.T) {
	gl := &fakeGitLab{
		mrFiles:      []string{"services/example/staging/us-east-1/zz.tf"},
		mergeBase:    staleBase,
		compareFiles: []string{".gitlab/tfr.yml", "scripts/tfr/precheck.py", "services/other/main.tf"},
		rules:        catchAllOnly,
	}
	err := checkFiles(gl)
	require.ErrorIs(t, err, ErrRefused)
	var ferr *RunnerFilesError
	require.ErrorAs(t, err, &ferr)
	assert.Empty(t, ferr.Files, "the diff changes no runner file")
	assert.Equal(t, []string{".gitlab/tfr.yml", "scripts/tfr/precheck.py"}, ferr.Behind)
	assert.Equal(t, []string{".gitlab/tfr.yml", "scripts/tfr/precheck.py"}, ferr.BehindUncovered,
		"the catch-all approved for the Terraform file doesn't stand for the runner files' owners")
	assert.EqualError(t, err, "the branch of this merge request is behind `main` on files that decide what runner pipelines run (.gitlab/tfr.yml, scripts/tfr/precheck.py): "+
		"`main` changed them after the branch's merge base, so a runner pipeline would run their old versions. "+
		"No code owner rule of this merge request covers .gitlab/tfr.yml, scripts/tfr/precheck.py, because its diff doesn't change them. "+
		"Rebase onto `main`, then comment `tfc plan`")
	assert.Equal(t, []string{"GetMergeRequest", "GetDefaultBranch", "ListMergeRequestFiles", "GetBranchCommit main",
		"CompareFiles " + mainSHA + ".." + staleBase, "ListApprovalRules", "GetMergeRequest"}, gl.calls,
		"compared from the default branch's head to the merge base")

	// Rebased: the merge base is the default branch's head, so nothing is
	// compared.
	gl.mergeBase, gl.calls = mainSHA, nil
	require.NoError(t, checkFiles(gl), "up to date with the default branch")
	assert.NotContains(t, strings.Join(gl.calls, " "), "CompareFiles")
}

func narrowRule(name string, approved bool) []ApprovalRule {
	r := ApprovalRule{Name: name, Section: "codeowners", CodeOwner: true, ApprovalsRequired: 1}
	if approved {
		r.Approved, r.ApprovedBy = true, 1
	}
	return append([]ApprovalRule{r}, catchAllOnly...)
}

func TestCheckRunnerFilesBehindDefaultBranch(t *testing.T) {
	narrow := func(approved bool) []ApprovalRule { return narrowRule("/.gitlab/", approved) }
	scriptsRule := func(approved bool) []ApprovalRule { return narrowRule("/scripts/", approved) }
	tests := []struct {
		name    string
		gl      *fakeGitLab
		wantErr string
		// refused is false for an error that is not a refusal.
		refused bool
	}{
		{name: "behind only on other files",
			gl: &fakeGitLab{mrFiles: []string{"main.tf"}, mergeBase: staleBase, compareFiles: []string{"services/other/main.tf", "README.md"}}},
		{name: "behind on a runner file its own code owner rule covers, approved at the head",
			gl: &fakeGitLab{mrFiles: []string{".gitlab/fixer.yml"}, mergeBase: staleBase, compareFiles: []string{".gitlab/tfr.yml"}, rules: narrow(true)}},
		{name: "behind on a runner file its own code owner rule covers, not approved",
			gl:      &fakeGitLab{mrFiles: []string{".gitlab/fixer.yml"}, mergeBase: staleBase, compareFiles: []string{".gitlab/tfr.yml"}, rules: narrow(false)},
			refused: true,
			wantErr: "this merge request changes files that decide what runner pipelines run (.gitlab/fixer.yml), so runner plans and applies wait for their code owners. " +
				"Its branch is behind `main` on files that decide what runner pipelines run (.gitlab/tfr.yml): `main` changed them after the branch's merge base, so a runner pipeline would run their old versions. " +
				"At 01234567 these code owner rules are not approved: /.gitlab/. Rebase onto `main` or get the code owners to approve, then comment `tfc plan`"},
		// A rule GitLab made for a file outside the guarded paths, which
		// also names a runner file the branch is behind on.
		{name: "behind on a runner file a rule made for another file covers, approved at the head",
			gl: &fakeGitLab{mrFiles: []string{"scripts/other.py"}, mergeBase: staleBase, compareFiles: []string{"scripts/tfr/run.py"}, rules: scriptsRule(true)}},
		{name: "behind on a runner file a rule made for another file covers, not approved",
			gl:      &fakeGitLab{mrFiles: []string{"scripts/other.py"}, mergeBase: staleBase, compareFiles: []string{"scripts/tfr/run.py"}, rules: scriptsRule(false)},
			refused: true,
			wantErr: "the branch of this merge request is behind `main` on files that decide what runner pipelines run (scripts/tfr/run.py): `main` changed them after the branch's merge base, so a runner pipeline would run their old versions. " +
				"At 01234567 these code owner rules are not approved: /scripts/. Rebase onto `main` or get the code owners to approve, then comment `tfc plan`"},
		{name: "behind on a runner file it also changes",
			gl:      &fakeGitLab{mrFiles: []string{".gitlab/tfr.yml"}, mergeBase: staleBase, compareFiles: []string{".gitlab/tfr.yml"}, rules: catchAllOnly},
			refused: true,
			wantErr: "this merge request changes files that decide what runner pipelines run (.gitlab/tfr.yml), so runner plans and applies wait for their code owners. " +
				"Its branch is behind `main` on files that decide what runner pipelines run (.gitlab/tfr.yml): `main` changed them after the branch's merge base, so a runner pipeline would run their old versions. " +
				"No code owner rule of this merge request covers .gitlab/tfr.yml, because its diff doesn't change them. Rebase onto `main` and get the code owners to approve, then comment `tfc plan`"},
		{name: "behind on a renamed runner file",
			gl:      &fakeGitLab{mrFiles: []string{"main.tf"}, mergeBase: staleBase, compareFiles: []string{"ci/new.sh", "ci/old.sh"}, rules: catchAllOnly},
			refused: true,
			wantErr: "the branch of this merge request is behind `main` on files that decide what runner pipelines run (ci/new.sh, ci/old.sh): `main` changed them after the branch's merge base, so a runner pipeline would run their old versions. " +
				"No code owner rule of this merge request covers ci/new.sh, ci/old.sh, because its diff doesn't change them. Rebase onto `main`, then comment `tfc plan`"},
		{name: "a default branch with another name",
			gl:      &fakeGitLab{mrFiles: []string{"main.tf"}, defaultBranch: "trunk", mrs: []MergeRequest{{State: "opened", SHA: testSHA, ProjectID: 123, SourceProjectID: 123, TargetBranch: "trunk"}}, mergeBase: staleBase, compareFiles: []string{".gitlab-ci.yml"}},
			refused: true,
			wantErr: "the branch of this merge request is behind `trunk` on files that decide what runner pipelines run (.gitlab-ci.yml): `trunk` changed them after the branch's merge base, so a runner pipeline would run their old versions. " +
				"No code owner rule of this merge request covers .gitlab-ci.yml, because its diff doesn't change them. Rebase onto `trunk`, then comment `tfc plan`"},
		{name: "GitLab compared only part of the files",
			gl:      &fakeGitLab{mrFiles: []string{"main.tf"}, mergeBase: staleBase, compareFiles: []string{"README.md"}, compareIncomplete: true},
			refused: true,
			wantErr: "main changed more files after the merge base of merge request !42 than GitLab compares, so TFBuddy can't tell whether its branch is behind on files that decide what runner pipelines run. Rebase onto `main`, then comment `tfc plan`"},
		{name: "the compare fails",
			gl:      &fakeGitLab{mrFiles: []string{"main.tf"}, mergeBase: staleBase, compareErr: errors.New("502 Bad Gateway")},
			wantErr: "could not compare main with the merge base of merge request !42: 502 Bad Gateway"},
		{name: "the default branch's head can't be read",
			gl:      &fakeGitLab{mrFiles: []string{"main.tf"}, defaultTipErr: errors.New("502 Bad Gateway")},
			wantErr: "could not read branch main: 502 Bad Gateway"},
		{name: "GitLab reports no merge base",
			gl:      &fakeGitLab{mrFiles: []string{"main.tf"}, noMergeBase: true},
			wantErr: "GitLab reported no merge base for merge request !42, so TFBuddy can't tell whether its branch is behind main on runner files"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkFiles(tt.gl)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			assert.EqualError(t, err, tt.wantErr)
			if tt.refused {
				assert.ErrorIs(t, err, ErrRefused)
			} else {
				assert.NotErrorIs(t, err, ErrRefused, "a failed read is an error, not a refusal")
			}
		})
	}
}

func TestCheckRunnerFilesGuardedRepoBehindDefaultBranch(t *testing.T) {
	// An approved merge request in a guarded repository is still refused
	// while it is behind on a runner file no rule of its own covers.
	gl := &fakeGitLab{mrFiles: []string{"main.tf"}, mergeBase: staleBase, compareFiles: []string{"scripts/tfr/run.py"}, rules: catchAllOnly}
	var ferr *RunnerFilesError
	require.ErrorAs(t, checkFilesIn(gl, "example/terraform", "example/terraform"), &ferr)
	assert.Equal(t, []string{"scripts/tfr/run.py"}, ferr.BehindUncovered)

	// Not approved: the approval refusal comes first, as before.
	gl = &fakeGitLab{mrFiles: []string{"main.tf"}, mergeBase: staleBase, compareFiles: []string{"scripts/tfr/run.py"}, notApproved: true}
	require.ErrorIs(t, checkFilesIn(gl, "example/terraform", "example/terraform"), ErrNotApproved)
}
