package runner

import (
	"encoding/json"
	"errors"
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
