package runner

import (
	"context"
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/hashicorp/go-version"
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	hcljson "github.com/hashicorp/hcl/v2/json"
	"github.com/zapier/tfbuddy/internal/config"
)

var requiredVersionSchema = &hcl.BodySchema{
	Attributes: []hcl.AttributeSchema{{Name: "required_version"}},
}

// TerraformVersionAtLeast reports whether the exact version x.y.z is at least min.
func TerraformVersionAtLeast(version, min string) bool {
	if !exactVersionPattern.MatchString(version) {
		return false
	}
	return terraformVersionAtLeast(version, versionConstraint(min))
}

// versionConstraint is min as a Terraform constraint, and the empty constraint
// when min is not an exact version.
func versionConstraint(min string) version.Constraints {
	if !exactVersionPattern.MatchString(min) {
		return nil
	}
	parsed, err := version.NewConstraint(">= " + min)
	if err != nil {
		return nil
	}
	return parsed
}

func terraformVersionAtLeast(candidate string, constraints version.Constraints) bool {
	parsed, err := version.NewVersion(candidate)
	if err != nil {
		return false
	}
	return constraints.Check(parsed)
}

// DetectRoot reads one workspace root at sha and returns its backend and the
// exact Terraform version it pins, from the same files and the same read.
//
// The files are read at sha through the VCS API, the commit the pipeline runs, so
// a push that moves the branch cannot select an image for a root the job is not
// running. Only a runner root's version is computed: a root without an s3 backend
// never gets a pipeline, and detectRoot stops reading as soon as the backend
// cannot be s3. A runner root reads every file anyway, so the version costs no
// extra call.
//
// Each file is parsed as HCL (or HCL JSON), and only the `terraform` block's own
// `required_version` counts: a locals attribute, a heredoc, a comment or a brace
// inside a quoted value cannot stand in for it. Terraform's merge rules apply:
// override files replace the argument (last one first), and otherwise every
// file's constraint applies at once, so a version is selected only when exactly
// one exact pin exists and it satisfies all of them.
func (c *Client) DetectRoot(ctx context.Context, project, dir, sha string) (Root, error) {
	clean := path.Clean(dir)
	if dir == "" || clean == "." || path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
		return Root{}, fmt.Errorf("directory %q is not a clean path inside the repository", dir)
	}
	names, err := c.api.ListDirectoryFiles(ctx, project, clean, sha)
	if err != nil {
		return Root{}, fmt.Errorf("could not list %s at %s: %w", clean, shortSHA(sha), err)
	}
	if !slices.ContainsFunc(names, IsTerraformFile) {
		// Fail closed: a root without Terraform files never falls back to
		// Terraform Cloud, and has no pin to read.
		return Root{}, fmt.Errorf("%s has no Terraform files at %s", clean, shortSHA(sha))
	}
	read := c.rootReader(ctx, project, clean, sha)
	detection, err := detectRoot(names, read)
	if err != nil {
		return Root{}, err
	}
	root := Root{Detection: detection}
	if !detection.Runner() {
		return root, nil
	}
	primary, overrides, err := c.requiredVersions(names, read)
	if err != nil {
		return Root{}, err
	}
	values := primary
	if len(overrides) > 0 {
		// Overrides replace the attribute they set; the last override file's
		// value is the effective one.
		values = [][]pin{overrides[len(overrides)-1]}
	}
	root.TerraformVersion = c.selectTerraformVersion(values)
	return root, nil
}

// rootReader reads a root's files at sha, each at most once per call.
func (c *Client) rootReader(ctx context.Context, project, dir, sha string) func(name string) ([]byte, error) {
	cache := map[string][]byte{}
	return func(name string) ([]byte, error) {
		if body, ok := cache[name]; ok {
			return body, nil
		}
		file := path.Join(dir, name)
		body, err := c.api.GetFile(ctx, project, file, sha, maxTerraformFileBytes+1)
		if err != nil {
			return nil, fmt.Errorf("could not read %s at %s: %w", file, shortSHA(sha), err)
		}
		if len(body) > maxTerraformFileBytes {
			return nil, fmt.Errorf("%s is larger than %d bytes", file, maxTerraformFileBytes)
		}
		cache[name] = body
		return body, nil
	}
}

// pin is one required_version statement: the text as written, and whether it is
// an exact x.y.z.
type pin struct {
	text  string
	exact bool
}

// requiredVersions reads every file's required_version statements, split into
// those of the primary files and those of the override files, in the order
// Terraform applies them (sorted by name).
func (c *Client) requiredVersions(names []string, read func(name string) ([]byte, error)) (primary, overrides [][]pin, err error) {
	sorted := append([]string(nil), names...)
	sortStrings(sorted)
	for _, name := range sorted {
		if !IsTerraformFile(name) {
			continue
		}
		body, err := read(name)
		if err != nil {
			return nil, nil, err
		}
		pins, err := requiredVersionPins(name, body)
		if err != nil {
			return nil, nil, err
		}
		if len(pins) == 0 {
			continue
		}
		if isOverrideFile(name) {
			overrides = append(overrides, pins)
		} else {
			primary = append(primary, pins)
		}
	}
	return primary, overrides, nil
}

// selectTerraformVersion applies the pins of one merge step: the exact pin when
// exactly one exists and every other statement admits it.
func (c *Client) selectTerraformVersion(files [][]pin) string {
	floor := versionConstraint(c.minTerraformVersion())
	var exact, constraints []string
	for _, pins := range files {
		for _, p := range pins {
			if p.exact {
				exact = append(exact, p.text)
				continue
			}
			constraints = append(constraints, p.text)
		}
	}
	distinct := map[string]bool{}
	for _, e := range exact {
		distinct[e] = true
	}
	if len(distinct) != 1 {
		return ""
	}
	for candidate := range distinct {
		if !terraformVersionAtLeast(candidate, floor) {
			return ""
		}
		for _, text := range constraints {
			parsed, parseErr := version.NewConstraint(text)
			if parseErr != nil {
				// A statement this build cannot evaluate keeps the default image.
				return ""
			}
			if !terraformVersionAtLeast(candidate, parsed) {
				return ""
			}
		}
		return candidate
	}
	return ""
}

// requiredVersionPins reads one file's required_version statements from its
// top-level terraform blocks. A block may set the attribute once; several blocks
// in one file all apply.
func requiredVersionPins(name string, body []byte) ([]pin, error) {
	var file *hcl.File
	var diags hcl.Diagnostics
	if strings.HasSuffix(name, ".json") {
		file, diags = hcljson.Parse(body, name)
	} else {
		file, diags = hclsyntax.ParseConfig(body, name, hcl.InitialPos)
	}
	if diags.HasErrors() {
		return nil, fmt.Errorf("could not parse %s for its required_version: %s", name, diags.Error())
	}
	content, _, diags := file.Body.PartialContent(terraformBlockSchema)
	if diags.HasErrors() {
		return nil, fmt.Errorf("could not read the terraform blocks of %s: %s", name, diags.Error())
	}
	var pins []pin
	for _, block := range content.Blocks {
		inner, _, diags := block.Body.PartialContent(requiredVersionSchema)
		if diags.HasErrors() {
			return nil, fmt.Errorf("could not read the terraform block of %s: %s", name, diags.Error())
		}
		attr, ok := inner.Attributes["required_version"]
		if !ok {
			continue
		}
		value, diags := attr.Expr.Value(nil)
		if diags.HasErrors() || value.Type().FriendlyName() != "string" {
			return nil, fmt.Errorf("%s: the terraform block's required_version is not a string", name)
		}
		text := strings.TrimSpace(value.AsString())
		if text == "" {
			continue
		}
		pins = append(pins, pin{text: text, exact: exactVersionPattern.MatchString(text)})
	}
	return pins, nil
}

// minTerraformVersion is the configured floor, and the built-in default when the
// configuration is empty or not an exact version.
func (c *Client) minTerraformVersion() string {
	if exactVersionPattern.MatchString(c.settings.MinTerraformVersion) {
		return c.settings.MinTerraformVersion
	}
	return config.DefaultMinTerraformVersion
}

// exactVersionPattern is an exact x.y.z, which is the only shape sent to a job.
var exactVersionPattern = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

// sortStrings is sort.Strings, kept here so the reader's ordering is one call.
func sortStrings(names []string) { sort.Strings(names) }
