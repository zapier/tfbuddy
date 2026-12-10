package runner

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/zapier/tfbuddy/internal/config"
	"github.com/zapier/tfbuddy/pkg/vcs"
)

// DefaultPipelineTimeout is how long TFBuddy waits for a runner pipeline to
// finish when TFBUDDY_RUNNER_PIPELINE_TIMEOUT is not a positive duration.
const DefaultPipelineTimeout = 60 * time.Minute

// Settings is runner mode's configuration.
type Settings struct {
	// Enabled is TFBUDDY_RUNNER_ENABLED. When false nothing in this package
	// is wired in and TFBuddy behaves exactly as without it.
	Enabled bool
	// Workspaces are the workspaces runner mode may take over, as lowercase
	// organization/name. An entry without an organization gets the default
	// Terraform Cloud organization, as in TFBUDDY_WORKSPACE_ALLOW_LIST.
	Workspaces []string
	// PipelineTimeout is how long a runner pipeline may take, from its
	// creation, before TFBuddy reports the run as errored.
	PipelineTimeout time.Duration
}

// NewSettings reads runner mode's settings from the TFBuddy configuration.
func NewSettings(cfg config.Config) Settings {
	s := Settings{
		Enabled:         cfg.RunnerEnabled,
		PipelineTimeout: cfg.RunnerPipelineTimeout,
	}
	if s.PipelineTimeout <= 0 {
		s.PipelineTimeout = DefaultPipelineTimeout
	}
	for _, w := range cfg.RunnerWorkspaces {
		ws := strings.ToLower(strings.TrimSpace(w))
		if ws == "" {
			continue
		}
		if !strings.Contains(ws, "/") {
			ws = strings.ToLower(cfg.DefaultTFCOrganization) + "/" + ws
		}
		s.Workspaces = append(s.Workspaces, ws)
	}
	return s
}

// IsRunnerWorkspace reports whether runner mode is on and may take over the
// workspace. Whether it does depends on the root's backend (see Mode).
func (s Settings) IsRunnerWorkspace(org, name string) bool {
	if !s.Enabled {
		return false
	}
	full := strings.ToLower(org + "/" + name)
	for _, ws := range s.Workspaces {
		if ws == full {
			return true
		}
	}
	return false
}

// RunIDPrefix starts every runner run ID. Terraform Cloud run IDs start with
// "run-", so the two never collide.
const RunIDPrefix = "tfr-"

// NewRunID returns the run ID for a pipeline. It holds the project and
// pipeline IDs, which is all GetRun needs to find the pipeline again, and it
// is safe as a NATS subject token and KV key.
func NewRunID(projectID, pipelineID int) string {
	return fmt.Sprintf("%s%d-%d", RunIDPrefix, projectID, pipelineID)
}

// IsRunID reports whether id is a runner run ID.
func IsRunID(id string) bool {
	return strings.HasPrefix(id, RunIDPrefix)
}

// ParseRunID returns the project and pipeline IDs a runner run ID holds.
func ParseRunID(id string) (projectID, pipelineID int, err error) {
	rest, ok := strings.CutPrefix(id, RunIDPrefix)
	if !ok {
		return 0, 0, fmt.Errorf("%q is not a runner run ID", id)
	}
	p, q, ok := strings.Cut(rest, "-")
	if !ok {
		return 0, 0, fmt.Errorf("%q is not a runner run ID", id)
	}
	projectID, err = strconv.Atoi(p)
	if err != nil || projectID <= 0 {
		return 0, 0, fmt.Errorf("%q is not a runner run ID", id)
	}
	pipelineID, err = strconv.Atoi(q)
	if err != nil || pipelineID <= 0 {
		return 0, 0, fmt.Errorf("%q is not a runner run ID", id)
	}
	return projectID, pipelineID, nil
}

// StatusPrefix prefixes the commit statuses of runner runs, so that a runner
// plan can never be mistaken for a Terraform Cloud one (TFC/...).
const StatusPrefix = vcs.RunnerCommitStatusPrefix

// PipelineWebURL returns the browser URL of the pipeline a run ID names.
// baseURL is the GitLab web root, for example https://gitlab.com.
func PipelineWebURL(baseURL, project, runID string) string {
	_, pipelineID, err := ParseRunID(runID)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%s/%s/-/pipelines/%d", strings.TrimSuffix(baseURL, "/"), project, pipelineID)
}
