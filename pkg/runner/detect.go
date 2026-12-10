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

// Detection is what a root's terraform blocks say about where its state lives.
type Detection struct {
	// Backend is the backend type label ("s3", "remote", ...), BackendCloud
	// for a cloud block, or "" when the root declares neither.
	Backend string
	// File is the file the winning block is in, relative to the root.
	File string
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

// ErrAmbiguousBackend is returned when a root declares more than one backend
// or cloud block outside override files. Terraform refuses such a root, and
// guessing which one wins could send it to the wrong state.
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

// IsTerraformFile reports whether Terraform reads name as configuration. Like
// Terraform, it skips hidden files and editor backups (".x.tf", "x.tf~",
// "#x.tf#"), so such a file can't change the detected backend.
func IsTerraformFile(name string) bool {
	if isIgnoredFile(name) {
		return false
	}
	return strings.HasSuffix(name, ".tf") || strings.HasSuffix(name, ".tf.json")
}

// isIgnoredFile is Terraform's rule for files it never loads from a module
// directory.
func isIgnoredFile(name string) bool {
	base := path.Base(name)
	return strings.HasPrefix(base, ".") ||
		strings.HasSuffix(base, "~") ||
		(strings.HasPrefix(base, "#") && strings.HasSuffix(base, "#"))
}

// isOverrideFile reports whether Terraform merges name over the other files:
// override.tf, override.tf.json, or a name ending in _override.tf(.json).
func isOverrideFile(name string) bool {
	base := strings.TrimSuffix(strings.TrimSuffix(path.Base(name), ".json"), ".tf")
	return base == "override" || strings.HasSuffix(base, "_override")
}

// DetectBackend reads the terraform blocks of one root's configuration files,
// keyed by file name, and reports which backend it uses.
//
// It follows Terraform's own rules: a root may declare one backend or cloud
// block across its normal files, and a backend or cloud block in an override
// file replaces it, the last override file in lexical order winning. Any
// file that does not parse is an error rather than a guess, because the
// caller fails closed on errors.
func DetectBackend(files map[string][]byte) (Detection, error) {
	names := make([]string, 0, len(files))
	for name := range files {
		if IsTerraformFile(name) {
			names = append(names, name)
		}
	}
	sort.Strings(names)

	var result Detection
	var found []Detection
	var overrides []string
	for _, name := range names {
		if isOverrideFile(name) {
			overrides = append(overrides, name)
			continue
		}
		blocks, err := backendBlocks(name, files[name])
		if err != nil {
			return Detection{}, err
		}
		found = append(found, blocks...)
	}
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

	for _, name := range overrides {
		blocks, err := backendBlocks(name, files[name])
		if err != nil {
			return Detection{}, err
		}
		if len(blocks) > 1 {
			return Detection{}, fmt.Errorf("%w in override file %s", ErrAmbiguousBackend, name)
		}
		if len(blocks) == 1 {
			result = blocks[0]
		}
	}
	return result, nil
}

// backendBlocks returns every backend and cloud block inside the terraform
// blocks of one file.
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
