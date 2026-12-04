package config

import (
	"reflect"
	"testing"
	"time"

	"github.com/spf13/pflag"
	"github.com/spf13/viper"
)

func resetViperForTest(t *testing.T) {
	t.Helper()
	viper.Reset()
	Init()
	fs := pflag.NewFlagSet("config-test", pflag.ContinueOnError)
	if err := RegisterFlags(fs); err != nil {
		t.Fatalf("RegisterFlags() error = %v", err)
	}
}

func TestStringListParsesCommaSeparatedEnv(t *testing.T) {
	t.Setenv("TFBUDDY_WORKSPACE_ALLOW_LIST", " org-a/ws-a,ws-b,, org-c/ws-c ")
	resetViperForTest(t)

	got := C.WorkspaceAllowList
	want := []string{"org-a/ws-a", "ws-b", "org-c/ws-c"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("C.WorkspaceAllowList = %v, want %v", got, want)
	}
}

func TestStringListReturnsNilForEmptyValues(t *testing.T) {
	t.Setenv("TFBUDDY_WORKSPACE_DENY_LIST", " , , ")
	resetViperForTest(t)

	if got := C.WorkspaceDenyList; got != nil {
		t.Fatalf("C.WorkspaceDenyList = %v, want nil", got)
	}
}

func TestAutoMergeDefaultsToTrue(t *testing.T) {
	resetViperForTest(t)

	if !C.AllowAutoMerge {
		t.Fatal("C.AllowAutoMerge = false, want true")
	}
}

func TestDeleteOldCommentsDefaultsToFalse(t *testing.T) {
	resetViperForTest(t)

	if C.DeleteOldComments {
		t.Fatal("C.DeleteOldComments = true, want false")
	}
}

func TestDeleteOldCommentsCanBeEnabledFromEnv(t *testing.T) {
	t.Setenv("TFBUDDY_DELETE_OLD_COMMENTS", "true")
	resetViperForTest(t)

	if !C.DeleteOldComments {
		t.Fatal("C.DeleteOldComments = false, want true")
	}
}

func TestBlockApplyOnDraftDefaultsToFalse(t *testing.T) {
	resetViperForTest(t)

	if C.BlockApplyOnDraft {
		t.Fatal("C.BlockApplyOnDraft = true, want false")
	}
}

func TestBlockApplyOnDraftCanBeEnabledFromEnv(t *testing.T) {
	t.Setenv("TFBUDDY_BLOCK_APPLY_ON_DRAFT", "true")
	resetViperForTest(t)

	if !C.BlockApplyOnDraft {
		t.Fatal("C.BlockApplyOnDraft = false, want true")
	}
}

func TestSentinelSoftFailDefaultsToFalse(t *testing.T) {
	resetViperForTest(t)

	if C.FailCIOnSentinelSoftFail {
		t.Fatal("C.FailCIOnSentinelSoftFail = true, want false")
	}
}

func TestDevModeDefaultsToFalse(t *testing.T) {
	resetViperForTest(t)

	if C.DevMode {
		t.Fatal("C.DevMode = true, want false")
	}
}

func TestJetStreamDedupWindowDefaultsTo30Minutes(t *testing.T) {
	resetViperForTest(t)

	if got, want := C.JetStreamDedupWindow, 30*time.Minute; got != want {
		t.Fatalf("C.JetStreamDedupWindow = %s, want %s", got, want)
	}
}

func TestJetStreamDedupWindowCanBeSetFromEnv(t *testing.T) {
	t.Setenv("TFBUDDY_JETSTREAM_DEDUP_WINDOW", "5m")
	resetViperForTest(t)

	if got, want := C.JetStreamDedupWindow, 5*time.Minute; got != want {
		t.Fatalf("C.JetStreamDedupWindow = %s, want %s", got, want)
	}
}

func TestCostEstimateMinDeltaDefaultsTo10(t *testing.T) {
	resetViperForTest(t)

	if got, want := C.CostEstimateMinDelta, 10; got != want {
		t.Fatalf("C.CostEstimateMinDelta = %d, want %d", got, want)
	}
}

func TestCostEstimateMinDeltaCanBeTurnedOffFromEnv(t *testing.T) {
	t.Setenv("TFBUDDY_COST_ESTIMATE_MIN_DELTA", "0")
	resetViperForTest(t)

	if got := C.CostEstimateMinDelta; got != 0 {
		t.Fatalf("C.CostEstimateMinDelta = %d, want 0", got)
	}
}

func TestStringAccessorsReadConfiguredValues(t *testing.T) {
	t.Setenv("TFBUDDY_LOG_LEVEL", "debug")
	t.Setenv("TFBUDDY_NATS_SERVICE_URL", "nats://example:4222")
	t.Setenv("TFBUDDY_DEFAULT_TFC_ORGANIZATION", "zapier")
	resetViperForTest(t)

	if got := C.LogLevel; got != "debug" {
		t.Fatalf("C.LogLevel = %q, want %q", got, "debug")
	}
	if got := C.NATSServiceURL; got != "nats://example:4222" {
		t.Fatalf("C.NATSServiceURL = %q, want %q", got, "nats://example:4222")
	}
	if got := C.DefaultTFCOrganization; got != "zapier" {
		t.Fatalf("C.DefaultTFCOrganization = %q, want %q", got, "zapier")
	}
}

func TestRegisterFlagsBindsParsedValuesIntoConfigStruct(t *testing.T) {
	viper.Reset()
	Init()

	fs := pflag.NewFlagSet("config-test", pflag.ContinueOnError)
	if err := RegisterFlags(fs); err != nil {
		t.Fatalf("RegisterFlags() error = %v", err)
	}
	if err := fs.Parse([]string{
		"--log-level=trace",
		"--delete-old-comments=true",
		"--workspace-allow-list=org-a/ws-a,org-b/ws-b",
	}); err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	Reload()

	if got := C.LogLevel; got != "trace" {
		t.Fatalf("C.LogLevel = %q, want %q", got, "trace")
	}
	if !C.DeleteOldComments {
		t.Fatal("C.DeleteOldComments = false, want true")
	}
	wantAllowList := []string{"org-a/ws-a", "org-b/ws-b"}
	if !reflect.DeepEqual(C.WorkspaceAllowList, wantAllowList) {
		t.Fatalf("C.WorkspaceAllowList = %v, want %v", C.WorkspaceAllowList, wantAllowList)
	}
}

func TestRunRepoAllowListDefaultsToEmpty(t *testing.T) {
	resetViperForTest(t)

	if got := C.RunRepoAllowList; len(got) != 0 {
		t.Fatalf("C.RunRepoAllowList = %v, want empty", got)
	}
}

func TestRunRepoAllowListParsesCommaSeparatedEnv(t *testing.T) {
	t.Setenv("TFBUDDY_RUN_REPO_ALLOW_LIST", " group/infra, group/platform ,,owner/repo ")
	resetViperForTest(t)

	got := C.RunRepoAllowList
	want := []string{"group/infra", "group/platform", "owner/repo"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("C.RunRepoAllowList = %v, want %v", got, want)
	}
}

func TestRepoNotAllowedMessageDefaultsToBuiltIn(t *testing.T) {
	resetViperForTest(t)

	if C.RepoNotAllowedMessage != DefaultRepoNotAllowedMessage {
		t.Fatalf("C.RepoNotAllowedMessage = %q, want the built-in default", C.RepoNotAllowedMessage)
	}
}

func TestRepoNotAllowedMessageKeepsMultilineMarkdownFromEnv(t *testing.T) {
	msg := "TFBuddy won't run {repo}.\n\n- See the [guide](https://example.com/guide), for help."
	t.Setenv("TFBUDDY_REPO_NOT_ALLOWED_MESSAGE", msg+"\n")
	resetViperForTest(t)

	if C.RepoNotAllowedMessage != msg {
		t.Fatalf("C.RepoNotAllowedMessage = %q, want %q", C.RepoNotAllowedMessage, msg)
	}
}

func TestAutoModeDefaultsToFalse(t *testing.T) {
	resetViperForTest(t)

	if C.AutoModeEnabled {
		t.Fatal("C.AutoModeEnabled = true, want false")
	}
}

func TestAutoModeCanBeEnabledFromEnv(t *testing.T) {
	t.Setenv("TFBUDDY_AUTO_MODE_ENABLED", "true")
	resetViperForTest(t)

	if !C.AutoModeEnabled {
		t.Fatal("C.AutoModeEnabled = false, want true")
	}
}
