package runner

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zapier/tfbuddy/internal/config"
	"github.com/zapier/tfbuddy/pkg/vcs"
)

// DefaultPipelineTimeout applies when TFBUDDY_RUNNER_PIPELINE_TIMEOUT is not
// positive.
const DefaultPipelineTimeout = 60 * time.Minute

// Settings is runner mode's configuration.
type Settings struct {
	Enabled bool
	// AllWorkspaces is set when TFBUDDY_RUNNER_WORKSPACES is empty or "*".
	AllWorkspaces bool
	// Workspaces are lowercase org/name entries.
	Workspaces      []string
	PipelineTimeout time.Duration
	// GuardedPaths are files whose change needs code owner approval before
	// runner pipelines run (DefaultGuardedPaths when not set).
	GuardedPaths []string
	// PlanApprovalRepos are lowercase project paths whose runner plans wait
	// for the merge request's approval.
	PlanApprovalRepos []string
}

// NewSettings reads runner mode's settings.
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
		if ws == "*" {
			s.AllWorkspaces = true
			continue
		}
		if !strings.Contains(ws, "/") {
			ws = strings.ToLower(cfg.DefaultTFCOrganization) + "/" + ws
		}
		s.Workspaces = append(s.Workspaces, ws)
	}
	if len(s.Workspaces) == 0 {
		s.AllWorkspaces = true
	}
	for _, p := range cfg.RunnerGuardedPaths {
		if p = strings.TrimPrefix(strings.TrimSpace(p), "/"); p != "" {
			s.GuardedPaths = append(s.GuardedPaths, p)
		}
	}
	if len(s.GuardedPaths) == 0 {
		s.GuardedPaths = DefaultGuardedPaths
	}
	for _, p := range cfg.RunnerPlanApprovalRepos {
		if p = strings.ToLower(strings.TrimSpace(p)); p != "" {
			s.PlanApprovalRepos = append(s.PlanApprovalRepos, p)
		}
	}
	return s
}

// PlanNeedsApproval reports whether runner plans in project wait for the merge
// request's approval.
func (s Settings) PlanNeedsApproval(project string) bool {
	return slices.Contains(s.PlanApprovalRepos, strings.ToLower(strings.TrimSpace(project)))
}

// IsRunnerWorkspace reports whether runner mode may take over the workspace;
// its backend then decides.
func (s Settings) IsRunnerWorkspace(org, name string) bool {
	if !s.Enabled {
		return false
	}
	if s.AllWorkspaces {
		return true
	}
	full := strings.ToLower(org + "/" + name)
	for _, ws := range s.Workspaces {
		if ws == full {
			return true
		}
	}
	return false
}

// RunIDPrefix starts every runner run ID; Terraform Cloud run IDs start with
// "run-".
const RunIDPrefix = "tfr-"

// NewRunID returns the run ID for a pipeline.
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

// StatusPrefix prefixes runner commit statuses.
const StatusPrefix = vcs.RunnerCommitStatusPrefix

// PipelineWebURL returns the browser URL of the pipeline a run ID names.
func PipelineWebURL(baseURL, project, runID string) string {
	_, pipelineID, err := ParseRunID(runID)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%s/%s/-/pipelines/%d", strings.TrimSuffix(baseURL, "/"), project, pipelineID)
}
