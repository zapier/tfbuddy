package runner

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/zapier/tfbuddy/pkg/terraform_plan"
)

// SummaryArtifactPath is the artifact the tfr:plan and tfr:apply jobs write.
const SummaryArtifactPath = "tfr-summary.json"

// MaxSummaryBytes caps the artifact TFBuddy reads. A summary only lists
// addresses, so anything larger is not one.
const MaxSummaryBytes = 1 << 20

// Summary is the tfr-summary.json artifact (contract section 2). It never
// holds attribute values: those can be secret, so the job keeps them out.
type Summary struct {
	Workspace string            `json:"workspace"`
	Action    string            `json:"action"`
	SHA       string            `json:"sha"`
	Status    string            `json:"status"`
	Add       int               `json:"add"`
	Change    int               `json:"change"`
	Destroy   int               `json:"destroy"`
	Import    int               `json:"import"`
	Resources []SummaryResource `json:"resources"`
}

// SummaryResource is one resource the plan or apply touches.
type SummaryResource struct {
	Address string `json:"address"`
	Action  string `json:"action"`
}

// Resource actions a summary may use.
const (
	ResourceCreate  = "create"
	ResourceUpdate  = "update"
	ResourceDelete  = "delete"
	ResourceReplace = "replace"
	ResourceImport  = "import"
)

var resourceActions = map[string]bool{
	ResourceCreate:  true,
	ResourceUpdate:  true,
	ResourceDelete:  true,
	ResourceReplace: true,
	ResourceImport:  true,
}

// successStatuses are the statuses a summary may report for each action.
// The job fails when Terraform fails, so a summary is only read from a job
// that succeeded; anything else in it means the job and TFBuddy disagree.
var successStatuses = map[string][]string{
	ActionPlan:  {"planned", "success"},
	ActionApply: {"applied", "success"},
}

var summaryFields = []string{"workspace", "action", "sha", "status", "add", "change", "destroy", "import", "resources"}

var shaPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

// ErrInvalidSummary wraps every reason a summary is refused.
var ErrInvalidSummary = errors.New("unexpected " + SummaryArtifactPath)

// Expectation is what TFBuddy asked the pipeline to do. A summary for any
// other workspace, action or commit is refused.
type Expectation struct {
	Workspace string
	Action    string
	SHA       string
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidSummary, fmt.Sprintf(format, args...))
}

// ParseSummary decodes and checks a summary. It fails closed: a missing or
// unknown field, a value of the wrong type, a summary for another workspace,
// action or commit, an unknown status or resource action, or counts that
// disagree with the resource list are all errors.
func ParseSummary(b []byte, want Expectation) (*Summary, error) {
	if len(b) > MaxSummaryBytes {
		return nil, invalid("it is %d bytes, more than the %d allowed", len(b), MaxSummaryBytes)
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		return nil, invalid("it is not a JSON object: %v", err)
	}
	var missing, unknown []string
	for _, f := range summaryFields {
		if _, ok := fields[f]; !ok {
			missing = append(missing, f)
		}
	}
	for f := range fields {
		if !slices.Contains(summaryFields, f) {
			unknown = append(unknown, f)
		}
	}
	sort.Strings(unknown)
	if len(missing) > 0 {
		return nil, invalid("missing field(s) %s", strings.Join(missing, ", "))
	}
	if len(unknown) > 0 {
		return nil, invalid("unknown field(s) %s", strings.Join(unknown, ", "))
	}

	s := &Summary{}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(s); err != nil {
		return nil, invalid("%v", err)
	}

	if s.Workspace != want.Workspace {
		return nil, invalid("it is for workspace %q, not %q", s.Workspace, want.Workspace)
	}
	if s.Action != want.Action {
		return nil, invalid("it is for action %q, not %q", s.Action, want.Action)
	}
	if !shaPattern.MatchString(s.SHA) || !strings.EqualFold(s.SHA, want.SHA) {
		return nil, invalid("it is for commit %q, not %q", s.SHA, want.SHA)
	}
	if !slices.Contains(successStatuses[s.Action], s.Status) {
		return nil, invalid("status %q is not one of %s for a %s", s.Status, strings.Join(successStatuses[s.Action], ", "), s.Action)
	}
	if s.Add < 0 || s.Change < 0 || s.Destroy < 0 || s.Import < 0 {
		return nil, invalid("negative count")
	}
	for i, r := range s.Resources {
		if strings.TrimSpace(r.Address) == "" {
			return nil, invalid("resource %d has no address", i)
		}
		if !resourceActions[r.Action] {
			return nil, invalid("resource %s has action %q, which is not one of create, update, delete, replace, import", r.Address, r.Action)
		}
	}
	// A plan with changes must say what they are: a reviewer would otherwise
	// approve an apply they cannot see. A plan without changes lists nothing.
	if s.HasChanges() != (len(s.Resources) > 0) {
		return nil, invalid("counts (%d to import, %d to add, %d to change, %d to destroy) and %d listed resource(s) disagree",
			s.Import, s.Add, s.Change, s.Destroy, len(s.Resources))
	}
	return s, nil
}

// HasChanges reports whether applying would change anything. Unlike a
// Terraform Cloud plan, imports count: an import-only plan still has to be
// applied before the merge request merges.
func (s *Summary) HasChanges() bool {
	return s.Add+s.Change+s.Destroy+s.Import > 0
}

// TemplateData groups the resources the way the Terraform Cloud plan note
// does, so a runner plan note looks the same.
func (s *Summary) TemplateData(url, linkText string) terraform_plan.PlanTemplateData {
	data := terraform_plan.PlanTemplateData{
		Changes:        map[string][]*terraform_plan.ResourceChange{},
		Replacements:   map[string][]*terraform_plan.ResourceChange{},
		TfcUrl:         url,
		OutputLinkText: linkText,
	}
	for _, r := range s.Resources {
		switch r.Action {
		case ResourceImport:
			data.ImportCount++
			data.Imports = append(data.Imports, r.Address)
		case ResourceCreate:
			data.AdditionCount++
			data.Additions = append(data.Additions, r.Address)
		case ResourceUpdate:
			data.ChangeCount++
			data.Changes[r.Address] = nil
		case ResourceReplace:
			data.ReplacementCount++
			data.Replacements[r.Address] = nil
		case ResourceDelete:
			data.DestructionCount++
			data.Destructions = append(data.Destructions, r.Address)
		}
	}
	return data
}
