package allow_list

import (
	"testing"

	"github.com/zapier/tfbuddy/internal/config"
)

func TestIsRunRepoAllowed(t *testing.T) {
	tests := []struct {
		name      string
		allowList []string
		repo      string
		want      bool
	}{
		{
			name: "unset list allows every repository",
			repo: "group/anything",
			want: true,
		},
		{
			name:      "list of blank entries allows every repository",
			allowList: []string{"", "  "},
			repo:      "group/anything",
			want:      true,
		},
		{
			name:      "listed repository is allowed",
			allowList: []string{"group/infra", "group/platform"},
			repo:      "group/platform",
			want:      true,
		},
		{
			name:      "unlisted repository is not allowed",
			allowList: []string{"group/infra", "group/platform"},
			repo:      "group/legacy-infra",
			want:      false,
		},
		{
			name:      "an entry is not a prefix of longer names",
			allowList: []string{"group/infra"},
			repo:      "group/infra-old",
			want:      false,
		},
		{
			name:      "an entry does not match a repository below it",
			allowList: []string{"group/infra"},
			repo:      "group/infra/nested",
			want:      false,
		},
		{
			name:      "match ignores case",
			allowList: []string{"Group/Infra"},
			repo:      "group/infra",
			want:      true,
		},
		{
			name:      "entries are trimmed",
			allowList: []string{" group/infra "},
			repo:      "group/infra",
			want:      true,
		},
		{
			name:      "an entry ending in a slash matches every repository below the group",
			allowList: []string{"group/terraform/"},
			repo:      "group/terraform/networking",
			want:      true,
		},
		{
			name:      "a group entry does not match the group itself",
			allowList: []string{"group/terraform/"},
			repo:      "group/terraform",
			want:      false,
		},
		{
			name:      "a group entry does not match a sibling with the same prefix",
			allowList: []string{"group/terraform/"},
			repo:      "group/terraform-old/networking",
			want:      false,
		},
		{
			name:      "GitHub repository names work the same way",
			allowList: []string{"owner/repo"},
			repo:      "owner/repo",
			want:      true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.Config{RunRepoAllowList: tt.allowList}
			if got := IsRunRepoAllowed(cfg, tt.repo); got != tt.want {
				t.Errorf("IsRunRepoAllowed(%v, %q) = %v, want %v", tt.allowList, tt.repo, got, tt.want)
			}
		})
	}
}
