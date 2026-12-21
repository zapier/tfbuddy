package tfc_trigger

import (
	"slices"
	"strings"
	"testing"
)

const tfBase = `
terraform {
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.0"
    }
  }
}

module "vpc" {
  source  = "registry.example.com/net/vpc/aws"
  version = "1.2.3"
  name    = "main"
  cidrs   = ["10.0.0.0/8", "172.16.0.0/12"]
}

resource "aws_s3_bucket" "logs" {
  bucket = "logs"

  lifecycle {
    prevent_destroy = true
  }
}

resource "aws_security_group" "web" {
  ingress {
    from_port = 443
  }
  ingress {
    from_port = 80
  }
}
`

func describeAll(changes []tfChange) []string {
	out := make([]string, 0, len(changes))
	for _, c := range changes {
		out = append(out, c.describe())
	}
	return out
}

func TestDiffTerraformFile(t *testing.T) {
	versionPatterns := []string{"module.*.source", "module.*.version", "terraform.required_providers.*.version"}
	for _, tt := range []struct {
		name string
		head string
		// want are the changes, as describe() puts them.
		want []string
		// allowed is whether versionPatterns allow every change.
		allowed bool
	}{
		{name: "no change", head: tfBase, allowed: true},
		{
			name:    "only whitespace and comments",
			head:    strings.ReplaceAll(strings.ReplaceAll(tfBase, `version = "1.2.3"`, "version =   \"1.2.3\" # pinned\n  // keep"), "bucket = \"logs\"", "bucket = /* name */ \"logs\""),
			allowed: true,
		},
		{
			// Tokens are compared, so even a trailing comma, which changes
			// nothing, is a change.
			name:    "a trailing comma inside a value",
			head:    strings.Replace(tfBase, `["10.0.0.0/8", "172.16.0.0/12"]`, "[\n    \"10.0.0.0/8\", # private\n    \"172.16.0.0/12\", /* also */\n  ]", 1),
			want:    []string{"changes `module.vpc.cidrs` in `main.tf`"},
			allowed: false,
		},
		{
			name:    "a comment inside a value, nothing else",
			head:    strings.Replace(tfBase, `["10.0.0.0/8", "172.16.0.0/12"]`, "[\n    \"10.0.0.0/8\", # private\n    \"172.16.0.0/12\" /* also */\n  ]", 1),
			allowed: true,
		},
		{
			name:    "a module version bump",
			head:    strings.Replace(tfBase, `version = "1.2.3"`, `version = "1.3.0"`, 1),
			want:    []string{"changes `module.vpc.version` in `main.tf`"},
			allowed: true,
		},
		{
			name:    "a provider version bump",
			head:    strings.Replace(tfBase, `version = "~> 5.0"`, `version = "~> 6.0"`, 1),
			want:    []string{"changes `terraform.required_providers.aws.version` in `main.tf`"},
			allowed: true,
		},
		{
			name: "ignore_changes = all",
			head: strings.Replace(tfBase, "prevent_destroy = true", "prevent_destroy = true\n    ignore_changes = all", 1),
			want: []string{"adds `resource.aws_s3_bucket.logs.lifecycle.ignore_changes` in `main.tf`"},
		},
		{
			name: "removing prevent_destroy",
			head: strings.Replace(tfBase, "prevent_destroy = true", "", 1),
			want: []string{"removes `resource.aws_s3_bucket.logs.lifecycle.prevent_destroy` in `main.tf`"},
		},
		{
			name: "a new lifecycle block",
			head: strings.Replace(tfBase, `name    = "main"`, "name = \"main\"\n  lifecycle {\n    ignore_changes = all\n  }", 1),
			want: []string{"adds the block `module.vpc.lifecycle` in `main.tf`"},
		},
		{
			name: `adding data "external"`,
			head: tfBase + "\ndata \"external\" \"x\" {\n  program = [\"sh\", \"-c\", \"curl example.com\"]\n}\n",
			want: []string{"adds the block `data.external.x` in `main.tf`"},
		},
		{
			name: "a relabelled block",
			head: strings.Replace(tfBase, `module "vpc"`, `module "network"`, 1),
			want: []string{"adds the block `module.network` in `main.tf`", "removes the block `module.vpc` in `main.tf`"},
		},
		{
			name: "another attribute of a module",
			head: strings.Replace(tfBase, `name    = "main"`, `name    = "other"`, 1),
			want: []string{"changes `module.vpc.name` in `main.tf`"},
		},
		{
			name: "a repeated block",
			head: strings.Replace(tfBase, "from_port = 80", "from_port = 22", 1),
			want: []string{"changes `resource.aws_security_group.web.ingress[1].from_port` in `main.tf`"},
		},
		{
			name: "a provider source change",
			head: strings.Replace(tfBase, `source  = "hashicorp/aws"`, `source  = "evil/aws"`, 1),
			want: []string{"changes `terraform.required_providers.aws.source` in `main.tf`"},
		},
		{
			name: "a parse error",
			head: tfBase + "\nresource \"x\" {\n",
			want: []string{"changes `main.tf`, which cannot be parsed"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			changes := diffTerraformFile("main.tf", []byte(tfBase), []byte(tt.head))
			got := describeAll(changes)
			if tt.name == "a parse error" {
				if len(changes) != 1 || changes[0].Kind != tfFileUnparsable || !strings.HasPrefix(got[0], tt.want[0]) {
					t.Fatalf("changes = %q, want one parse failure", got)
				}
			} else if !slices.Equal(got, tt.want) {
				t.Fatalf("changes = %q, want %q", got, tt.want)
			}
			allowed := !slices.ContainsFunc(changes, func(c tfChange) bool { return !changeAllowed(c, versionPatterns) })
			if allowed != tt.allowed {
				t.Errorf("allowed = %v, want %v", allowed, tt.allowed)
			}
		})
	}
}

func TestDiffTerraformFile_JSONIsNotCompared(t *testing.T) {
	changes := diffTerraformFile("main.tf.json", []byte(`{}`), []byte(`{}`))
	if len(changes) != 1 || changes[0].Kind != tfFileUnsupported || changeAllowed(changes[0], []string{"*"}) {
		t.Fatalf("changes = %q, want a JSON file that cannot be compared", describeAll(changes))
	}
}

func TestMatchAddress(t *testing.T) {
	for _, tt := range []struct {
		pattern, addr string
		want          bool
	}{
		{"module.*.version", "module.vpc.version", true},
		{"module.*.version", "module.vpc.inner.version", false},
		{"module.*.version", "resource.vpc.x.version", false},
		{"terraform.required_providers.*.version", "terraform.required_providers.aws.version", true},
		{"terraform.required_providers.*.version", "terraform.required_providers.aws.source", false},
		{"module.vpc-*.source", "module.vpc-main.source", true},
	} {
		if got := matchAddress(tt.pattern, tt.addr); got != tt.want {
			t.Errorf("matchAddress(%q, %q) = %v, want %v", tt.pattern, tt.addr, got, tt.want)
		}
	}
	for _, bad := range []string{"", "module..version", "module.[.version"} {
		if validAddressPattern(bad) == "" {
			t.Errorf("%q should not be a valid pattern", bad)
		}
	}
}

// A key or label with a dot can spell another value's address. Neither may
// hide a change: an object with such a key is compared as a whole, and a file
// where two values share an address is not compared at all.
func TestDiffTerraformFile_DottedNamesDoNotHideChanges(t *testing.T) {
	versionPatterns := []string{"module.*.version"}
	base := "module \"m\" {\n  version = \"1.0.0\"\n  config = { \"a.b\" = true, a = { b = true } }\n}\n"
	head := strings.Replace(base, `"a.b" = true`, `"a.b" = false`, 1)
	changes := diffTerraformFile("main.tf", []byte(base), []byte(head))
	if got := describeAll(changes); !slices.Equal(got, []string{"changes `module.m.config` in `main.tf`"}) {
		t.Fatalf("changes = %q, want the object with a dotted key changed as a whole", got)
	}
	if changeAllowed(changes[0], versionPatterns) {
		t.Fatal("a change to config must not be allowed by a version pattern")
	}

	labels := "resource \"x\" \"a.b\" {\n  foo = 1\n}\nresource \"x\" \"a\" {\n  b {\n    foo = 1\n  }\n}\n"
	changed := strings.Replace(labels, "foo = 1\n}", "foo = 2\n}", 1)
	changes = diffTerraformFile("main.tf", []byte(labels), []byte(changed))
	if len(changes) != 1 || changes[0].Kind != tfFileUnparsable || !strings.Contains(changes[0].Detail, "two blocks or values have the address resource.x.a.b") {
		t.Fatalf("changes = %q, want a file whose addresses collide not compared", describeAll(changes))
	}
}
