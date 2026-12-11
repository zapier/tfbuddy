package runner

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

const testSHA = "0123456789abcdef0123456789abcdef01234567"

func validRequest() PipelineRequest {
	return PipelineRequest{
		Project:         "example/terraform",
		Ref:             "runner-migration",
		Action:          ActionPlan,
		Dir:             "services/example/staging/us-east-1",
		Organization:    "zapier",
		Workspace:       exampleWS,
		MergeRequestIID: 42,
		SHA:             testSHA,
	}
}

func TestPipelineVariables(t *testing.T) {
	req := validRequest()
	req.Dir += "/"
	req.SHA = strings.ToUpper(testSHA)
	assert.Equal(t, []Variable{
		{Key: "TFR_ACTION", Value: "plan"},
		{Key: "TFR_DIR", Value: "services/example/staging/us-east-1"},
		{Key: "TFR_WORKSPACE", Value: exampleWS},
		{Key: "TFR_MR_IID", Value: "42"},
		{Key: "TFR_SHA", Value: testSHA},
	}, req.Variables())

	req.Action = ActionApply
	assert.Equal(t, Variable{Key: "TFR_ACTION", Value: "apply"}, req.Variables()[0])
}

func TestPipelineRequestValidate(t *testing.T) {
	assert.NoError(t, validRequest().Validate())

	trailing := validRequest()
	trailing.Dir += "/"
	assert.NoError(t, trailing.Validate())

	bad := map[string]func(r *PipelineRequest){
		"no project":        func(r *PipelineRequest) { r.Project = "" },
		"no branch":         func(r *PipelineRequest) { r.Ref = "" },
		"destroy action":    func(r *PipelineRequest) { r.Action = "destroy" },
		"empty workspace":   func(r *PipelineRequest) { r.Workspace = "" },
		"workspace spaces":  func(r *PipelineRequest) { r.Workspace = "a b" },
		"workspace newline": func(r *PipelineRequest) { r.Workspace = "a\nTFR_ACTION=apply" },
		"no MR":             func(r *PipelineRequest) { r.MergeRequestIID = 0 },
		"short SHA":         func(r *PipelineRequest) { r.SHA = "0123abcd" },
		"empty dir":         func(r *PipelineRequest) { r.Dir = "" },
		"dot dir":           func(r *PipelineRequest) { r.Dir = "." },
		"absolute dir":      func(r *PipelineRequest) { r.Dir = "/services/example" },
		"parent dir":        func(r *PipelineRequest) { r.Dir = "../other-repo" },
		"sneaky dir":        func(r *PipelineRequest) { r.Dir = "services/../../etc" },
		"unclean dir":       func(r *PipelineRequest) { r.Dir = "services//example" },
	}
	for name, mutate := range bad {
		t.Run(name, func(t *testing.T) {
			r := validRequest()
			mutate(&r)
			assert.Error(t, r.Validate())
		})
	}
}

func TestJobName(t *testing.T) {
	assert.Equal(t, "tfr:plan", JobName(ActionPlan))
	assert.Equal(t, "tfr:apply", JobName(ActionApply))
}
