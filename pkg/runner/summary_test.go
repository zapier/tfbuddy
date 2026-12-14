package runner

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func planExpectation() Expectation {
	return Expectation{Workspace: exampleWS, Action: ActionPlan, SHA: testSHA}
}

func summaryJSON(t *testing.T, mutate func(m map[string]any)) []byte {
	t.Helper()
	m := map[string]any{
		"workspace": exampleWS,
		"action":    "plan",
		"sha":       testSHA,
		"status":    "planned",
		"add":       2,
		"change":    1,
		"destroy":   1,
		"import":    1,
		"resources": []map[string]any{
			{"address": "aws_s3_bucket.new", "action": "create"},
			{"address": "aws_iam_role.app", "action": "update"},
			{"address": "aws_instance.web", "action": "replace"},
			{"address": "opslevel_tag.owner", "action": "import"},
		},
	}
	if mutate != nil {
		mutate(m)
	}
	b, err := json.Marshal(m)
	require.NoError(t, err)
	return b
}

func TestParseSummaryValid(t *testing.T) {
	s, err := ParseSummary(summaryJSON(t, nil), planExpectation())
	require.NoError(t, err)
	assert.Equal(t, exampleWS, s.Workspace)
	assert.Equal(t, 2, s.Add)
	assert.Len(t, s.Resources, 4)
	assert.True(t, s.HasChanges())

	apply, err := ParseSummary(summaryJSON(t, func(m map[string]any) {
		m["action"] = "apply"
		m["status"] = "applied"
	}), Expectation{Workspace: exampleWS, Action: ActionApply, SHA: testSHA})
	require.NoError(t, err)
	assert.Equal(t, ActionApply, apply.Action)

	noChanges, err := ParseSummary(summaryJSON(t, func(m map[string]any) {
		m["add"], m["change"], m["destroy"], m["import"] = 0, 0, 0, 0
		m["resources"] = []any{}
		m["status"] = "success"
	}), planExpectation())
	require.NoError(t, err)
	assert.False(t, noChanges.HasChanges())
}

func TestParseSummaryResourcesAreOptional(t *testing.T) {
	s, err := ParseSummary(summaryJSON(t, func(m map[string]any) { delete(m, "resources") }), planExpectation())
	require.NoError(t, err)
	assert.False(t, s.ListsResources())
	assert.Equal(t, 2, s.Add, "the counts stand without a list")
	assert.True(t, s.HasChanges())

	listed, err := ParseSummary(summaryJSON(t, nil), planExpectation())
	require.NoError(t, err)
	assert.True(t, listed.ListsResources())

	empty, err := ParseSummary(summaryJSON(t, func(m map[string]any) {
		m["add"], m["change"], m["destroy"], m["import"] = 0, 0, 0, 0
		m["resources"] = []any{}
	}), planExpectation())
	require.NoError(t, err)
	assert.True(t, empty.ListsResources(), "an empty list is a list")
}

func erroredJSON(t *testing.T, mutate func(m map[string]any)) []byte {
	return summaryJSON(t, func(m map[string]any) {
		for _, f := range []string{"add", "change", "destroy", "import", "resources"} {
			delete(m, f)
		}
		m["status"] = StatusErrored
		m["errors"] = []string{"Error: creating S3 bucket"}
		if mutate != nil {
			mutate(m)
		}
	})
}

func TestParseSummaryErrored(t *testing.T) {
	s, err := ParseSummary(erroredJSON(t, nil), planExpectation())
	require.NoError(t, err)
	assert.Equal(t, StatusErrored, s.Status)
	assert.Equal(t, []string{"Error: creating S3 bucket"}, s.Errors)
	assert.False(t, s.HasChanges())

	withCounts, err := ParseSummary(erroredJSON(t, func(m map[string]any) { m["add"] = 1 }), planExpectation())
	require.NoError(t, err, "counts in an errored summary are allowed and not read")
	assert.Equal(t, StatusErrored, withCounts.Status)

	tests := map[string]struct {
		body []byte
		want string
	}{
		"no errors field":         {body: erroredJSON(t, func(m map[string]any) { delete(m, "errors") }), want: "missing field(s) errors"},
		"no errors":               {body: erroredJSON(t, func(m map[string]any) { m["errors"] = []string{} }), want: "needs at least one error"},
		"null errors":             {body: erroredJSON(t, func(m map[string]any) { m["errors"] = nil }), want: "null field(s) errors"},
		"blank error":             {body: erroredJSON(t, func(m map[string]any) { m["errors"] = []string{"x", " "} }), want: "error 1 is empty"},
		"too many errors":         {body: erroredJSON(t, func(m map[string]any) { m["errors"] = slices.Repeat([]string{"x"}, maxSummaryErrors+1) }), want: "more than the 20 allowed"},
		"not strings":             {body: erroredJSON(t, func(m map[string]any) { m["errors"] = []any{map[string]any{"msg": "x"}} }), want: "cannot unmarshal"},
		"other commit":            {body: erroredJSON(t, func(m map[string]any) { m["sha"] = strings.Repeat("f", 40) }), want: "for commit"},
		"other workspace":         {body: erroredJSON(t, func(m map[string]any) { m["workspace"] = "services-example-production-us-east-1" }), want: "for workspace"},
		"errors on success":       {body: summaryJSON(t, func(m map[string]any) { m["errors"] = []string{"x"} }), want: `errors is only allowed with status "errored"`},
		"empty errors on success": {body: summaryJSON(t, func(m map[string]any) { m["errors"] = []string{} }), want: "errors is only allowed"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := ParseSummary(tt.body, planExpectation())
			require.Error(t, err)
			assert.True(t, errors.Is(err, ErrInvalidSummary))
			assert.Contains(t, err.Error(), tt.want)
		})
	}
}

func TestSummaryErrorText(t *testing.T) {
	s := &Summary{Errors: []string{
		"Error: creating S3 bucket\r\n\n  with aws_s3_bucket.this,\n  on main.tf line 3",
		"```\n@all [click](https://example.com) \x1b[31mred\x00",
	}}
	assert.Equal(t, "```text\n"+
		"Error: creating S3 bucket\n\n  with aws_s3_bucket.this,\n  on main.tf line 3\n"+
		"\n'''\n@all [click](https://example.com)  [31mred \n"+
		"```", s.ErrorText(), "backticks can't end the block, control characters are blanked")

	long := &Summary{Errors: []string{strings.Repeat("é", maxErrorRunes+5)}}
	assert.Equal(t, "```text\n"+strings.Repeat("é", maxErrorRunes)+"...\n```", long.ErrorText())

	many := &Summary{Errors: slices.Repeat([]string{"x"}, shownSummaryErrors+3)}
	text := many.ErrorText()
	assert.Equal(t, shownSummaryErrors, strings.Count(text, "x\n"))
	assert.Contains(t, text, "... and 3 more\n```")
}

func TestParseSummaryImportOnlyHasChanges(t *testing.T) {
	s, err := ParseSummary(summaryJSON(t, func(m map[string]any) {
		m["add"], m["change"], m["destroy"], m["import"] = 0, 0, 0, 1
		m["resources"] = []map[string]any{{"address": "aws_s3_bucket.this", "action": "import"}}
	}), planExpectation())
	require.NoError(t, err)
	assert.True(t, s.HasChanges(), "an import-only plan must still be applied")
}

func TestParseSummaryFailsClosed(t *testing.T) {
	tests := map[string]struct {
		body []byte
		want string
	}{
		"not JSON":      {body: []byte("plan: 1 to add"), want: "not a JSON object"},
		"JSON array":    {body: []byte("[]"), want: "not a JSON object"},
		"missing field": {body: summaryJSON(t, func(m map[string]any) { delete(m, "import") }), want: "missing field(s) import"},
		"unknown field": {body: summaryJSON(t, func(m map[string]any) { m["plan_json"] = "{}" }), want: "unknown field(s) plan_json"},
		"wrong type":    {body: summaryJSON(t, func(m map[string]any) { m["add"] = "2" }), want: "cannot unmarshal"},
		"unknown resource key": {body: summaryJSON(t, func(m map[string]any) {
			m["resources"] = []map[string]any{{"address": "a.b", "action": "create", "before": "secret"}}
		}), want: "unknown field"},
		"other workspace":       {body: summaryJSON(t, func(m map[string]any) { m["workspace"] = "services-example-production-us-east-1" }), want: "for workspace"},
		"other action":          {body: summaryJSON(t, func(m map[string]any) { m["action"] = "apply"; m["status"] = "applied" }), want: "for action"},
		"other commit":          {body: summaryJSON(t, func(m map[string]any) { m["sha"] = strings.Repeat("f", 40) }), want: "for commit"},
		"short commit":          {body: summaryJSON(t, func(m map[string]any) { m["sha"] = testSHA[:8] }), want: "for commit"},
		"failed status":         {body: summaryJSON(t, func(m map[string]any) { m["status"] = "failed" }), want: "status \"failed\""},
		"apply status on plan":  {body: summaryJSON(t, func(m map[string]any) { m["status"] = "applied" }), want: "status \"applied\""},
		"negative count":        {body: summaryJSON(t, func(m map[string]any) { m["destroy"] = -1 }), want: "negative count"},
		"unknown action":        {body: summaryJSON(t, func(m map[string]any) { m["resources"] = []map[string]any{{"address": "a.b", "action": "forget"}} }), want: "action \"forget\""},
		"empty address":         {body: summaryJSON(t, func(m map[string]any) { m["resources"] = []map[string]any{{"address": " ", "action": "create"}} }), want: "no address"},
		"changes not listed":    {body: summaryJSON(t, func(m map[string]any) { m["resources"] = []any{} }), want: "disagree"},
		"listed without counts": {body: summaryJSON(t, func(m map[string]any) { m["add"], m["change"], m["destroy"], m["import"] = 0, 0, 0, 0 }), want: "disagree"},
		"too large":             {body: append(summaryJSON(t, nil), []byte(strings.Repeat(" ", MaxSummaryBytes))...), want: "more than"},
		"null count":            {body: summaryJSON(t, func(m map[string]any) { m["destroy"] = nil }), want: "null field(s) destroy"},
		"all null": {body: summaryJSON(t, func(m map[string]any) {
			m["add"], m["change"], m["destroy"], m["import"], m["resources"] = nil, nil, nil, nil, nil
		}), want: "null field(s) add, change, destroy, import, resources"},
		"null workspace":       {body: summaryJSON(t, func(m map[string]any) { m["workspace"] = nil }), want: "null field(s) workspace"},
		"count above the list": {body: summaryJSON(t, func(m map[string]any) { m["add"] = 3 }), want: "disagree"},
		"replace counted once": {body: summaryJSON(t, func(m map[string]any) { m["destroy"] = 0 }), want: "disagree"},
		"imports above the list": {body: summaryJSON(t, func(m map[string]any) {
			m["add"], m["change"], m["destroy"], m["import"] = 1, 0, 0, 2
			m["resources"] = []map[string]any{{"address": "aws_s3_bucket.this", "action": "import"}}
		}), want: "disagree"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := ParseSummary(tt.body, planExpectation())
			require.Error(t, err)
			assert.True(t, errors.Is(err, ErrInvalidSummary))
			assert.Contains(t, err.Error(), tt.want)
		})
	}
}

func TestSummaryTemplateData(t *testing.T) {
	s, err := ParseSummary(summaryJSON(t, func(m map[string]any) {
		m["destroy"] = 2
		m["resources"] = []map[string]any{
			{"address": "aws_s3_bucket.new", "action": "create"},
			{"address": "aws_iam_role.app", "action": "update"},
			{"address": "aws_instance.web", "action": "replace"},
			{"address": "aws_sqs_queue.old", "action": "delete"},
			{"address": "opslevel_tag.owner", "action": "import"},
		}
	}), planExpectation())
	require.NoError(t, err)

	data := s.TemplateData("https://gitlab.com/p/-/pipelines/1", "GitLab CI pipeline")
	assert.Equal(t, []string{"aws_s3_bucket.new"}, data.Additions)
	assert.Equal(t, []string{"aws_sqs_queue.old"}, data.Destructions)
	assert.Equal(t, []string{"opslevel_tag.owner"}, data.Imports)
	assert.Contains(t, data.Changes, "aws_iam_role.app")
	assert.Contains(t, data.Replacements, "aws_instance.web")
	assert.Equal(t, 1, data.AdditionCount)
	assert.Equal(t, 1, data.ChangeCount)
	assert.Equal(t, 1, data.ReplacementCount)
	assert.Equal(t, 1, data.DestructionCount)
	assert.Equal(t, 1, data.ImportCount)
	assert.Equal(t, "GitLab CI pipeline", data.OutputLinkText)
}
