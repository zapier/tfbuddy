// Package runner is TFBuddy's runner mode: a proof of concept that plans and
// applies a Terraform root in a GitLab CI pipeline instead of HCP Terraform.
//
// Runner mode is off unless TFBUDDY_RUNNER_ENABLED is true, and even then it
// only applies to the workspaces on TFBUDDY_RUNNER_WORKSPACES whose root
// directory declares `backend "s3"` in its terraform block at the merge
// request's head commit. Every other workspace runs in Terraform Cloud, as
// before.
//
// TFBuddy never runs Terraform itself. For a runner workspace it creates a
// pipeline in the merge request's project with the TFR_* variables, polls it
// through the existing RUN_POLLING tasks, reads the tfr-summary.json artifact
// of the tfr:plan or tfr:apply job, and reports the result through the same
// run events, merge request notes and auto-merge flow as a Terraform Cloud
// run. Runner runs have IDs that start with "tfr-", and the Router sends every
// call for such an ID here and every other call to Terraform Cloud.
//
// Plan pipelines are created with TFBuddy's own GitLab token. Apply pipelines
// are created only with a separate, apply-only identity
// (TFBUDDY_RUNNER_APPLY_GITLAB_TOKEN), so a job in a plan pipeline never holds
// an ID token that an apply trust accepts. Without that identity every apply
// is refused.
//
// The merge request lock that a Terraform Cloud workspace keeps in a
// tfbuddylock-<iid> tag is kept in the RUNNER_LOCKS NATS KV bucket instead.
package runner
