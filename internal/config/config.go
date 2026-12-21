package config

import (
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/go-viper/mapstructure/v2"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"
)

const (
	KeyLogLevel                  = "log-level"
	KeyDevMode                   = "dev-mode"
	KeyOTELEnabled               = "otel-enabled"
	KeyOTELCollectorHost         = "otel-collector-host"
	KeyOTELCollectorPort         = "otel-collector-port"
	KeyGitlabHookSecretKey       = "gitlab-hook-secret-key"
	KeyGithubHookSecretKey       = "github-hook-secret-key"
	KeyDefaultTFCOrganization    = "default-tfc-organization"
	KeyWorkspaceAllowList        = "workspace-allow-list"
	KeyWorkspaceDenyList         = "workspace-deny-list"
	KeyAllowAutoMerge            = "allow-auto-merge"
	KeyFailCIOnSentinelSoftFail  = "fail-ci-on-sentinel-soft-fail"
	KeyDeleteOldComments         = "delete-old-comments"
	KeyNATSServiceURL            = "nats-service-url"
	KeyGitlabProjectAllowList    = "gitlab-project-allow-list"
	KeyLegacyProjectAllowList    = "project-allow-list"
	KeyGithubRepoAllowList       = "github-repo-allow-list"
	KeyGithubCloneDepth          = "github-clone-depth"
	KeyGitlabCloneDepth          = "gitlab-clone-depth"
	KeyTFCRateLimitRPS           = "tfc-rate-limit-rps"
	KeyTFCRateLimitBurst         = "tfc-rate-limit-burst"
	KeyJetStreamDedupWindow      = "jetstream-dedup-window"
	KeyRequirePipelineSuccess    = "require-pipeline-success"
	KeyBlockApplyOnDraft         = "block-apply-on-draft"
	KeyStatusTriggerWait         = "status-trigger-wait"
	KeySkipAutoPlanLabels        = "skip-auto-plan-labels"
	KeyCostEstimateMinDelta      = "cost-estimate-min-delta"
	KeyRunRepoAllowList          = "run-repo-allow-list"
	KeyRepoNotAllowedMessage     = "repo-not-allowed-message"
	KeyRunnerEnabled             = "runner-enabled"
	KeyRunnerWorkspaces          = "runner-workspaces"
	KeyRunnerPipelineTimeout     = "runner-pipeline-timeout"
	KeyRunnerApplyGitlabToken    = "runner-apply-gitlab-token"
	KeyRunnerGuardedPaths        = "runner-guarded-paths"
	KeyRunnerGuardedRepos        = "runner-guarded-repos"
	KeyRunnerMinTerraformVersion = "runner-min-terraform-version"
	KeyRunnerApprovalSyncWait    = "runner-approval-sync-wait"
	KeyAutoModeEnabled           = "auto-mode-enabled"
)

type Config struct {
	LogLevel                  string        `mapstructure:"log-level"`
	DevMode                   bool          `mapstructure:"dev-mode"`
	OTELEnabled               bool          `mapstructure:"otel-enabled"`
	OTELCollectorHost         string        `mapstructure:"otel-collector-host"`
	OTELCollectorPort         string        `mapstructure:"otel-collector-port"`
	GitlabHookSecretKey       string        `mapstructure:"gitlab-hook-secret-key"`
	GithubHookSecretKey       string        `mapstructure:"github-hook-secret-key"`
	DefaultTFCOrganization    string        `mapstructure:"default-tfc-organization"`
	WorkspaceAllowList        []string      `mapstructure:"workspace-allow-list"`
	WorkspaceDenyList         []string      `mapstructure:"workspace-deny-list"`
	AllowAutoMerge            bool          `mapstructure:"allow-auto-merge"`
	FailCIOnSentinelSoftFail  bool          `mapstructure:"fail-ci-on-sentinel-soft-fail"`
	DeleteOldComments         bool          `mapstructure:"delete-old-comments"`
	NATSServiceURL            string        `mapstructure:"nats-service-url"`
	GitlabProjectAllowList    []string      `mapstructure:"gitlab-project-allow-list"`
	LegacyProjectAllowList    []string      `mapstructure:"project-allow-list"`
	GithubRepoAllowList       []string      `mapstructure:"github-repo-allow-list"`
	GithubCloneDepth          int           `mapstructure:"github-clone-depth"`
	GitlabCloneDepth          int           `mapstructure:"gitlab-clone-depth"`
	TFCRateLimitRPS           int           `mapstructure:"tfc-rate-limit-rps"`
	TFCRateLimitBurst         int           `mapstructure:"tfc-rate-limit-burst"`
	JetStreamDedupWindow      time.Duration `mapstructure:"jetstream-dedup-window"`
	RequirePipelineSuccess    bool          `mapstructure:"require-pipeline-success"`
	BlockApplyOnDraft         bool          `mapstructure:"block-apply-on-draft"`
	StatusTriggerWait         time.Duration `mapstructure:"status-trigger-wait"`
	SkipAutoPlanLabels        []string      `mapstructure:"skip-auto-plan-labels"`
	CostEstimateMinDelta      int           `mapstructure:"cost-estimate-min-delta"`
	RunRepoAllowList          []string      `mapstructure:"run-repo-allow-list"`
	RepoNotAllowedMessage     string        `mapstructure:"repo-not-allowed-message"`
	RunnerEnabled             bool          `mapstructure:"runner-enabled"`
	RunnerWorkspaces          []string      `mapstructure:"runner-workspaces"`
	RunnerPipelineTimeout     time.Duration `mapstructure:"runner-pipeline-timeout"`
	RunnerApplyGitlabToken    string        `mapstructure:"runner-apply-gitlab-token"`
	RunnerGuardedPaths        []string      `mapstructure:"runner-guarded-paths"`
	RunnerGuardedRepos        []string      `mapstructure:"runner-guarded-repos"`
	RunnerApprovalSyncWait    time.Duration `mapstructure:"runner-approval-sync-wait"`
	RunnerMinTerraformVersion string        `mapstructure:"runner-min-terraform-version"`
	AutoModeEnabled           bool          `mapstructure:"auto-mode-enabled"`
}

// DefaultMinTerraformVersion is the oldest Terraform a runner job selects unless
// TFBUDDY_RUNNER_MIN_TERRAFORM_VERSION raises or lowers it.
const DefaultMinTerraformVersion = "1.10.0"

// RepoNotAllowedRepoPlaceholder is replaced with the repository's path in
// RepoNotAllowedMessage.
const RepoNotAllowedRepoPlaceholder = "{repo}"

// DefaultRepoNotAllowedMessage is the comment TFBuddy posts in a repository
// that is not on the run allow list, unless RepoNotAllowedMessage overrides it.
// It stays on one line so the generated configuration table can show it.
const DefaultRepoNotAllowedMessage = ":no_entry: TFBuddy won't plan or apply " + RepoNotAllowedRepoPlaceholder +
	", because this repository is not on its list of repositories to run Terraform for. " +
	"Ask the team that runs TFBuddy for help."

var C Config

type binding struct {
	key          string
	defaultValue any
	description  string
	shorthand    string
}

var bindings = []binding{
	{key: KeyLogLevel, defaultValue: "info", description: "Set the log output level (info, debug, trace)", shorthand: "v"},
	{key: KeyDevMode, defaultValue: false, description: "Enable developer-friendly console logging output."},
	{key: KeyOTELEnabled, defaultValue: false, description: "Enable OpenTelemetry export for TFBuddy."},
	{key: KeyOTELCollectorHost, defaultValue: "", description: "OpenTelemetry collector host."},
	{key: KeyOTELCollectorPort, defaultValue: "", description: "OpenTelemetry collector port."},
	{key: KeyGitlabHookSecretKey, defaultValue: "", description: "Secret key used to validate incoming GitLab webhooks."},
	{key: KeyGithubHookSecretKey, defaultValue: "", description: "Secret key used to validate incoming GitHub webhooks."},
	{key: KeyDefaultTFCOrganization, defaultValue: "", description: "Default Terraform Cloud organization for workspaces that omit one in .tfbuddy.yaml."},
	{key: KeyWorkspaceAllowList, defaultValue: []string{}, description: "Comma-separated workspace allow list. Entries without an organization use the default Terraform Cloud organization."},
	{key: KeyWorkspaceDenyList, defaultValue: []string{}, description: "Comma-separated workspace deny list. Entries without an organization use the default Terraform Cloud organization."},
	{key: KeyAllowAutoMerge, defaultValue: true, description: "Globally enable or disable TFBuddy-managed auto-merge."},
	{key: KeyFailCIOnSentinelSoftFail, defaultValue: false, description: "Mark CI as failed when Terraform policy checks soft-fail."},
	{key: KeyDeleteOldComments, defaultValue: false, description: "Delete older bot comments for the same workspace and action after posting a newer one."},
	{key: KeyNATSServiceURL, defaultValue: "", description: "NATS connection URL. When empty, TFBuddy falls back to the NATS client default."},
	{key: KeyGitlabProjectAllowList, defaultValue: []string{}, description: "Comma-separated GitLab project allow list prefixes."},
	{key: KeyLegacyProjectAllowList, defaultValue: []string{}, description: "Deprecated comma-separated GitLab project allow list prefixes."},
	{key: KeyGithubRepoAllowList, defaultValue: []string{}, description: "Comma-separated GitHub repository allow list prefixes."},
	{key: KeyGithubCloneDepth, defaultValue: 0, description: "Git clone depth to use for GitHub merge request checkouts. Zero means full history."},
	{key: KeyGitlabCloneDepth, defaultValue: 0, description: "Git clone depth to use for GitLab merge request checkouts. Zero means full history."},
	{key: KeyTFCRateLimitRPS, defaultValue: 30, description: "Client-side rate limit (requests per second) for the Terraform Cloud API. Tuned to match TFC's documented per-token limit and prevent 429s when many workspaces are triggered concurrently."},
	{key: KeyTFCRateLimitBurst, defaultValue: 30, description: "Burst capacity for the TFC API token-bucket rate limiter."},
	// Dedup window for NATS JetStream-backed streams that use Nats-Msg-Id. Applied
	// to RUN_EVENTS (TFC notification publishes, dedup key runID:status). Long
	// enough to cover the slowest plausible same-key re-fire (e.g. TFC firing
	// multiple notification triggers across a long planning phase), short enough
	// that JetStream's interest store stays bounded.
	{key: KeyJetStreamDedupWindow, defaultValue: 30 * time.Minute, description: "Window during which JetStream remembers a Nats-Msg-Id to dedupe republishes. Applied to the RUN_EVENTS stream. Accepts a Go duration string (e.g. 30m, 1h)."},
	{key: KeyRequirePipelineSuccess, defaultValue: false, description: "Refuse `tfc apply` while the merge request pipeline for the commit has a job that has not succeeded. Only takes effect for GitLab projects that also set `only_allow_merge_if_pipeline_succeeds`. TFBuddy's own TFC/* commit statuses are ignored, so a pending apply status does not block itself."},
	{key: KeyBlockApplyOnDraft, defaultValue: false, description: "Refuse `tfc apply` while the merge request is a Draft. A Draft cannot be merged, so an apply on one leaves live infrastructure ahead of the target branch. `tfc plan` is still allowed."},
	{key: KeyStatusTriggerWait, defaultValue: 5 * time.Minute, description: "How long `tfc status` waits for TFBuddy to publish a commit status for the pipeline's commit before failing the job. Accepts a Go duration string (e.g. 5m)."},
	{key: KeySkipAutoPlanLabels, defaultValue: []string{}, description: "Comma-separated GitLab merge request labels (case-insensitive). When a merge request carries any of these labels, TFBuddy skips automatic `tfc plan` triggering from GitLab webhook events (open, reopen, and new commits pushed), but still discovers every affected workspace and posts a pending TFC/plan/<workspace> and TFC/apply/<workspace> commit status for each, without creating a Terraform Cloud run. Does not affect `tfc plan`/`tfc apply` run from an MR comment, and does not block cleanup when the MR is merged or closed."},
	{key: KeyRunRepoAllowList, defaultValue: []string{}, description: "Comma-separated repositories TFBuddy plans and applies: GitLab project paths (`group/project`) or GitHub repository names (`owner/repo`), compared without regard to case. An entry that ends in `/` matches every repository under that group. A merge request in any other repository gets no Terraform Cloud runs and no pending `TFC/*` commit statuses: the workspaces it changes are marked skipped, `tfc` commands on it do nothing, and TFBuddy posts the `TFBUDDY_REPO_NOT_ALLOWED_MESSAGE` comment on it once, on the first `tfc` command or push that changes a workspace. Merging or closing it still releases the workspace locks it holds. When empty, TFBuddy plans and applies every repository it accepts webhooks from."},
	{key: KeyRepoNotAllowedMessage, defaultValue: DefaultRepoNotAllowedMessage, description: "Markdown comment TFBuddy posts once on each merge request in a repository that is not on `TFBUDDY_RUN_REPO_ALLOW_LIST`. `{repo}` is replaced with the repository's path. Use it to say where Terraform should live instead and who can help."},
	{key: KeyCostEstimateMinDelta, defaultValue: 10, description: "Show the Terraform Cloud cost estimate in the plan comment when a plan changes the estimated monthly cost by at least this many US dollars, up or down. 0 turns it off. Needs cost estimation enabled for the Terraform Cloud organization."},
	{key: KeyRunnerEnabled, defaultValue: false, description: "Proof of concept. Plan and apply the workspaces whose root declares `backend \"s3\"` in a GitLab CI pipeline instead of Terraform Cloud. See Runner mode."},
	{key: KeyRunnerWorkspaces, defaultValue: []string{}, description: "Comma-separated workspaces runner mode may take over; empty or `*` means every workspace. Entries without an organization use the default Terraform Cloud organization."},
	{key: KeyRunnerPipelineTimeout, defaultValue: 60 * time.Minute, description: "How long a runner pipeline may take before TFBuddy reports the run as errored. TFBuddy does not cancel it."},
	{key: KeyRunnerApplyGitlabToken, defaultValue: "", description: "GitLab token of a separate identity that runner mode uses only to create the pipelines that run `terraform apply`. Plans, notes and statuses use `GITLAB_TOKEN`. When it is empty or belongs to TFBuddy's own user, every runner apply is refused."},
	{key: KeyRunnerGuardedPaths, defaultValue: []string{}, description: "Comma-separated paths whose change keeps runner mode from planning or applying a merge request until the GitLab code owner rules covering them are approved at its head. `dir/**` is everything under dir. Empty means `.gitlab-ci.yml,.gitlab/**,scripts/tfr/**,ci/**,cells/**`."},
	{key: KeyRunnerGuardedRepos, defaultValue: []string{}, description: "Comma-separated GitLab project paths (`group/project`, compared without regard to case) whose runner plans wait until the merge request targets the default branch and is approved at its head, by GitLab's verdict on all of its approval rules. Runner applies always need both. Merge requests in other repositories plan before they are approved."},
	{key: KeyRunnerMinTerraformVersion, defaultValue: DefaultMinTerraformVersion, description: "Oldest Terraform a runner job may select. A workspace root pinned below it, or with no exact pin, keeps the job's default image. Must be an exact x.y.z."},
	{key: KeyRunnerApprovalSyncWait, defaultValue: 30 * time.Second, description: "How long the approval check of a repository in `TFBUDDY_RUNNER_GUARDED_REPOS` waits for GitLab to finish syncing approvals after a push. For up to about 15 seconds after a push GitLab reports the merge request as not approved (`detailed_merge_status` `approvals_syncing`), even when the push keeps the approvals. While GitLab reports that or another transient state (`checking`, `unchecked`, `preparing`), TFBuddy reads the approval and the head again with backoff, and refuses only once GitLab has settled or this time is up. 0 doesn't wait. At most 2m."},
	{key: KeyAutoModeEnabled, defaultValue: false, description: "Proof of concept, runner mode only. Merge requests whose author is listed under `autoMode` in the default branch's .tfbuddy.yaml run their runner pipelines with their change class in `TFR_CLASS`, and are applied through the runner apply path of `tfc apply` once they are approved at their head, or merged when no plan has changes. Needs `TFBUDDY_RUNNER_ENABLED`. When either is off, those merge requests take Manual Mode, the normal `tfc apply` flow. See Auto Mode."},
}

func init() {
	Init()
}

func Init() {
	viper.SetEnvPrefix("TFBUDDY")
	viper.SetEnvKeyReplacer(strings.NewReplacer("-", "_"))
	viper.AutomaticEnv()

	for _, item := range bindings {
		if item.defaultValue != nil {
			viper.SetDefault(item.key, item.defaultValue)
		}
	}

	Reload()
}

func Load() (Config, error) {
	cfg := Config{}
	err := viper.Unmarshal(&cfg, func(dc *mapstructure.DecoderConfig) {
		dc.DecodeHook = mapstructure.ComposeDecodeHookFunc(
			trimStringHook(),
			trimStringSliceHook(),
			mapstructure.StringToTimeDurationHookFunc(),
			mapstructure.StringToSliceHookFunc(","),
		)
	})
	return cfg, err
}

func Reload() {
	cfg, err := Load()
	if err != nil {
		panic(err)
	}

	C = cfg
}

func RegisterFlags(fs *pflag.FlagSet) error {
	for _, item := range bindings {
		switch def := item.defaultValue.(type) {
		case string:
			if item.shorthand != "" {
				fs.StringP(item.key, item.shorthand, def, item.description)
			} else {
				fs.String(item.key, def, item.description)
			}
		case bool:
			fs.Bool(item.key, def, item.description)
		case int:
			fs.Int(item.key, def, item.description)
		case []string:
			fs.StringSlice(item.key, def, item.description)
		case time.Duration:
			fs.Duration(item.key, def, item.description)
		default:
			continue
		}
		if err := viper.BindPFlag(item.key, fs.Lookup(item.key)); err != nil {
			return err
		}
	}

	return nil
}

func trimAndFilter(items []string) []string {
	result := make([]string, 0, len(items))
	for _, item := range items {
		trimmed := strings.TrimSpace(item)
		if trimmed != "" {
			result = append(result, trimmed)
		}
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

func trimStringHook() mapstructure.DecodeHookFuncType {
	return func(from reflect.Type, to reflect.Type, data any) (any, error) {
		if from.Kind() != reflect.String || to.Kind() != reflect.String {
			return data, nil
		}
		return strings.TrimSpace(data.(string)), nil
	}
}

func trimStringSliceHook() mapstructure.DecodeHookFuncType {
	return func(from reflect.Type, to reflect.Type, data any) (any, error) {
		if to != reflect.TypeOf([]string{}) {
			return data, nil
		}

		switch value := data.(type) {
		case string:
			return trimAndFilter(strings.Split(value, ",")), nil
		case []string:
			return trimAndFilter(value), nil
		case []any:
			items := make([]string, 0, len(value))
			for _, item := range value {
				if str, ok := item.(string); ok {
					items = append(items, str)
				}
			}
			return trimAndFilter(items), nil
		default:
			return data, nil
		}
	}
}

type DocumentationOption struct {
	EnvVars      []string
	Flag         string
	Description  string
	DefaultValue string
}

func DocumentationOptions() []DocumentationOption {
	options := make([]DocumentationOption, 0, len(bindings))
	for _, item := range bindings {
		options = append(options, DocumentationOption{
			EnvVars:      []string{envVarName(item.key)},
			Flag:         flagName(item),
			Description:  item.description,
			DefaultValue: defaultValueString(item.defaultValue),
		})
	}
	return options
}

func envVarName(key string) string {
	return "TFBUDDY_" + strings.ToUpper(strings.ReplaceAll(key, "-", "_"))
}

func flagName(item binding) string {
	flag := "--" + item.key
	if item.shorthand == "" {
		return flag
	}
	return flag + ", -" + item.shorthand
}

func defaultValueString(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case bool:
		if v {
			return "true"
		}
		return "false"
	case int:
		return strconv.Itoa(v)
	case []string:
		if len(v) == 0 {
			return ""
		}
		return strings.Join(v, ",")
	case time.Duration:
		return v.String()
	default:
		return ""
	}
}
