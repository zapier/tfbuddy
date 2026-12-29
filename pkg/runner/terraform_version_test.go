package runner

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/zapier/tfbuddy/internal/config"
)

func TestRequiredVersionPins(t *testing.T) {
	tests := []struct {
		name string
		file string
		body string
		want []pin
	}{
		{"exact", "terraform.tf", "terraform {\n  required_version = \"1.12.2\"\n}\n", []pin{{"1.12.2", true}}},
		{"one-line block", "terraform.tf", "terraform { required_version = \"1.13.3\" }\n", []pin{{"1.13.3", true}}},
		{"range", "terraform.tf", "terraform {\n  required_version = \">= 1.11, < 2.0\"\n}\n", []pin{{">= 1.11, < 2.0", false}}},
		{"pessimistic", "terraform.tf", "terraform {\n  required_version = \"~> 1.12.0\"\n}\n", []pin{{"~> 1.12.0", false}}},
		{"two parts", "terraform.tf", "terraform {\n  required_version = \"1.12\"\n}\n", []pin{{"1.12", false}}},
		{"absent", "terraform.tf", "terraform {\n}\n", nil},
		{"locals decoy", "terraform.tf", "locals {\n  required_version = \"1.14.0\"\n}\n", nil},
		{"heredoc decoy", "terraform.tf", "locals {\n  x = <<EOF\nterraform {\n required_version = \"1.14.0\"\n}\nEOF\n}\n", nil},
		{"comment", "terraform.tf", "// required_version = \"1.14.0\"\nterraform {\n  required_version = \"1.12.2\"\n}\n", []pin{{"1.12.2", true}}},
		{"a brace in a quoted value", "terraform.tf", "terraform {\n  backend \"s3\" {\n    key = \"a/{b}\"\n  }\n  required_version = \"1.12.2\"\n}\n", []pin{{"1.12.2", true}}},
		{"two blocks", "terraform.tf", "terraform {\n  required_version = \"1.11.0\"\n}\nterraform {\n  required_version = \"1.12.2\"\n}\n", []pin{{"1.11.0", true}, {"1.12.2", true}}},
		{"json", "terraform.tf.json", `{"terraform": [{"required_version": "1.13.3"}]}`, []pin{{"1.13.3", true}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pins, err := requiredVersionPins(tt.file, []byte(tt.body))
			require.NoError(t, err)
			assert.Equal(t, tt.want, pins)
		})
	}
}

func TestRequiredVersionPinsRefusesUnparseable(t *testing.T) {
	_, err := requiredVersionPins("bad.tf", []byte("terraform {\n"))
	require.Error(t, err)

	_, err = requiredVersionPins("bad.tf", []byte("terraform {\n required_version = 1\n}\n"))
	require.Error(t, err)
}

func TestTerraformVersionAtLeast(t *testing.T) {
	assert.True(t, TerraformVersionAtLeast("1.10.0", "1.10.0"))
	assert.True(t, TerraformVersionAtLeast("1.12.2", "1.10.0"))
	assert.False(t, TerraformVersionAtLeast("1.9.9", "1.10.0"))
	assert.False(t, TerraformVersionAtLeast("1.10", "1.10.0"))
	assert.False(t, TerraformVersionAtLeast("v1.12.2", "1.10.0"))
}

func versionClient(t *testing.T, gl *fakeGitLab, floor string) *Client {
	t.Helper()
	c := newTestClient(gl, ActionPlan)
	c.settings.MinTerraformVersion = floor
	return c
}

func readVersion(t *testing.T, files map[string][]byte, dir, floor string) string {
	t.Helper()
	root, err := versionClient(t, &fakeGitLab{files: files}, floor).DetectRoot(context.Background(), "p", dir, testSHA)
	require.NoError(t, err)
	return root.TerraformVersion
}

func TestWorkspaceTerraformVersionMergesPrimaryConstraints(t *testing.T) {
	const dir = "services/demo/staging/global-us-east-1"
	base := dir + "/terraform.tf"
	tests := []struct {
		name  string
		files map[string][]byte
		want  string
	}{
		{
			name:  "one exact pin",
			files: map[string][]byte{base: []byte("terraform {\n  backend \"s3\" {\n    bucket = \"b\"\n  }\n  required_version = \"1.12.2\"\n}\n")},
			want:  "1.12.2",
		},
		{
			name: "exact pin and an admitting constraint",
			files: map[string][]byte{
				base:                 []byte("terraform {\n  backend \"s3\" {\n    bucket = \"b\"\n  }\n  required_version = \"1.12.2\"\n}\n"),
				dir + "/versions.tf": []byte("terraform {\n  required_version = \">= 1.10\"\n}\n"),
			},
			want: "1.12.2",
		},
		{
			name: "exact pin and an excluding constraint",
			files: map[string][]byte{
				base:                 []byte("terraform {\n  backend \"s3\" {\n    bucket = \"b\"\n  }\n  required_version = \"1.12.2\"\n}\n"),
				dir + "/versions.tf": []byte("terraform {\n  required_version = \">= 1.13\"\n}\n"),
			},
			want: "",
		},
		{
			name: "two different exact pins",
			files: map[string][]byte{
				base:                 []byte("terraform {\n  backend \"s3\" {\n    bucket = \"b\"\n  }\n  required_version = \"1.12.2\"\n}\n"),
				dir + "/versions.tf": []byte("terraform {\n  required_version = \"1.13.3\"\n}\n"),
			},
			want: "",
		},
		{
			name: "a json primary pin",
			files: map[string][]byte{
				dir + "/terraform.tf.json": []byte(`{"terraform": [{"backend": {"s3": {"bucket": "b"}}, "required_version": "1.13.3"}]}`),
			},
			want: "1.13.3",
		},
		{
			name:  "below the default floor",
			files: map[string][]byte{base: []byte("terraform {\n  backend \"s3\" {\n    bucket = \"b\"\n  }\n  required_version = \"1.9.5\"\n}\n")},
			want:  "",
		},
		{
			name:  "a commented pin",
			files: map[string][]byte{base: []byte("/* terraform {\n required_version = \"1.14.0\"\n} */\n")},
			want:  "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, readVersion(t, tt.files, dir, config.DefaultMinTerraformVersion))
		})
	}
}

func TestWorkspaceTerraformVersionHonoursOverrides(t *testing.T) {
	const dir = "services/demo/staging/global-us-east-1"
	base := dir + "/terraform.tf"
	tests := []struct {
		name  string
		files map[string][]byte
		want  string
	}{
		{
			name: "override.tf raises the pin",
			files: map[string][]byte{
				base:                 []byte("terraform {\n  backend \"s3\" {\n    bucket = \"b\"\n  }\n  required_version = \"1.10.0\"\n}\n"),
				dir + "/override.tf": []byte("terraform {\n  backend \"s3\" {\n    bucket = \"b\"\n  }\n  required_version = \"1.12.2\"\n}\n"),
			},
			want: "1.12.2",
		},
		{
			name: "an override clears an exact pin to a range",
			files: map[string][]byte{
				base:                      []byte("terraform {\n  backend \"s3\" {\n    bucket = \"b\"\n  }\n  required_version = \"1.12.2\"\n}\n"),
				dir + "/main_override.tf": []byte("terraform {\n  backend \"s3\" {\n    bucket = \"b\"\n  }\n  required_version = \">= 1.10\"\n}\n"),
			},
			want: "",
		},
		{
			name: "the last override wins",
			files: map[string][]byte{
				base:                    []byte("terraform {\n  backend \"s3\" {\n    bucket = \"b\"\n  }\n  required_version = \"1.10.0\"\n}\n"),
				dir + "/a_override.tf":  []byte("terraform {\n  backend \"s3\" {\n    bucket = \"b\"\n  }\n  required_version = \"1.11.4\"\n}\n"),
				dir + "/zz_override.tf": []byte("terraform {\n  backend \"s3\" {\n    bucket = \"b\"\n  }\n  required_version = \"1.13.3\"\n}\n"),
			},
			want: "1.13.3",
		},
		{
			name: "a json override wins over the hcl pin",
			files: map[string][]byte{
				base:                         []byte("terraform {\n  backend \"s3\" {\n    bucket = \"b\"\n  }\n  required_version = \"1.10.0\"\n}\n"),
				dir + "/zz_override.tf.json": []byte(`{"terraform": [{"backend": {"s3": {"bucket": "b"}}, "required_version": "1.12.2"}]}`),
			},
			want: "1.12.2",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, readVersion(t, tt.files, dir, config.DefaultMinTerraformVersion))
		})
	}
}

func TestWorkspaceTerraformVersionKeepsTheDefault(t *testing.T) {
	const dir = "services/demo/staging/global-us-east-1"
	files := map[string][]byte{dir + "/terraform.tf": []byte("terraform {\n  backend \"s3\" {\n    bucket = \"b\"\n  }\n  required_version = \"1.11.4\"\n}\n")}
	assert.Equal(t, "", readVersion(t, files, dir, "1.12.0"), "below a raised floor")
	assert.Equal(t, "1.11.4", readVersion(t, files, dir, "1.10.0"), "at the default floor")
	assert.Equal(t, "1.11.4", readVersion(t, files, dir, ""), "an empty floor falls back to the default")
	// An escaping or empty directory is refused, not guessed: the trigger reports
	// the error and no pipeline runs. Covered in the error test below.
}

func TestWorkspaceTerraformVersionErrorsAreReported(t *testing.T) {
	const dir = "services/demo/staging/global-us-east-1"
	_, err := versionClient(t, &fakeGitLab{listErr: errors.New("500")}, "").
		DetectRoot(context.Background(), "p", dir, testSHA)
	require.Error(t, err)

	_, err = versionClient(t, &fakeGitLab{files: map[string][]byte{dir + "/terraform.tf": []byte("x")},
		readErr: errors.New("500")}, "").DetectRoot(context.Background(), "p", dir, testSHA)
	require.Error(t, err)

	_, err = versionClient(t, &fakeGitLab{files: map[string][]byte{dir + "/terraform.tf": []byte("terraform {\n")}}, "").
		DetectRoot(context.Background(), "p", dir, testSHA)
	require.Error(t, err, "an unparseable file is reported, not guessed")

	_, err = versionClient(t, &fakeGitLab{}, "").DetectRoot(context.Background(), "p", "../"+dir, testSHA)
	require.Error(t, err, "an escaping directory")
	assert.Contains(t, err.Error(), "not a clean path")

	_, err = versionClient(t, &fakeGitLab{}, "").DetectRoot(context.Background(), "p", dir, testSHA)
	require.Error(t, err, "a directory with no Terraform files")
	assert.Contains(t, err.Error(), "no Terraform files")
}

func TestStartPipelineRefusesAVersionBelowTheConfiguredMinimum(t *testing.T) {
	req := PipelineRequest{
		Project: "example/terraform", Ref: "runner-migration", Action: ActionPlan,
		Dir: "services/demo/staging/global-us-east-1", Organization: "zapier",
		Workspace: exampleWS, MergeRequestIID: 42, SHA: testSHA, TerraformVersion: "1.9.9",
	}
	c := newTestClient(&fakeGitLab{}, ActionPlan)
	c.settings.MinTerraformVersion = "1.10.0"
	_, err := c.StartPipeline(context.Background(), req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "older than the configured minimum 1.10.0")

	// A lowered floor lets the same request through, so the check is the
	// configuration's, not a constant.
	c.settings.MinTerraformVersion = "1.9.0"
	run, err := c.StartPipeline(context.Background(), req)
	require.NoError(t, err)
	require.NotNil(t, run)
}

func TestDetectRootReadsEachFileOnce(t *testing.T) {
	const dir = "services/demo/staging/global-us-east-1"
	gl := &fakeGitLab{files: map[string][]byte{
		dir + "/terraform.tf": []byte("terraform {\n  backend \"s3\" {\n    bucket = \"b\"\n  }\n  required_version = \"1.12.2\"\n}\n"),
		dir + "/main.tf":      []byte("resource \"null_resource\" \"a\" {}\n"),
		dir + "/versions.tf":  []byte("terraform {\n  required_version = \">= 1.10\"\n}\n"),
	}}
	root, err := versionClient(t, gl, "").DetectRoot(context.Background(), "p", dir, testSHA)
	require.NoError(t, err)
	assert.Equal(t, "1.12.2", root.TerraformVersion)
	seen := map[string]int{}
	for _, read := range gl.reads {
		seen[read]++
	}
	assert.Len(t, seen, 3, "every Terraform file read")
	for file, n := range seen {
		assert.Equal(t, 1, n, "%s read once", file)
	}
}

func TestDetectRootKeepsNoVersionForANonRunnerRoot(t *testing.T) {
	const dir = "services/demo/staging/global-us-east-1"
	// The override makes the root a Terraform Cloud one, so detection stops there;
	// an exact pin in a primary file must not produce a version from a partial read.
	gl := &fakeGitLab{files: map[string][]byte{
		dir + "/terraform.tf":   []byte("terraform {\n  required_version = \"1.12.2\"\n}\n"),
		dir + "/zz_override.tf": []byte("terraform {\n  backend \"remote\" {\n    hostname = \"app.terraform.io\"\n  }\n}\n"),
	}}
	root, err := versionClient(t, gl, "").DetectRoot(context.Background(), "p", dir, testSHA)
	require.NoError(t, err)
	assert.False(t, root.Runner(), root.String())
	assert.Empty(t, root.TerraformVersion)
	assert.NotContains(t, gl.reads, dir+"/terraform.tf", "the early exit must not read the primaries")
}
