package allow_list

import (
	"strings"

	"github.com/rs/zerolog/log"
	"github.com/zapier/tfbuddy/internal/config"
)

// RunRepoNotAllowedStatus describes the TFC/* commit statuses TFBuddy marks
// skipped, instead of pending, in a repository that is not on the run allow
// list: nobody can run the plan or apply they would wait for.
const RunRepoNotAllowedStatus = "skipped: repository is not on the TFBuddy run allow list"

// IsRunRepoAllowed reports whether TFBuddy may create Terraform Cloud runs for
// repo, a GitLab project path or a GitHub repository's full name.
//
// Unlike the project allow lists, which decide whose webhooks TFBuddy accepts
// at all, an empty run allow list allows every repository, so TFBuddy behaves
// as it did before the list existed until an operator sets it.
func IsRunRepoAllowed(cfg config.Config, repo string) bool {
	configured := false
	for _, entry := range cfg.RunRepoAllowList {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		configured = true
		if runRepoEntryMatches(entry, repo) {
			return true
		}
	}
	if !configured {
		return true
	}
	log.Debug().Str("repo", repo).Msg("repository is not on the run allow list; not creating Terraform Cloud runs")
	return false
}

// runRepoEntryMatches matches one run allow list entry. An entry names one
// repository exactly, so `group/infra` does not also allow `group/infra-old`;
// an entry ending in "/" names a group and matches every repository below it.
// GitLab and GitHub both treat paths case-insensitively.
func runRepoEntryMatches(entry, repo string) bool {
	entry = strings.ToLower(entry)
	repo = strings.ToLower(strings.TrimSpace(repo))
	if strings.HasSuffix(entry, "/") {
		return len(repo) > len(entry) && strings.HasPrefix(repo, entry)
	}
	return repo == entry
}
