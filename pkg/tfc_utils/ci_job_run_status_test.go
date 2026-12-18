package tfc_utils

import (
	"strings"
	"testing"

	gogitlab "gitlab.com/gitlab-org/api/client-go"

	"github.com/zapier/tfbuddy/pkg/vcs"
)

// The job must only count statuses TFBuddy wrote. A project's own CI jobs are
// also commit statuses on the same SHA, and counting them would make the job
// pass on a commit TFBuddy never saw.
func Test_tfbuddyStatusesIgnoresProjectCI(t *testing.T) {
	in := []*gogitlab.CommitStatus{
		{Name: "lint", Status: "success"},
		{Name: "tfc:status", Status: "running"},
		{Name: vcs.CommitStatusPrefix + "plan/a", Status: "failed"},
	}
	got := tfbuddyStatuses(in)
	if len(got) != 1 || got[0].Name != vcs.CommitStatusPrefix+"plan/a" {
		t.Fatalf("tfbuddyStatuses() = %v, want only the TFBuddy plan status", got)
	}
	if got := tfbuddyStatuses([]*gogitlab.CommitStatus{{Name: "lint", Status: "success"}}); len(got) != 0 {
		t.Fatalf("tfbuddyStatuses() = %v, want none when only project CI statuses exist", got)
	}
}

func Test_tfbuddyStatusesCountsRunnerStatuses(t *testing.T) {
	got := tfbuddyStatuses([]*gogitlab.CommitStatus{
		{Name: "lint", Status: "success"},
		{Name: vcs.RunnerCommitStatusPrefix + "plan/a", Status: "running"},
	})
	if len(got) != 1 || got[0].Name != vcs.RunnerCommitStatusPrefix+"plan/a" {
		t.Fatalf("tfbuddyStatuses() = %v, want the runner plan status", got)
	}
}

// A commit that changes no workspace gets vcs.NoWorkspacesStatusName, and the
// job must count it. Released checkers (v0.8.x counts "TFC/" only, v0.10.x
// "TFC/" and "TFR/") must count it too, so no repository has to update its
// CI image: hence the literal prefix.
func Test_tfbuddyStatusesCountsTheNoWorkspacesStatus(t *testing.T) {
	if !strings.HasPrefix(vcs.NoWorkspacesStatusName, "TFC/") {
		t.Fatalf("%q does not start with TFC/, which released checkers count", vcs.NoWorkspacesStatusName)
	}
	got := tfbuddyStatuses([]*gogitlab.CommitStatus{
		{Name: "lint", Status: "success"},
		{Name: vcs.NoWorkspacesStatusName, Status: "success"},
	})
	if len(got) != 1 || got[0].Name != vcs.NoWorkspacesStatusName {
		t.Fatalf("tfbuddyStatuses() = %v, want the no-workspaces status", got)
	}
}
