package runner

import (
	"context"
	"errors"
	"testing"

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
	assert.Equal(t, []string{"GetMergeRequest", "ListMergeRequestFiles", "GetMergeRequest"}, gl.calls,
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
			{State: "opened", SHA: testSHA, ProjectID: 123, SourceProjectID: 123},
			{State: "opened", SHA: otherSHA, ProjectID: 123, SourceProjectID: 123},
		},
	}
	require.ErrorAs(t, checkFiles(gl), new(*HeadMovedError), "files read while the head moved belong to another commit")
}

func TestCheckRunnerFilesFailsClosed(t *testing.T) {
	gl := &fakeGitLab{mrs: []MergeRequest{{State: "opened", SHA: testSHA, ProjectID: 123, SourceProjectID: 123, Overflow: true}}}
	err := checkFiles(gl)
	require.ErrorIs(t, err, ErrRefused)
	assert.ErrorContains(t, err, "more files than GitLab lists")

	gl = &fakeGitLab{mrFilesErr: errors.New("502")}
	require.ErrorContains(t, checkFiles(gl), "could not list the files of merge request !42")

	gl = &fakeGitLab{mrFiles: []string{"ci/registry.py"}, rulesErr: errors.New("502")}
	require.ErrorContains(t, checkFiles(gl), "could not read the approval rules of merge request !42")

	gl = &fakeGitLab{mrs: []MergeRequest{{State: "opened", SHA: testSHA, ProjectID: 123, SourceProjectID: 7}}}
	require.ErrorContains(t, checkFiles(gl), "comes from a fork")
}

func checkFilesIn(gl *fakeGitLab, project string, approvalRepos ...string) error {
	c := newTestClient(gl, ActionPlan)
	c.settings.PlanApprovalRepos = approvalRepos
	return c.CheckRunnerFiles(context.Background(), project, 42, testSHA)
}

func TestCheckRunnerFilesPlanApproval(t *testing.T) {
	plain := []string{"services/example/staging/us-east-1/main.tf"}

	gl := &fakeGitLab{mrFiles: plain, notApproved: true}
	err := checkFilesIn(gl, "example/terraform", "example/terraform")
	require.ErrorIs(t, err, ErrRefused)
	require.ErrorIs(t, err, ErrNotApproved)
	assert.EqualError(t, err, "merge request !42 is not approved at 01234567, and runner plans in example/terraform wait for its approval")
	assert.Equal(t, []string{"GetMergeRequest", "GetDefaultBranch", "ListMergeRequestFiles", "MergeRequestApproved", "GetMergeRequest"}, gl.calls,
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

func TestCheckRunnerFilesPlanApprovalStillNeedsCodeOwners(t *testing.T) {
	gl := &fakeGitLab{mrFiles: []string{".gitlab/tfr.yml"}, rules: tfrRules()}
	require.ErrorAs(t, checkFilesIn(gl, "example/terraform", "example/terraform"), new(*RunnerFilesError),
		"an approved merge request that changes runner files still waits for their code owners")
}

func TestCheckRunnerFilesPlanApprovalHeadMovedAndReadFailure(t *testing.T) {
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

func TestCheckRunnerFilesPlanApprovalTargetBranch(t *testing.T) {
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
		{name: "approved into the default branch", project: "example/terraform", mrs: []MergeRequest{mr("main")}},
		{name: "approved into a default branch with another name", project: "example/terraform", defaultBranch: "trunk", mrs: []MergeRequest{mr("trunk")}},
		{name: "approved into another branch", project: "example/terraform", mrs: []MergeRequest{mr("release")},
			wantErr: "merge request !42 targets branch release, not the default branch main"},
		{name: "retargeted after the approval was read", project: "example/terraform", mrs: []MergeRequest{mr("main"), mr("release")},
			wantErr: "merge request !42 targets branch release, not the default branch main"},
		{name: "no default branch", project: "example/terraform", noDefault: true, mrs: []MergeRequest{mr("main")},
			wantErr: "example/terraform has no default branch"},
		{name: "unlisted repository plans into any branch", project: "example/other", mrs: []MergeRequest{mr("release")}},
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

	gl := &fakeGitLab{mrFiles: plain, mrs: []MergeRequest{mr("release")}}
	require.ErrorAs(t, checkFilesIn(gl, "example/terraform", "example/terraform"), new(*TargetBranchError))
	assert.Equal(t, []string{"GetMergeRequest", "GetDefaultBranch"}, gl.calls, "refused before files or approvals are read")

	gl = &fakeGitLab{mrFiles: plain, mrs: []MergeRequest{mr("release")}}
	require.NoError(t, checkFilesIn(gl, "example/other", "example/terraform"))
	assert.NotContains(t, gl.calls, "GetDefaultBranch", "other repositories don't read the default branch")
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
