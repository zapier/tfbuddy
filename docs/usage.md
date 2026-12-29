# Usage

## Installation

### Dependencies
1. Kubernetes Cluster
1. Gitlab / Github token
1. Terraform Cloud token
1. [NATS](https://nats.io/) (installed by TFBuddy helm chart)

### Helm

```console
helm repo add tfbuddy https://zapier.github.io/tfbuddy/
```

**For use with Github**

```console
export TFC_TOKEN="" \
       GITHUB_TOKEN=""

helm install tfbuddy charts/tfbuddy \
  --set secrets.env.TFC_TOKEN="${TFC_TOKEN}" \
  --set secrets.env.GITHUB_TOKEN="${GITHUB_TOKEN}" \
  --dependency-update
```

**For use with Gitlab**

```console
export TFC_TOKEN="" \
       GITLAB_TOKEN="" \

helm install tfbuddy charts/tfbuddy \
  --set secrets.env.TFC_TOKEN="${TFC_TOKEN}" \
  --set secrets.env.GITLAB_TOKEN="${GITLAB_TOKEN}" \
  --dependency-update
```

The default helm values can be found [here](https://github.com/zapier/tfbuddy/blob/main/charts/tfbuddy/values.yaml).

<!-- BEGIN GENERATED CONFIGURATION -->
## Configuration

`tfbuddy` can be configured to meet your specific setup through environment variables or flags.

The full list of supported environment variables and flags is described below:

|Env Var|Flag|Description|Default Value|
|---|---|---|---|
|`TFBUDDY_LOG_LEVEL`|`--log-level, -v`|Set the log output level (info, debug, trace)|`info`|
|`TFBUDDY_DEV_MODE`|`--dev-mode`|Enable developer-friendly console logging output.|`false`|
|`TFBUDDY_OTEL_ENABLED`|`--otel-enabled`|Enable OpenTelemetry export for TFBuddy.|`false`|
|`TFBUDDY_OTEL_COLLECTOR_HOST`|`--otel-collector-host`|OpenTelemetry collector host.||
|`TFBUDDY_OTEL_COLLECTOR_PORT`|`--otel-collector-port`|OpenTelemetry collector port.||
|`TFBUDDY_GITLAB_HOOK_SECRET_KEY`|`--gitlab-hook-secret-key`|Secret key used to validate incoming GitLab webhooks.||
|`TFBUDDY_GITHUB_HOOK_SECRET_KEY`|`--github-hook-secret-key`|Secret key used to validate incoming GitHub webhooks.||
|`TFBUDDY_DEFAULT_TFC_ORGANIZATION`|`--default-tfc-organization`|Default Terraform Cloud organization for workspaces that omit one in .tfbuddy.yaml.||
|`TFBUDDY_WORKSPACE_ALLOW_LIST`|`--workspace-allow-list`|Comma-separated workspace allow list. Entries without an organization use the default Terraform Cloud organization.||
|`TFBUDDY_WORKSPACE_DENY_LIST`|`--workspace-deny-list`|Comma-separated workspace deny list. Entries without an organization use the default Terraform Cloud organization.||
|`TFBUDDY_ALLOW_AUTO_MERGE`|`--allow-auto-merge`|Globally enable or disable TFBuddy-managed auto-merge.|`true`|
|`TFBUDDY_FAIL_CI_ON_SENTINEL_SOFT_FAIL`|`--fail-ci-on-sentinel-soft-fail`|Mark CI as failed when Terraform policy checks soft-fail.|`false`|
|`TFBUDDY_DELETE_OLD_COMMENTS`|`--delete-old-comments`|Delete older bot comments for the same workspace and action after posting a newer one.|`false`|
|`TFBUDDY_NATS_SERVICE_URL`|`--nats-service-url`|NATS connection URL. When empty, TFBuddy falls back to the NATS client default.||
|`TFBUDDY_GITLAB_PROJECT_ALLOW_LIST`|`--gitlab-project-allow-list`|Comma-separated GitLab project allow list prefixes.||
|`TFBUDDY_PROJECT_ALLOW_LIST`|`--project-allow-list`|Deprecated comma-separated GitLab project allow list prefixes.||
|`TFBUDDY_GITHUB_REPO_ALLOW_LIST`|`--github-repo-allow-list`|Comma-separated GitHub repository allow list prefixes.||
|`TFBUDDY_GITHUB_CLONE_DEPTH`|`--github-clone-depth`|Git clone depth to use for GitHub merge request checkouts. Zero means full history.|`0`|
|`TFBUDDY_GITLAB_CLONE_DEPTH`|`--gitlab-clone-depth`|Git clone depth to use for GitLab merge request checkouts. Zero means full history.|`0`|
|`TFBUDDY_TFC_RATE_LIMIT_RPS`|`--tfc-rate-limit-rps`|Client-side rate limit (requests per second) for the Terraform Cloud API. Tuned to match TFC's documented per-token limit and prevent 429s when many workspaces are triggered concurrently.|`30`|
|`TFBUDDY_TFC_RATE_LIMIT_BURST`|`--tfc-rate-limit-burst`|Burst capacity for the TFC API token-bucket rate limiter.|`30`|
|`TFBUDDY_JETSTREAM_DEDUP_WINDOW`|`--jetstream-dedup-window`|Window during which JetStream remembers a Nats-Msg-Id to dedupe republishes. Applied to the RUN_EVENTS stream. Accepts a Go duration string (e.g. 30m, 1h).|`30m0s`|
|`TFBUDDY_REQUIRE_PIPELINE_SUCCESS`|`--require-pipeline-success`|Refuse `tfc apply` while the merge request pipeline for the commit has a job that has not succeeded. Only takes effect for GitLab projects that also set `only_allow_merge_if_pipeline_succeeds`. TFBuddy's own TFC/* commit statuses are ignored, so a pending apply status does not block itself.|`false`|
|`TFBUDDY_BLOCK_APPLY_ON_DRAFT`|`--block-apply-on-draft`|Refuse `tfc apply` while the merge request is a Draft. A Draft cannot be merged, so an apply on one leaves live infrastructure ahead of the target branch. `tfc plan` is still allowed.|`false`|
|`TFBUDDY_STATUS_TRIGGER_WAIT`|`--status-trigger-wait`|How long `tfc status` waits for TFBuddy to publish a commit status for the pipeline's commit before failing the job. Accepts a Go duration string (e.g. 5m).|`5m0s`|
|`TFBUDDY_SKIP_AUTO_PLAN_LABELS`|`--skip-auto-plan-labels`|Comma-separated GitLab merge request labels (case-insensitive). When a merge request carries any of these labels, TFBuddy skips automatic `tfc plan` triggering from GitLab webhook events (open, reopen, and new commits pushed), but still discovers every affected workspace and posts a pending TFC/plan/<workspace> and TFC/apply/<workspace> commit status for each, without creating a Terraform Cloud run. Does not affect `tfc plan`/`tfc apply` run from an MR comment, and does not block cleanup when the MR is merged or closed.||
|`TFBUDDY_RUN_REPO_ALLOW_LIST`|`--run-repo-allow-list`|Comma-separated repositories TFBuddy plans and applies: GitLab project paths (`group/project`) or GitHub repository names (`owner/repo`), compared without regard to case. An entry that ends in `/` matches every repository under that group. A merge request in any other repository gets no Terraform Cloud runs and no pending `TFC/*` commit statuses: the workspaces it changes are marked skipped, `tfc` commands on it do nothing, and TFBuddy posts the `TFBUDDY_REPO_NOT_ALLOWED_MESSAGE` comment on it once, on the first `tfc` command or push that changes a workspace. Merging or closing it still releases the workspace locks it holds. When empty, TFBuddy plans and applies every repository it accepts webhooks from.||
|`TFBUDDY_REPO_NOT_ALLOWED_MESSAGE`|`--repo-not-allowed-message`|Markdown comment TFBuddy posts once on each merge request in a repository that is not on `TFBUDDY_RUN_REPO_ALLOW_LIST`. `{repo}` is replaced with the repository's path. Use it to say where Terraform should live instead and who can help.|`:no_entry: TFBuddy won't plan or apply {repo}, because this repository is not on its list of repositories to run Terraform for. Ask the team that runs TFBuddy for help.`|
|`TFBUDDY_COST_ESTIMATE_MIN_DELTA`|`--cost-estimate-min-delta`|Show the Terraform Cloud cost estimate in the plan comment when a plan changes the estimated monthly cost by at least this many US dollars, up or down. 0 turns it off. Needs cost estimation enabled for the Terraform Cloud organization.|`10`|
|`TFBUDDY_RUNNER_ENABLED`|`--runner-enabled`|Proof of concept. Plan and apply the workspaces whose root declares `backend "s3"` in a GitLab CI pipeline instead of Terraform Cloud. See Runner mode.|`false`|
|`TFBUDDY_RUNNER_WORKSPACES`|`--runner-workspaces`|Comma-separated workspaces runner mode may take over; empty or `*` means every workspace. Entries without an organization use the default Terraform Cloud organization.||
|`TFBUDDY_RUNNER_PIPELINE_TIMEOUT`|`--runner-pipeline-timeout`|How long a runner pipeline may take before TFBuddy reports the run as errored. TFBuddy does not cancel it.|`1h0m0s`|
|`TFBUDDY_RUNNER_APPLY_GITLAB_TOKEN`|`--runner-apply-gitlab-token`|GitLab token of a separate identity that runner mode uses only to create the pipelines that run `terraform apply`. Plans, notes and statuses use `GITLAB_TOKEN`. When it is empty or belongs to TFBuddy's own user, every runner apply is refused.||
|`TFBUDDY_RUNNER_GUARDED_PATHS`|`--runner-guarded-paths`|Comma-separated paths whose change keeps runner mode from planning or applying a merge request until the GitLab code owner rules covering them are approved at its head. A merge request whose branch is behind the default branch on one of them waits for a rebase too. `dir/**` is everything under dir. Empty means `.gitlab-ci.yml,.gitlab/**,scripts/tfr/**,ci/**,cells/**`.||
|`TFBUDDY_RUNNER_GUARDED_REPOS`|`--runner-guarded-repos`|Comma-separated GitLab project paths (`group/project`, compared without regard to case) whose runner plans also wait until the merge request is approved at its head, by GitLab's verdict on all of its approval rules. Runner applies always need that. Runner plans and applies in every repository need a merge request into the default branch. Merge requests in other repositories plan before they are approved.||
|`TFBUDDY_RUNNER_MIN_TERRAFORM_VERSION`|`--runner-min-terraform-version`|Oldest Terraform a runner job may select. A workspace root pinned below it, or with no exact pin, keeps the job's default image. Must be an exact x.y.z.|`1.10.0`|
|`TFBUDDY_RUNNER_APPROVAL_SYNC_WAIT`|`--runner-approval-sync-wait`|How long the approval check of a repository in `TFBUDDY_RUNNER_GUARDED_REPOS` waits for GitLab to finish syncing approvals after a push. For up to about 15 seconds after a push GitLab reports the merge request as not approved (`detailed_merge_status` `approvals_syncing`), even when the push keeps the approvals. While GitLab reports that or another transient state (`checking`, `unchecked`, `preparing`), TFBuddy reads the approval and the head again with backoff, and refuses only once GitLab has settled or this time is up. 0 doesn't wait. At most 2m.|`30s`|
<!-- END GENERATED CONFIGURATION -->

For sensitive environment variables use `secrets.envs` which can contain a list of key/value pairs
```yaml
secrets:
  create: true
  name: tfbuddy
  # envs can be used for writing sensitive environment variables
  # to the secret resource. These should be passed into the
  # deployment as arguments.
  # envs: []
```

An ingress resource is provided for setting external access.
```yaml
ingress:
  create: true
  annotations:
    kubernetes.io/ingress.class: nginx-external
    nginx.ingress.kubernetes.io/force-ssl-redirect: "true"
    nginx.ingress.kubernetes.io/ssl-redirect: "true"
  hosts:
    - host: tfbuddy.example.com
      paths:
        - path: /hooks/
          pathType: Prefix
```

For `nats` helm specific configurations go [here](https://github.com/nats-io/k8s/tree/main/helm/charts/nats#jetstream)

##### Requiring a green pipeline before apply

Set `TFBUDDY_REQUIRE_PIPELINE_SUCCESS=true` to make TFBuddy refuse `tfc apply`
while CI for the merge request commit has not succeeded. This works the same way
as the existing approval and merge-conflict checks: TFBuddy posts the reason as a
merge request comment and does not start a Terraform Cloud run.

The gate only applies to GitLab projects that have **Settings > Merge requests >
Pipelines must succeed** turned on (`only_allow_merge_if_pipeline_succeeds` in
the API). GitLab already records whether a red pipeline should stop a merge, so
TFBuddy reads that setting instead of asking projects to opt in twice. Projects
that leave it off are never gated, whatever `TFBUDDY_REQUIRE_PIPELINE_SUCCESS`
is set to.

TFBuddy looks at the individual job statuses in the merge request pipeline for
the commit, not the pipeline's overall status. It has to, because TFBuddy
publishes its own `TFC/<action>/<workspace>` commit statuses into that same
pipeline, and `TFC/apply/<workspace>` is pending exactly when an apply is due. A
check on the pipeline's overall status would therefore block every apply.

Every outstanding job is named in the comment, not just the first, so all of
them must be green before the apply is accepted:

> :no_entry: Apply failed. All jobs in [pipeline 900](https://gitlab.com/acme/infra/-/pipelines/900) (running) must succeed before apply. Still waiting on: lint (failed), unit (running).

These jobs never block an apply:

* TFBuddy's own `TFC/*` statuses.
* Jobs marked `allow_failure: true`.
* Jobs in the `success`, `skipped`, or `manual` states.
* Jobs belonging to a different pipeline for the same commit.

If the commit has no pipeline other than the external one GitLab creates for
TFBuddy's own statuses, there is no CI to wait on and the apply proceeds.

This setting applies to GitLab only. The GitHub path is unaffected.

##### Refusing apply on a Draft

Set `TFBUDDY_BLOCK_APPLY_ON_DRAFT=true` to make TFBuddy refuse `tfc apply` on a
Draft merge request. GitLab will not merge a Draft, so an apply on one leaves
live infrastructure ahead of the target branch, and TFBuddy cannot merge it after
the apply succeeds. Like the approval and merge-conflict checks, TFBuddy posts
the reason as a merge request comment and does not start a Terraform Cloud run:

> :no_entry: Apply blocked: this MR is a Draft. Mark it ready, then run `tfc apply` again — TFBuddy merges it as soon as the apply succeeds.

`tfc plan`, `tfc lock`, and `tfc unlock` still work on a Draft, and there is no
per-comment override. TFBuddy reads the Draft state from the API when the
comment is processed, so marking the MR ready and commenting again is enough.

The setting also covers GitHub, where the same check refuses `tfc apply` on a
Draft pull request and asks for it to be marked ready for review.

##### Skipping automatic plan by label

Set `TFBUDDY_SKIP_AUTO_PLAN_LABELS` to a comma-separated list of GitLab merge
request labels (e.g. `TFBUDDY_SKIP_AUTO_PLAN_LABELS=do-not-plan,wip`) to make
TFBuddy skip the automatic `tfc plan` it would otherwise trigger when a merge
request is opened, reopened, or pushed to. The match is case-insensitive and
checks against any label on the merge request.

This only affects plans TFBuddy triggers on its own from a GitLab webhook.
Running `tfc plan` or `tfc apply` from an MR comment still works regardless of
labels, and cleanup when the MR is merged or closed (releasing locks, etc.)
still runs. This setting applies to GitLab only; it has no effect on GitHub
pull requests.

When a plan is skipped this way, TFBuddy still discovers every workspace the
merge request would have affected (the same discovery `tfc plan` uses) and
posts a `TFC/plan/<workspace>` and `TFC/apply/<workspace>` commit status, in
the `pending` state, for each one — without cloning the repository or
creating a Terraform Cloud run. This matters for merge requests that touch
many workspaces at once: without a per-workspace status, a newly-added
workspace could merge in having never been planned or applied at all. A
workspace already excluded by the allow/deny list still gets its usual
`skipped` status instead.

These pending statuses satisfy a step that waits for any `TFC/*` status
(such as the `tfc status` CI job behind `TFBUDDY_STATUS_TRIGGER_WAIT` above),
but — unlike a real plan/apply — they are never resolved to success or
failure, since no run actually exists to report on. If the GitLab project
also has **Pipelines must succeed** enabled, a pending status that never
resolves can block the merge request from merging; plan carefully before
combining the two.

##### Pushes that change no workspace

When a push to an open GitLab merge request changes no workspace, TFBuddy has
nothing to plan. It posts one `TFC/no-workspaces` commit status, in the
`success` state, on the commit's CI pipeline, so the `tfc status` CI job sees
that TFBuddy got the push instead of waiting out `TFBUDDY_STATUS_TRIGGER_WAIT`
and reporting a missed webhook. A push whose webhook never arrives still gets no
status, and the job still fails it.

TFBuddy only posts it after discovery has read `.tfbuddy.yaml` and finished
without an error. It posts nothing when `.tfbuddy.yaml` is missing or can't be
parsed, when discovery fails, for a merge request that is closed or merged, or
for a `tfc` command. Runner plans are refused per workspace, so a refused commit
always has a workspace and never gets it.

Discovery reads the merge request's current diff and source branch, not the
pushed commit. So TFBuddy also posts nothing unless the merge request's head is
that commit both before and after discovery: when a later push has moved it,
discovery read the later push, and the earlier commit keeps failing the job if
it needed a plan. The read after discovery must also still show the merge
request open.

The status never stands in for a plan or an apply. It has no workspace in its
name, so it never replaces a `TFC/<action>/<workspace>` status, and the
`TFBUDDY_REQUIRE_PIPELINE_SUCCESS` gate ignores it like every `TFC/*` status.
TFBuddy waits up to 30 seconds for GitLab to create the commit's CI pipeline,
and posts nothing if there is none: GitLab would otherwise put the status on a
pipeline of its own, and on a commit with no CI that pipeline could pass
**Pipelines must succeed** by itself. TFBuddy's own runner pipelines don't count
as CI here: like the apply gate, it skips a pipeline created through the API
whose `tfr:plan` or `tfr:apply` job ran.

##### .tfbuddy.yaml

To use TF Buddy in a given repo, place a file named `.tfbuddy.yaml` in its root, with contents similar to this:

```yaml
workspaces:
    # The actual name of the TFC workspace you want to control with TF Buddy
  - name: team_name_prod
    # The main directory (relative to this file) to monitor for changes
    dir: terraform/production/
    # Any additional directories (relative to this file) to monitor for changes
    triggerDirs:
      - terraform/production/**
    # Additional configuration, with a separate TFC workspace and directories
  - name: team_name_staging
    dir: terraform/staging/
    triggerDirs:
      - terraform/staging/**/*.tf
      - terraform/staging/{foo,bar}/**
      - terraform/staging/**/[^0-9]*
    # For GitLab, merge the MR once every affected workspace has completed a
    # successful, non-targeted apply for the current commit. This is enabled by
    # default, and can be disabled globally with TFBUDDY_ALLOW_AUTO_MERGE=false.
    autoMerge: true
```

TF Buddy uses [doublestar](https://github.com/bmatcuk/doublestar#about) for its path matching. In the example above, the following directories/files would be watched:

* `terraform/$ENV` - anything that is a direct child of `terraform/production` or `terraform/staging`
* `terraform/production/**` - anything that has `terraform/production` as an ancestor
* `terraform/staging/**/*.tf` - any Terraform files that have `terraform/staging` as an ancestor
* `terraform/staging/{foo,bar}/**` - anything that has `terraform/staging/foo` or `terraform/staging/bar` as an ancestor
* `terraform/staging/**/[^0-9]*` - anything that has `terraform/staging` as an ancestor and does _not_ start with an integer

##### Discovering workspaces from the directory layout

When workspace names follow the directory layout, a `discover` rule can stand in
for one entry per workspace. A repo with one workspace per
`services/<service>/<env>/<cell>/` directory needs only this:

```yaml
discover:
    # Every directory matching dir is a workspace. Each `*` matches exactly one
    # directory name; there is no `**` here.
  - dir: services/*/*/*/
    # Directories that dir matches but that are not workspaces.
    exclude:
      - services/*/*/files
    # {1}, {2}, {3} are the names the first, second and third `*` matched.
    # The name must use every `*`, so that two directories never share a name.
    name: services-{1}-{2}-{3}
    triggerDirs:
      - services/{1}/{2}
      - services/{1}/{2}/files/**
    # organization, mode and autoMerge work as they do for a workspace entry.
workspaces:
  - name: workspaces-root
    dir: workspaces/
```

With this rule, `services/api/staging/main-us-west-2/` is the workspace
`services-api-staging-main-us-west-2`, planned when an MR changes a file in that
directory, in `services/api/staging/`, or under `services/api/staging/files/`.

* Workspaces are found on the MR's source branch, so a new directory is planned
  in the MR that adds it, and a deleted one is no longer planned. When an MR is
  merged or closed, TF Buddy also looks on the target branch to release its
  locks, since the source branch may already be deleted.
* As with explicit entries, a change in a directory whose path ends with a
  workspace's `dir` also triggers it: `archive/services/api/staging/main-us-west-2/`
  triggers `services-api-staging-main-us-west-2`.
* TF Buddy only lists the directories an MR's changes can reach; for the rule
  above, that is one listing per `services/<service>/<env>/` changed. A
  `tfc plan -w <name>` for a workspace the MR does not touch lists everything
  the rule matches.
* An entry under `workspaces` takes precedence over a discovered workspace with
  the same name or `dir`, which is how to name one directory differently.
* If two rules give one directory different workspaces (a different name or
  organization), the run fails; exclude the directory from one rule. Rules
  that give it the same workspace combine their `triggerDirs`, and must agree
  on `mode` and `autoMerge`.
* If two directories produce the same workspace name, the run fails rather than
  pointing both at one workspace; add an explicit entry for one of them. With
  `services-{1}-{2}`, for example, `services/a-b/c/` and `services/a/b-c/` both
  produce `services-a-b-c`. TF Buddy checks for this even when the MR only
  touches one of them, by looking up every other directory that could produce
  each discovered name, so names with many separators cost a few more listings.
* YAML treats `{` as syntax at the start of a value and anywhere inside a
  `[a, b]` list, so quote such values (`name: "{1}-{2}"`) or use block lists
  as above.

### GitLab auto-merge

TFBuddy records the complete set of workspaces affected by each GitLab MR commit.
It requests GitLab auto-merge only after the latest non-targeted apply run for
every workspace succeeds. The merge request is pinned to that commit SHA, and
GitLab still enforces approvals, conflicts, and required pipeline checks.

Every affected workspace must use `mode: apply-before-merge` and have
`autoMerge: true`. If any affected workspace disables auto-merge, TFBuddy will
not auto-merge that commit. Targeted applies never satisfy the aggregate.

### Workspace locks

`tfc apply` locks the workspace for its merge request by tagging it
`tfbuddylock-<MR number>`. Until that MR merges or closes, TFBuddy refuses
applies to the workspace from any other MR. TFBuddy removes the tag when the MR
merges or closes; if that was missed, the next apply from another MR removes it
(by exact name) after checking that the MR has merged or closed. Every other
MR's tag on the workspace is checked this way, not just the first one.

#### Locks held by automation

Automation that applies through the Terraform Cloud API rather than an MR can
hold the same lock, so that TFBuddy and the automation never apply one
workspace at the same time. Its tag is `tfbuddylock-<holder>`, where `<holder>`
starts with a letter and uses only lowercase letters, digits, `-`, `_` and `:`.
Make the holder unique to each attempt, for example by including the workflow
run ID (`tfbuddylock-selfserve-payments-api-run-8f2c`), so that one attempt
removing its tag can never unlock the workspace under another attempt.

While such a tag is on a workspace, TFBuddy refuses `tfc apply` and names the
holder in the MR. It never removes the tag itself, because no MR state says when
it is stale; `tfc unlock -w <workspace>` clears every `tfbuddylock-*` tag on the
workspace, including this one, if a holder fails without releasing it.

Tags are not an atomic lock, so a holder acquires it in this order:

1. List the workspace's tags matching `tfbuddylock`. If any lock tag other
   than its own is present, wait and retry.
2. Add its own `tfbuddylock-<holder>` tag.
3. List the tags again. If any lock tag other than its own is present, remove
   its own tag and retry later.
4. Run the plan and apply.
5. Remove its own tag by its exact name.

If either listing fails, treat the workspace as locked: do not apply, and if
the tag was added in step 2, remove it.

TFBuddy follows the same order: after adding its tag it lists the tags again
and backs off if any lock other than its own is present. It also refuses the
apply when it cannot list the tags. Backing off keeps the MR's tag, because
every apply attempt for an MR shares that tag and another attempt may already
be running under it. The MR therefore holds the workspace until it merges or
closes, as after any apply. If two MRs collide this way, both stay locked until
one of them runs `tfc unlock -w <workspace>`.

### Runner mode (proof of concept)

Off by default, GitLab only. For workspaces whose root declares
`backend "s3"` (all of them, unless `TFBUDDY_RUNNER_WORKSPACES` names some),
TFBuddy plans and applies in a GitLab CI pipeline it creates in
the merge request's project, instead of in Terraform Cloud. The plan note,
the `tfc apply` checks and auto-merge work as usual; commit statuses are named
`TFR/<action>/<workspace>`, and `tfc apply` locks the workspace in the
`RUNNER_LOCKS` NATS bucket until the merge request merges or closes. A
Terraform Cloud `tfc apply` is refused while another open merge request holds
that lock, so a workspace being moved between backends isn't applied from both;
TFBuddy doesn't read Terraform Cloud locks for a runner apply, which must work
while Terraform Cloud is down. A runner plan waiting for its job gets a pending `TFR/plan` status. On a merge request
with a skip-plan label, a runner workspace gets only a pending `TFR/plan`
status: a plan with changes then asks for the apply as usual. Turning runner
mode off starts nothing new in it, but runs that already started are still
reported and their `tfr/apply/` branches deleted.

TFBuddy reads each root's backend at the merge request's commit, starting with
`terraform.tf`. It stops at the first `cloud` block or non-S3 backend, so a
file it can't read doesn't keep that root from Terraform Cloud. If it can't
tell the backend, or the pipeline doesn't produce a valid summary, it reports a
failure and never falls back to Terraform Cloud.

Runner plans and applies run only for merge requests into the project's
default branch, read from GitLab. TFBuddy finds the runner files a merge
request changes in its diff against its target branch, and approval rules
usually cover only the default branch. A merge request into another branch,
such as one stacked on a feature branch that changes the CI configuration,
would show none of that branch's changes, so it gets a failed `TFR/` status
that says why instead of a pipeline. Retarget it to the default branch (after
merging its target branch, if it shouldn't carry that branch's changes), then
comment `tfc plan`. TFBuddy checks the target again after reading the files and
approvals. Terraform Cloud workspaces in the same merge request plan as before.

A runner pipeline only ever runs the commit TFBuddy was asked to run:

- A plan runs on the merge request's source branch, and only while that branch
  is still at the commit.
- An apply runs only while the merge request targets the project's default
  branch, is approved, and its head is the commit `tfc apply` was run on.
  TFBuddy reads these from GitLab right before it creates the pipeline, on a
  branch it creates at that commit
  (`tfr/apply/<mr>-<sha>-<random>`) and deletes once the apply job finishes.
  This relies on the project resetting approvals when commits are pushed.
- A pipeline GitLab creates on any other commit is canceled, and the run fails.

In a repository listed in `TFBUDDY_RUNNER_GUARDED_REPOS`, runner plans also
wait for the merge request to be approved at its head, as an apply does.
TFBuddy doesn't plan on approval by itself: comment `tfc plan` once it is
approved.

For up to about 15 seconds after a push, GitLab reports a merge request as not
approved while it decides which approvals the new diff keeps
(`detailed_merge_status` `approvals_syncing`); a push that doesn't change the
diff, such as a clean rebase, keeps them. So when GitLab says "not approved"
while it is still syncing approvals or checking the merge request, TFBuddy
reads the approval and the head again with backoff, for up to
`TFBUDDY_RUNNER_APPROVAL_SYNC_WAIT`. It plans only once GitLab itself says
approved at an unchanged head, and refuses once GitLab has settled on "not
approved". If GitLab is still syncing when the wait is up, the refusal says so.

When a merge request changes a file in `TFBUDDY_RUNNER_GUARDED_PATHS` (the CI
configuration, the tfr scripts and what they read), TFBuddy runs no runner plan
or apply for it until every GitLab code owner rule covering those files has an
approval at the merge request's head. It reads the rules from GitLab's approval
state, so CODEOWNERS on the target branch must name owners for every guarded
path, or merge requests that change it are refused.

A runner pipeline runs the branch's own copies of those files, but a merge
request's diff shows only what its branch changed after its merge base. So
TFBuddy also compares the default branch's head with the merge base. When the
default branch has changed a guarded file since then, a branch cut before a
change to the CI configuration would run the old configuration, so TFBuddy runs
no runner plan or apply until the merge request is rebased onto the default
branch, or a code owner rule of the merge request that names that file (not a
catch-all) is approved at its head. GitLab makes code owner rules only for the
files a merge request's diff changes, so in practice the branch must be
rebased. If GitLab reports that it compared only part of the files
(`compare_timeout`), TFBuddy refuses and asks for a rebase.

#### Settings

| Setting | Meaning |
|---|---|
| `TFBUDDY_RUNNER_ENABLED` | `true` turns runner mode on. Default `false`. |
| `TFBUDDY_RUNNER_WORKSPACES` | Workspaces runner mode may take over (`name` or `org/name`). Empty or `*` means every workspace with `backend "s3"`. |
| `TFBUDDY_RUNNER_PIPELINE_TIMEOUT` | When an unfinished pipeline is reported as errored. Default `60m`. TFBuddy doesn't cancel it. |
| `TFBUDDY_RUNNER_APPLY_GITLAB_TOKEN` | Token of a separate GitLab identity, used only to create the pipelines that run `terraform apply`. Without it, or if it belongs to TFBuddy's own user, every runner apply is refused. Set it from a secret. |
| `TFBUDDY_RUNNER_GUARDED_PATHS` | Paths (`dir/**` or a `path.Match` pattern) whose change needs code owner approval before runner pipelines run, and that a merge request's branch must not be behind the default branch on. Default `.gitlab-ci.yml,.gitlab/**,scripts/tfr/**,ci/**,cells/**`. |
| `TFBUDDY_RUNNER_GUARDED_REPOS` | GitLab projects whose runner plans also wait for the merge request's approval. Empty by default. |
| `TFBUDDY_RUNNER_APPROVAL_SYNC_WAIT` | How long those projects' approval check waits for GitLab to finish syncing approvals after a push. Default `30s`, at most `2m`; `0` doesn't wait. |

#### Turning it on

1. Add `tfr:plan` and `tfr:apply` jobs to the project's CI. TFBuddy creates the
   pipeline (a plan on the source branch, an apply on its `tfr/apply/` branch)
   with `TFR_ACTION` (`plan` or
   `apply`), `TFR_DIR`, `TFR_WORKSPACE`, `TFR_MR_IID` and `TFR_SHA`. These
   pipelines must run only the `tfr` jobs. The jobs must run only `TFR_SHA`,
   must not be `interruptible`, and must share one
   `resource_group` per workspace with `process_mode: oldest_first`.
2. Each job writes a `tfr-summary.json` artifact:

   ```json
   {
     "workspace": "services-example-staging-us-east-1",
     "action": "plan",
     "sha": "<TFR_SHA>",
     "status": "planned",
     "add": 1, "change": 0, "destroy": 0, "import": 1,
     "resources": [
       {"address": "aws_s3_bucket.logs", "action": "create"},
       {"address": "aws_s3_bucket.this", "action": "import"}
     ]
   }
   ```

   `status` is `planned` or `success` (`applied` or `success` for an apply).
   `resources` is optional: without it the note shows only the counts and
   links the pipeline. With it, resource actions are `create`, `update`,
   `delete`, `replace`, `import` and `forget`, and the counts must match the
   list (`add` = creates + replaces, `destroy` = deletes + replaces). No
   attribute values.

   A `removed` block with `lifecycle { destroy = false }` plans a forget: the
   apply drops the object from the state and leaves it in place. A summary
   whose plan forgets something adds a `"forget"` count, equal to its
   `forget` entries, and a forgotten address is listed only once. The note
   lists forgets apart from destroys, and a plan that only forgets still asks
   for an apply. A summary that forgets nothing can leave the count out.

   A job that fails can say why: it writes `"status": "errored"` and
   `"errors"`, a list of up to 20 messages, in place of the counts, and keeps
   the artifact with `artifacts: when: always`. TFBuddy shows the first 10 in
   a code block in the note. The run fails either way; without such a
   summary the note says the job failed and links the pipeline. Errors, like
   the rest of the summary, must not hold attribute values.
3. Create a GitLab identity used only for applies (a project access token or
   service account with the Developer role and `api` scope). Make it the only
   deployer of the protected environment `tfr:apply` uses, and bind the cloud
   apply credentials to its `user_id` claim, never to TFBuddy's own user.
   Plans, notes and statuses keep TFBuddy's own token, which also creates and
   deletes the `tfr/apply/` branches and cancels pipelines on the wrong commit.
4. Set the settings above and deploy TFBuddy.

Not supported: cost estimates, policy checks, `-t`/`-v`, `tfc lock`, GitHub,
merge requests from forks, and workspaces at the repository root.
