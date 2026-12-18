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

// MaxSummaryBytes caps the summary TFBuddy reads.
const MaxSummaryBytes = 1 << 20

// Summary is the tfr-summary.json artifact. It never holds attribute values,
// which can be secret.
type Summary struct {
	Workspace string `json:"workspace"`
	Action    string `json:"action"`
	SHA       string `json:"sha"`
	Status    string `json:"status"`
	Add       int    `json:"add"`
	Change    int    `json:"change"`
	Destroy   int    `json:"destroy"`
	Import    int    `json:"import"`
	// Forget is optional, and missing when the plan forgets nothing. A forget
	// is what a `removed` block with `destroy = false` plans: the apply drops
	// the object from the state and leaves it in place. It is not a destroy.
	Forget int `json:"forget,omitempty"`
	// Resources is optional. Without it the note shows only the counts.
	Resources []SummaryResource `json:"resources,omitempty"`
	// Errors is required when Status is StatusErrored, and refused otherwise.
	Errors []string `json:"errors,omitempty"`

	listed bool
}

// StatusErrored is the status of a summary that reports why a job failed.
const StatusErrored = "errored"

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
	ResourceForget  = "forget"
)

var resourceActions = map[string]bool{
	ResourceCreate:  true,
	ResourceUpdate:  true,
	ResourceDelete:  true,
	ResourceReplace: true,
	ResourceImport:  true,
	ResourceForget:  true,
}

// The statuses of a successful job's summary. A failed job's summary may use
// StatusErrored to say why.
var successStatuses = map[string][]string{
	ActionPlan:  {"planned", "success"},
	ActionApply: {"applied", "success"},
}

// Fields every summary must have, the counts a successful one must have, and
// every field a summary may have.
var (
	baseFields    = []string{"workspace", "action", "sha", "status"}
	countFields   = []string{"add", "change", "destroy", "import"}
	summaryFields = append(append(slices.Clone(baseFields), countFields...), "forget", "resources", "errors")
)

// Limits on the errors an errored summary may list.
const (
	maxSummaryErrors   = 20
	shownSummaryErrors = 10
	maxErrorRunes      = 1000
)

var shaPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

// ErrInvalidSummary wraps every reason a summary is refused.
var ErrInvalidSummary = errors.New("unexpected " + SummaryArtifactPath)

// Expectation is what TFBuddy asked the pipeline to run.
type Expectation struct {
	Workspace string
	Action    string
	SHA       string
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidSummary, fmt.Sprintf(format, args...))
}

// ParseSummary decodes a summary and fails closed on anything unexpected.
func ParseSummary(b []byte, want Expectation) (*Summary, error) {
	if len(b) > MaxSummaryBytes {
		return nil, invalid("it is %d bytes, more than the %d allowed", len(b), MaxSummaryBytes)
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		return nil, invalid("it is not a JSON object: %v", err)
	}
	// The status decides which fields are required, so read it first; a
	// missing or malformed status is reported below.
	var status string
	if raw, ok := fields["status"]; ok {
		_ = json.Unmarshal(raw, &status)
	}
	required := append(slices.Clone(baseFields), countFields...)
	if status == StatusErrored {
		required = append(slices.Clone(baseFields), "errors")
	}

	var missing, null, unknown []string
	for _, f := range required {
		if _, ok := fields[f]; !ok {
			missing = append(missing, f)
		}
	}
	for f, raw := range fields {
		switch {
		case !slices.Contains(summaryFields, f):
			unknown = append(unknown, f)
		case bytes.Equal(bytes.TrimSpace(raw), []byte("null")):
			// Go would decode null into a zero count or an empty list.
			null = append(null, f)
		}
	}
	sort.Strings(null)
	sort.Strings(unknown)
	if len(missing) > 0 {
		return nil, invalid("missing field(s) %s", strings.Join(missing, ", "))
	}
	if len(null) > 0 {
		return nil, invalid("null field(s) %s", strings.Join(null, ", "))
	}
	if len(unknown) > 0 {
		return nil, invalid("unknown field(s) %s", strings.Join(unknown, ", "))
	}

	s := &Summary{}
	_, s.listed = fields["resources"]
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
	// An errored summary only adds why the job failed: its counts and
	// resources, if any, are not read.
	if s.Status == StatusErrored {
		if err := validateErrors(s.Errors); err != nil {
			return nil, err
		}
		return s, nil
	}
	if !slices.Contains(successStatuses[s.Action], s.Status) {
		return nil, invalid("status %q is not one of %s for a %s", s.Status, strings.Join(append(slices.Clone(successStatuses[s.Action]), StatusErrored), ", "), s.Action)
	}
	if _, ok := fields["errors"]; ok {
		return nil, invalid("errors is only allowed with status %q", StatusErrored)
	}
	if s.Add < 0 || s.Change < 0 || s.Destroy < 0 || s.Import < 0 || s.Forget < 0 {
		return nil, invalid("negative count")
	}
	for i, r := range s.Resources {
		if strings.TrimSpace(r.Address) == "" {
			return nil, invalid("resource %d has no address", i)
		}
		if !resourceActions[r.Action] {
			return nil, invalid("resource %s has action %q, which is not one of create, update, delete, replace, import, forget", r.Address, r.Action)
		}
	}
	// Terraform plans nothing else for an object it forgets: not an import,
	// and not a create.
	if err := forgottenOnlyOnce(s.Resources); err != nil {
		return nil, err
	}
	// Counts must match the list as Terraform counts it, so the note shows
	// what the run reports.
	if !s.listed {
		return s, nil
	}
	if add, change, destroy, imp, forget := s.listedCounts(); add != s.Add || change != s.Change || destroy != s.Destroy || imp != s.Import || forget != s.Forget {
		return nil, invalid("counts (%d to import, %d to add, %d to change, %d to destroy, %d to forget) disagree with the %d listed resource(s) (%d to import, %d to add, %d to change, %d to destroy, %d to forget)",
			s.Import, s.Add, s.Change, s.Destroy, s.Forget, len(s.Resources), imp, add, change, destroy, forget)
	}
	return s, nil
}

// forgottenOnlyOnce refuses a list in which a forgotten address is listed
// again, with any action.
func forgottenOnlyOnce(resources []SummaryResource) error {
	listed := map[string]int{}
	for _, r := range resources {
		listed[r.Address]++
	}
	for _, r := range resources {
		if r.Action == ResourceForget && listed[r.Address] > 1 {
			return invalid("resource %s is forgotten and listed again", r.Address)
		}
	}
	return nil
}

func validateErrors(errs []string) error {
	if len(errs) == 0 {
		return invalid("status %q needs at least one error", StatusErrored)
	}
	if len(errs) > maxSummaryErrors {
		return invalid("it lists %d errors, more than the %d allowed", len(errs), maxSummaryErrors)
	}
	for i, e := range errs {
		if strings.TrimSpace(e) == "" {
			return invalid("error %d is empty", i)
		}
	}
	return nil
}

// ListsResources reports whether the summary has a resources list.
func (s *Summary) ListsResources() bool {
	return s.listed
}

// ErrorText renders an errored summary's errors as a Markdown code block.
// Backticks are replaced, so the text can't end the block, and long errors
// are cut.
func (s *Summary) ErrorText() string {
	var b strings.Builder
	b.WriteString("```text\n")
	for i, e := range s.Errors {
		if i == shownSummaryErrors {
			fmt.Fprintf(&b, "... and %d more\n", len(s.Errors)-shownSummaryErrors)
			break
		}
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString(cleanError(e))
		b.WriteString("\n")
	}
	b.WriteString("```")
	return b.String()
}

func cleanError(e string) string {
	e = strings.TrimSpace(strings.ReplaceAll(e, "\r\n", "\n"))
	var b strings.Builder
	n := 0
	for _, r := range e {
		if n == maxErrorRunes {
			b.WriteString("...")
			break
		}
		switch {
		case r == '`':
			r = '\''
		case r == '\n' || r == '\t':
		case r < 0x20 || r == 0x7f:
			r = ' '
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

func (s *Summary) listedCounts() (add, change, destroy, imp, forget int) {
	for _, r := range s.Resources {
		switch r.Action {
		case ResourceCreate:
			add++
		case ResourceUpdate:
			change++
		case ResourceDelete:
			destroy++
		case ResourceReplace:
			add++
			destroy++
		case ResourceImport:
			imp++
		case ResourceForget:
			forget++
		}
	}
	return add, change, destroy, imp, forget
}

// HasChanges reports whether applying would change anything. Unlike in a
// Terraform Cloud plan, imports count, and so do forgets: the apply changes
// the state even though it changes no infrastructure.
func (s *Summary) HasChanges() bool {
	return s.Add+s.Change+s.Destroy+s.Import+s.Forget > 0
}

// TemplateData groups the resources like the Terraform Cloud plan note.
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
		case ResourceForget:
			data.ForgetCount++
			data.Forgets = append(data.Forgets, r.Address)
		}
	}
	return data
}
