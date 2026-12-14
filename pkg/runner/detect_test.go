package runner

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const s3Backend = `
terraform {
  required_version = ">= 1.11"
  backend "s3" {
    bucket       = "terraform-state"
    key          = "zapier/services-example-staging-us-east-1/terraform.tfstate"
    region       = "us-east-1"
    encrypt      = true
    use_lockfile = true
  }
}
`

const cloudBlock = `
terraform {
  cloud {
    organization = "zapier"
    workspaces {
      name = "services-example-staging-us-east-1"
    }
  }
}
`

const remoteBackend = `
terraform {
  backend "remote" {
    organization = "zapier"
    workspaces {
      name = "services-example-staging-us-east-1"
    }
  }
}
`

const providers = `
terraform {
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.0"
    }
  }
}

provider "aws" {
  region = "us-east-1"
}
`

const resources = `
# backend "s3" {} in a comment is not a backend
locals {
  note = "backend \"s3\" in a string is not one either"
  doc  = <<-EOT
    terraform {
      backend "s3" {}
    }
  EOT
}

resource "aws_s3_bucket" "this" {
  bucket = "example"
}
`

func TestDetectBackend(t *testing.T) {
	tests := []struct {
		name        string
		files       map[string][]byte
		wantBackend string
		wantFile    string
		wantRunner  bool
		wantErr     error
		anyErr      bool
	}{
		{
			name:        "s3 backend is runner mode",
			files:       map[string][]byte{"terraform.tf": []byte(s3Backend)},
			wantBackend: "s3", wantFile: "terraform.tf", wantRunner: true,
		},
		{
			name:        "cloud block is TFC mode",
			files:       map[string][]byte{"terraform.tf": []byte(cloudBlock)},
			wantBackend: BackendCloud, wantFile: "terraform.tf",
		},
		{
			name:        "remote backend is TFC mode",
			files:       map[string][]byte{"terraform.tf": []byte(remoteBackend)},
			wantBackend: "remote", wantFile: "terraform.tf",
		},
		{
			name:        "no backend is TFC mode",
			files:       map[string][]byte{"main.tf": []byte(resources), "versions.tf": []byte(providers)},
			wantBackend: "",
		},
		{
			name:        "no files at all",
			files:       map[string][]byte{},
			wantBackend: "",
		},
		{
			name:        "other backend type is TFC mode",
			files:       map[string][]byte{"backend.tf": []byte("terraform {\n  backend \"local\" {}\n}\n")},
			wantBackend: "local", wantFile: "backend.tf",
		},
		{
			name: "s3 backend found among several files and terraform blocks",
			files: map[string][]byte{
				"main.tf":      []byte(resources),
				"providers.tf": []byte(providers),
				"terraform.tf": []byte(s3Backend),
				"variables.tf": []byte(`variable "x" {}`),
			},
			wantBackend: "s3", wantFile: "terraform.tf", wantRunner: true,
		},
		{
			name: "strings, comments and heredocs mentioning s3 do not count",
			files: map[string][]byte{
				"main.tf":      []byte(resources),
				"terraform.tf": []byte(remoteBackend),
			},
			wantBackend: "remote", wantFile: "terraform.tf",
		},
		{
			name: "non-Terraform files are ignored",
			files: map[string][]byte{
				"README.md":         []byte("terraform { backend \"s3\" {} }"),
				"cell.auto.tfvars":  []byte("vpc_id = \"vpc-1\""),
				"terraform.tf":      []byte(cloudBlock),
				"terraform.tf.bak":  []byte(s3Backend),
				".terraform.lock.h": []byte("x"),
			},
			wantBackend: BackendCloud, wantFile: "terraform.tf",
		},
		{
			name: "JSON configuration",
			files: map[string][]byte{
				"backend.tf.json": []byte(`{"terraform": {"backend": {"s3": {"bucket": "b", "key": "k", "region": "us-east-1"}}}}`),
			},
			wantBackend: "s3", wantFile: "backend.tf.json", wantRunner: true,
		},
		{
			name: "override file replaces the backend with s3",
			files: map[string][]byte{
				"terraform.tf":           []byte(remoteBackend),
				"zz_backend_override.tf": []byte("terraform {\n  backend \"s3\" {}\n}\n"),
			},
			wantBackend: "s3", wantFile: "zz_backend_override.tf", wantRunner: true,
		},
		{
			name: "override file replaces s3 with cloud",
			files: map[string][]byte{
				"terraform.tf": []byte(s3Backend),
				"override.tf":  []byte(cloudBlock),
			},
			wantBackend: BackendCloud, wantFile: "override.tf",
		},
		{
			name: "override file without a backend keeps the original",
			files: map[string][]byte{
				"terraform.tf":  []byte(s3Backend),
				"x_override.tf": []byte(`terraform { required_version = ">= 1.12" }`),
			},
			wantBackend: "s3", wantFile: "terraform.tf", wantRunner: true,
		},
		{
			name: "two backends in different files are refused",
			files: map[string][]byte{
				"a.tf": []byte(s3Backend),
				"b.tf": []byte(remoteBackend),
			},
			wantErr: ErrAmbiguousBackend,
		},
		{
			name:    "cloud and backend in one terraform block are refused",
			files:   map[string][]byte{"terraform.tf": []byte("terraform {\n  backend \"s3\" {}\n  cloud {}\n}\n")},
			wantErr: ErrAmbiguousBackend,
		},
		{
			name:   "a file that does not parse is an error, not TFC mode",
			files:  map[string][]byte{"terraform.tf": []byte(s3Backend), "broken.tf": []byte(`resource "x" "y" {`)},
			anyErr: true,
		},
		{
			name:        "a TFC backend is not blocked by a file that does not parse",
			files:       map[string][]byte{"a_broken.tf": []byte(`resource "x" "y" {`), "z.tf": []byte(remoteBackend)},
			wantBackend: "remote", wantFile: "z.tf",
		},
		{
			name:   "with no backend in sight, a file that does not parse is an error",
			files:  map[string][]byte{"main.tf": []byte(resources), "broken.tf": []byte(`resource "x" "y" {`)},
			anyErr: true,
		},
		{
			name:   "a broken file holding the terraform block is an error",
			files:  map[string][]byte{"terraform.tf": []byte("terraform {\n  backend \"remote\" {\n"), "main.tf": []byte(resources)},
			anyErr: true,
		},
		{
			name: "a TFC backend read first ends the read; Terraform refuses the second backend itself",
			files: map[string][]byte{
				"terraform.tf": []byte(remoteBackend),
				"a.tf":         []byte(s3Backend),
			},
			wantBackend: "remote", wantFile: "terraform.tf",
		},
		{
			name: "an s3 override with a primary file that does not parse is an error",
			files: map[string][]byte{
				"terraform.tf": []byte(remoteBackend),
				"broken.tf":    []byte(`resource "x" "y" {`),
				"override.tf":  []byte(s3Backend),
			},
			anyErr: true,
		},
		{
			name: "a cloud override is not blocked by a primary file that does not parse",
			files: map[string][]byte{
				"terraform.tf": []byte(s3Backend),
				"broken.tf":    []byte(`resource "x" "y" {`),
				"override.tf":  []byte(cloudBlock),
			},
			wantBackend: BackendCloud, wantFile: "override.tf",
		},
		{
			name: "an override that does not parse is an error even with a TFC backend",
			files: map[string][]byte{
				"terraform.tf": []byte(remoteBackend),
				"override.tf":  []byte(`terraform {`),
			},
			anyErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DetectBackend(tt.files)
			if tt.wantErr != nil || tt.anyErr {
				require.Error(t, err)
				if tt.wantErr != nil {
					assert.True(t, errors.Is(err, tt.wantErr), "error %v is not %v", err, tt.wantErr)
				}
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantBackend, got.Backend)
			assert.Equal(t, tt.wantFile, got.File)
			assert.Equal(t, tt.wantRunner, got.Runner())
		})
	}
}

func TestDetectRootReadsConventionalFilesFirst(t *testing.T) {
	names := []string{"a.tf", "main.tf", "terraform.tf", "versions.tf", "z.tf"}
	var reads []string
	d, err := detectRoot(names, func(name string) ([]byte, error) {
		reads = append(reads, name)
		if name == "terraform.tf" {
			return []byte(remoteBackend), nil
		}
		return []byte(resources), nil
	})
	require.NoError(t, err)
	assert.Equal(t, "remote", d.Backend)
	assert.Equal(t, []string{"terraform.tf"}, reads, "a TFC root needs one read")

	reads = nil
	d, err = detectRoot(names, func(name string) ([]byte, error) {
		reads = append(reads, name)
		if name == "terraform.tf" {
			return []byte(s3Backend), nil
		}
		return []byte(resources), nil
	})
	require.NoError(t, err)
	assert.True(t, d.Runner())
	assert.Equal(t, []string{"terraform.tf", "versions.tf", "main.tf", "a.tf", "z.tf"}, reads, "an S3 root reads every file")
}

func TestIsTerraformFile(t *testing.T) {
	assert.True(t, IsTerraformFile("main.tf"))
	assert.True(t, IsTerraformFile("main.tf.json"))
	assert.False(t, IsTerraformFile("terraform.tfvars"))
	assert.False(t, IsTerraformFile("main.tf.bak"))
	assert.False(t, IsTerraformFile("README.md"))
	assert.False(t, IsTerraformFile(".backend_override.tf"))
	assert.False(t, IsTerraformFile(".terraform.tf.json"))
	assert.False(t, IsTerraformFile("main.tf~"))
	assert.False(t, IsTerraformFile("#main.tf#"))
	assert.True(t, IsTerraformFile("#main.tf"), "only #...# is an editor file")
}
