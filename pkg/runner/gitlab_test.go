package runner

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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

func TestPipelineVariablesCarryTheRootsTerraformVersion(t *testing.T) {
	req := validRequest()
	req.TerraformVersion = "1.12.2"
	vars := req.Variables()
	assert.Equal(t, Variable{Key: "TFR_TERRAFORM_VERSION", Value: "1.12.2"}, vars[len(vars)-1],
		"the job picks its image from it, and only a root that pins one sends it")

	// No pin: the variable is absent, so the job keeps its own default image.
	assert.Len(t, validRequest().Variables(), 5)
	for _, v := range validRequest().Variables() {
		assert.NotEqual(t, "TFR_TERRAFORM_VERSION", v.Key)
	}
}

func TestPipelineRequestValidateTerraformVersion(t *testing.T) {
	ok := validRequest()
	ok.TerraformVersion = "1.10.0"
	assert.NoError(t, ok.Validate(), "the oldest runner image is accepted")

	for name, version := range map[string]string{
		"a range":      ">= 1.11",
		"two parts":    "1.12",
		"a v prefix":   "v1.12.2",
		"a prerelease": "1.12.2-beta1",
	} {
		req := validRequest()
		req.TerraformVersion = version
		assert.Error(t, req.Validate(), name)
	}
}

func TestPipelineVariablesCarryTheAutoModeClass(t *testing.T) {
	req := validRequest()
	req.AutoMode = true
	req.Class = "tags"
	require.NoError(t, req.Validate())
	assert.Contains(t, req.Variables(), Variable{Key: "TFR_CLASS", Value: "tags"})

	req.Action = ActionApply
	assert.Contains(t, req.Variables(), Variable{Key: "TFR_CLASS", Value: "tags"}, "an Auto Mode apply carries the class too")

	// A Manual Mode pipeline has no TFR_CLASS at all, not an empty one.
	for _, v := range validRequest().Variables() {
		assert.NotEqual(t, "TFR_CLASS", v.Key)
	}
}

func TestPipelineRequestValidateClass(t *testing.T) {
	for name, tt := range map[string]struct {
		autoMode bool
		class    string
	}{
		"an Auto Mode pipeline without a class": {autoMode: true},
		"a class on a Manual Mode pipeline":     {class: "tags"},
		"an upper-case class":                   {autoMode: true, class: "Tags"},
		"a class with a space":                  {autoMode: true, class: "tags safe"},
		"a class with a newline":                {autoMode: true, class: "tags\nTFR_ACTION=apply"},
		"a class starting with a dash":          {autoMode: true, class: "-tags"},
	} {
		t.Run(name, func(t *testing.T) {
			req := validRequest()
			req.AutoMode = tt.autoMode
			req.Class = tt.class
			assert.Error(t, req.Validate())
		})
	}
}
