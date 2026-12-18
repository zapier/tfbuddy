package runner

import (
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	hcljson "github.com/hashicorp/hcl/v2/json"
)

// BackendS3 is the backend type that puts a root in runner mode.
const BackendS3 = "s3"

// BackendCloud is reported for a `cloud {}` block, which has no type label.
const BackendCloud = "cloud"

// Detection is the backend a root declares.
type Detection struct {
	// Backend is the backend type, BackendCloud, or "" for none.
	Backend string
	File    string
}

// Root is one workspace root as the runner reads it: the backend its files
// declare, and the exact Terraform version they pin. Both come from the same
// read of the same files at the same commit.
type Root struct {
	Detection
	// TerraformVersion is the exact x.y.z the root pins in its required_version,
	// and empty when the job keeps its default image (not a runner root, no exact
	// pin, a constraint it cannot satisfy, or a pin below the configured floor).
	TerraformVersion string
}

// Runner reports whether the root is in runner mode: only `backend "s3"` is.
func (d Detection) Runner() bool {
	return d.Backend == BackendS3
}

func (d Detection) String() string {
	switch d.Backend {
	case "":
		return "no backend"
	case BackendCloud:
		return fmt.Sprintf("cloud block in %s", d.File)
	default:
		return fmt.Sprintf("backend %q in %s", d.Backend, d.File)
	}
}

// ErrAmbiguousBackend means a root declares more than one backend; guessing
// could pick the wrong state.
var ErrAmbiguousBackend = errors.New("more than one backend or cloud block")

var terraformBlockSchema = &hcl.BodySchema{
	Blocks: []hcl.BlockHeaderSchema{{Type: "terraform"}},
}

var backendBlockSchema = &hcl.BodySchema{
	Blocks: []hcl.BlockHeaderSchema{
		{Type: "backend", LabelNames: []string{"type"}},
		{Type: "cloud"},
	},
}

// IsTerraformFile reports whether Terraform loads name as configuration; like
// Terraform, it skips hidden files and editor backups.
func IsTerraformFile(name string) bool {
	if isIgnoredFile(name) {
		return false
	}
	return strings.HasSuffix(name, ".tf") || strings.HasSuffix(name, ".tf.json")
}

func isIgnoredFile(name string) bool {
	base := path.Base(name)
	return strings.HasPrefix(base, ".") ||
		strings.HasSuffix(base, "~") ||
		(strings.HasPrefix(base, "#") && strings.HasSuffix(base, "#"))
}

func isOverrideFile(name string) bool {
	base := strings.TrimSuffix(strings.TrimSuffix(path.Base(name), ".json"), ".tf")
	return base == "override" || strings.HasSuffix(base, "_override")
}

// DetectBackend reports the backend of one root's files, following Terraform's
// override rules.
func DetectBackend(files map[string][]byte) (Detection, error) {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	return detectRoot(names, func(name string) ([]byte, error) { return files[name], nil })
}

// conventionalFiles usually hold the terraform block; reading them first means
// most roots need one read.
var conventionalFiles = []string{"terraform.tf", "backend.tf", "versions.tf", "main.tf"}

// detectRoot reads only what it needs. A non-S3 backend ends the read even if
// a file before it could not be read or parsed: Terraform refuses a second
// backend in a root, so the rest can't make it an S3 root. An S3 backend, or
// none, needs every file read and parsed; a file that isn't is an error, never
// a guess.
func detectRoot(names []string, read func(name string) ([]byte, error)) (Detection, error) {
	var overrides, primaries []string
	for _, name := range names {
		switch {
		case !IsTerraformFile(name):
		case isOverrideFile(name):
			overrides = append(overrides, name)
		default:
			primaries = append(primaries, name)
		}
	}
	sort.Strings(overrides)
	sort.SliceStable(primaries, func(i, j int) bool {
		pi, pj := conventionalRank(primaries[i]), conventionalRank(primaries[j])
		if pi != pj {
			return pi < pj
		}
		return primaries[i] < primaries[j]
	})

	reads := 0
	blocksOf := func(name string) ([]Detection, error) {
		if reads == maxTerraformFiles {
			return nil, errTooManyFiles
		}
		reads++
		src, err := read(name)
		if err != nil {
			return nil, err
		}
		return backendBlocks(name, src)
	}

	// An override file replaces the backend whatever the other files say.
	var override *Detection
	for _, name := range overrides {
		blocks, err := blocksOf(name)
		if err != nil {
			return Detection{}, err
		}
		if len(blocks) > 1 {
			return Detection{}, fmt.Errorf("%w in override file %s", ErrAmbiguousBackend, name)
		}
		if len(blocks) == 1 {
			override = &blocks[0]
		}
	}
	if override != nil && !override.Runner() {
		return *override, nil
	}

	var found []Detection
	var firstErr error
	for _, name := range primaries {
		blocks, err := blocksOf(name)
		if errors.Is(err, errTooManyFiles) {
			return Detection{}, err
		}
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		found = append(found, blocks...)
		if override == nil && len(found) == 1 && !found[0].Runner() {
			return found[0], nil
		}
	}
	if firstErr != nil {
		return Detection{}, firstErr
	}
	var result Detection
	switch len(found) {
	case 0:
	case 1:
		result = found[0]
	default:
		where := make([]string, 0, len(found))
		for _, d := range found {
			where = append(where, d.String())
		}
		return Detection{}, fmt.Errorf("%w: %s", ErrAmbiguousBackend, strings.Join(where, ", "))
	}
	if override != nil {
		result = *override
	}
	return result, nil
}

var errTooManyFiles = fmt.Errorf("more than %d Terraform files to read", maxTerraformFiles)

func conventionalRank(name string) int {
	for i, c := range conventionalFiles {
		if name == c {
			return i
		}
	}
	return len(conventionalFiles)
}

func backendBlocks(name string, src []byte) ([]Detection, error) {
	var file *hcl.File
	var diags hcl.Diagnostics
	if strings.HasSuffix(name, ".json") {
		file, diags = hcljson.Parse(src, name)
	} else {
		file, diags = hclsyntax.ParseConfig(src, name, hcl.InitialPos)
	}
	if diags.HasErrors() {
		return nil, fmt.Errorf("could not parse %s: %s", name, diags.Error())
	}

	content, _, diags := file.Body.PartialContent(terraformBlockSchema)
	if diags.HasErrors() {
		return nil, fmt.Errorf("could not read the terraform blocks of %s: %s", name, diags.Error())
	}
	var found []Detection
	for _, tf := range content.Blocks {
		inner, _, diags := tf.Body.PartialContent(backendBlockSchema)
		if diags.HasErrors() {
			return nil, fmt.Errorf("could not read the terraform block in %s: %s", name, diags.Error())
		}
		for _, b := range inner.Blocks {
			d := Detection{Backend: BackendCloud, File: name}
			if b.Type == "backend" {
				d.Backend = b.Labels[0]
			}
			found = append(found, d)
		}
	}
	return found, nil
}
