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
|`TFBUDDY_RUNNER_GUARDED_PATHS`|`--runner-guarded-paths`|Comma-separated paths whose change keeps runner mode from planning or applying a merge request until the GitLab code owner rules covering them are approved at its head. `dir/**` is everything under dir. Empty means `.gitlab-ci.yml,.gitlab/**,scripts/tfr/**,ci/**,cells/**`.||
|`TFBUDDY_RUNNER_GUARDED_REPOS`|`--runner-guarded-repos`|Comma-separated GitLab project paths (`group/project`, compared without regard to case) whose runner plans wait until the merge request targets the default branch and is approved at its head, by GitLab's verdict on all of its approval rules. Runner applies always need both. Merge requests in other repositories plan before they are approved.||
|`TFBUDDY_RUNNER_MIN_TERRAFORM_VERSION`|`--runner-min-terraform-version`|Oldest Terraform a runner job may select. A workspace root pinned below it, or with no exact pin, keeps the job's default image. Must be an exact x.y.z.|`1.10.0`|
|`TFBUDDY_RUNNER_APPROVAL_SYNC_WAIT`|`--runner-approval-sync-wait`|How long the approval check of a repository in `TFBUDDY_RUNNER_GUARDED_REPOS` waits for GitLab to finish syncing approvals after a push. For up to about 15 seconds after a push GitLab reports the merge request as not approved (`detailed_merge_status` `approvals_syncing`), even when the push keeps the approvals. While GitLab reports that or another transient state (`checking`, `unchecked`, `preparing`), TFBuddy reads the approval and the head again with backoff, and refuses only once GitLab has settled or this time is up. 0 doesn't wait. At most 2m.|`30s`|
|`TFBUDDY_AUTO_MODE_ENABLED`|`--auto-mode-enabled`|Proof of concept, runner mode only. Merge requests whose author is listed under `autoMode` in the default branch's .tfbuddy.yaml run their runner pipelines with their change class in `TFR_CLASS`, and are applied through the runner apply path of `tfc apply` once they are approved at their head, or merged when no plan has changes. Needs `TFBUDDY_RUNNER_ENABLED`. When either is off, those merge requests take Manual Mode, the normal `tfc apply` flow. See Auto Mode.|`false`|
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

In a repository listed in `TFBUDDY_RUNNER_GUARDED_REPOS`, runner plans
wait for the merge request to target the default branch and be approved at its
head, the same checks an apply makes. TFBuddy doesn't plan on approval by
itself: comment `tfc plan` once it is approved.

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

#### Settings

| Setting | Meaning |
|---|---|
| `TFBUDDY_RUNNER_ENABLED` | `true` turns runner mode on. Default `false`. |
| `TFBUDDY_RUNNER_WORKSPACES` | Workspaces runner mode may take over (`name` or `org/name`). Empty or `*` means every workspace with `backend "s3"`. |
| `TFBUDDY_RUNNER_PIPELINE_TIMEOUT` | When an unfinished pipeline is reported as errored. Default `60m`. TFBuddy doesn't cancel it. |
| `TFBUDDY_RUNNER_APPLY_GITLAB_TOKEN` | Token of a separate GitLab identity, used only to create the pipelines that run `terraform apply`. Without it, or if it belongs to TFBuddy's own user, every runner apply is refused. Set it from a secret. |
| `TFBUDDY_RUNNER_GUARDED_PATHS` | Paths (`dir/**` or a `path.Match` pattern) whose change needs code owner approval before runner pipelines run. Default `.gitlab-ci.yml,.gitlab/**,scripts/tfr/**,ci/**,cells/**`. |
| `TFBUDDY_RUNNER_GUARDED_REPOS` | GitLab projects whose runner plans wait for an approved merge request into the default branch. Empty by default. |
| `TFBUDDY_RUNNER_APPROVAL_SYNC_WAIT` | How long those projects' approval check waits for GitLab to finish syncing approvals after a push. Default `30s`, at most `2m`; `0` doesn't wait. |

#### Turning it on

1. Add `tfr:plan` and `tfr:apply` jobs to the project's CI. TFBuddy creates the
   pipeline (a plan on the source branch, an apply on its `tfr/apply/` branch)
   with `TFR_ACTION` (`plan` or
   `apply`), `TFR_DIR`, `TFR_WORKSPACE`, `TFR_MR_IID` and `TFR_SHA`, and, for
   an Auto Mode merge request only, `TFR_CLASS` (see Auto Mode). These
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

### Auto Mode: apply on approval (proof of concept)

Auto Mode is for automation, on GitLab and in runner mode only. An Auto Mode
merge request is applied automatically once it is approved, through the same
runner apply path as a `tfc apply` comment: the same runner lock, `tfr/apply/`
branch, apply identity and `TFR/*` statuses, then auto-merge. An Auto Mode
merge request whose plans have no changes has nothing to apply, and TFBuddy
merges it instead. Merge requests from people, and every merge request while
Auto Mode or runner mode is off, take Manual Mode: the normal flow, where
someone comments `tfc apply`.

Every runner pipeline of an Auto Mode merge request, plan and apply, gets its
change class as one more pipeline variable, `TFR_CLASS`. The `tfr` jobs pass
it to a mandatory class policy, which fails the job when the plan does more
than the class allows. Pipelines of Manual Mode merge requests get no
`TFR_CLASS`, so they get only the policies every job enforces.

In a repository that is not on `TFBUDDY_RUN_REPO_ALLOW_LIST`, Auto Mode does
nothing either: an approval starts no apply and TFBuddy plans nothing again,
as for any merge request there.

Turn it on with `TFBUDDY_RUNNER_ENABLED=true` and
`TFBUDDY_AUTO_MODE_ENABLED=true`, and list the automation users in the default
branch's `.tfbuddy.yaml`:

```yaml
autoMode:
  authors:
    # Matched against the merge request author from the GitLab API.
  - username: tags-bot
    # The git author and committer emails its commits carry.
    commitEmails: [tags-bot@example.com]
  - username: renovate-bot
    # Renovate's own commits, plus the commits of a fix job that pushes to
    # Renovate's MRs to fix module inputs after a bump.
    commitEmails: [bot@renovateapp.com, renovate-fix-bot@example.com]
  # Users whose approval is automatic, such as an approval bot. See
  # "Falling back to Manual Mode".
  automaticApprovers: [approver-bot]
  # CI jobs that must have succeeded before an approval applies the MR, such
  # as an AI review job.
  requiredJobs: ["<AI review job>"]
  # More directories, at any depth, that no Auto Mode MR may change, on top of
  # `.gitlab/` and `.gitlab-ci.yml`: for example, the directory that holds an
  # AI review's prompts.
  protectedDirs: [.ai-review]
  classes:
  - name: tags
    authors: [tags-bot]
    paths: ["services/*/*/*/tags.auto.tfvars.json"]
    # Workspace names. A class without workspaces matches no MR.
    workspaces: ["app-*"]
  - name: renovate-safe-plan
    authors: [renovate-bot]
    # Only Terraform files and lock files.
    paths: ["services/**/*.tf", "services/**/.terraform.lock.hcl", "workspaces/**/*.tf", "workspaces/**/.terraform.lock.hcl"]
    workspaces: ["app-*", "workspaces-app-*"]
    # The only Terraform changes the class takes: version bumps. See
    # "Terraform-aware classes".
    allowedChanges: ["module.*.source", "module.*.version", "terraform.required_providers.*.version"]
    # Files that must exist in the directory of every affected workspace.
    requiredFiles: [.terraform.lock.hcl]
```

* TFBuddy reads `autoMode` only from the project's **default** branch, and
  only for a merge request that targets the default branch, so a merge request
  can neither add its own author nor widen a class. A merge request into any
  other branch is a Manual Mode MR, whatever that branch's `.tfbuddy.yaml`
  says. An MR that fell back to Manual Mode (see below) and is then
  retargeted to another branch stays fallen back, so TFBuddy reads the
  default branch's `autoMode` for it to find the automatic approvers. The
  workspaces it plans still come from the source branch, as for any MR.
* A merge request runs in Auto Mode when its author, read from the GitLab API, is
  under `authors`. The note author and the commit author are never used.
* Its change class is the first class whose `authors` include the MR author,
  whose `paths` (doublestar globs) match every file the MR changes, and whose
  `workspaces` (doublestar globs over workspace names) match every
  workspace the MR affects, plus the one named by `tfc plan -w` or
  `tfc apply -w`. A class without `workspaces` matches no merge request, and
  neither does a merge request that affects no workspace. A merge
  request that fits no class falls back to Manual Mode, and so does one with any
  commit whose git author or committer email is not one of the author's
  `commitEmails`. Those emails are
  declared by whoever makes the commit, so this check is evidence, not proof:
  anyone who can push to the branch can claim them.
* Auto Mode runs only in runner mode, so every workspace the MR affects must
  run in runner mode: listed in `TFBUDDY_RUNNER_WORKSPACES` (or all of them)
  and with a root that declares `backend "s3"`. An MR that affects any other
  workspace falls back to Manual Mode, and that workspace plans where it
  always would. A workspace whose backend TFBuddy cannot read decides nothing:
  the event fails, as for any runner workspace, and the MR's mode is decided
  again on its next event.
* A class can also limit the Terraform changes it takes with
  `allowedChanges`, and the files its workspaces must have with
  `requiredFiles`; see "Terraform-aware classes" below. With
  `mergeOnly: true`, Auto Mode never applies it; see "Merge-only classes"
  below.
* Whatever the classes say, a merge request that changes any file under a
  `.gitlab/` directory or a directory listed in `protectedDirs`, or any file
  named `.gitlab-ci.yml` or `.tfbuddy.yaml`, at any depth, or any file in
  `TFBUDDY_RUNNER_GUARDED_PATHS`, is a Manual Mode MR. The CI files and the
  runner's files decide what CI runs, including the review jobs Auto Mode
  relies on and the class policy itself, which runs in the MR's own
  pipeline, so list the directories that configure those reviews in
  `protectedDirs`. `.tfbuddy.yaml`, which TFBuddy reads from the MR's own
  branch, maps the MR's files to workspaces and their organizations. Names
  under `protectedDirs` match case-insensitively.
* TFBuddy refuses to create an Auto Mode pipeline without a valid class, and
  a pipeline with a class for a Manual Mode MR: the runner checks both before
  it creates the pipeline. A class name uses only lowercase letters, digits
  and `-`.
* Runner mode only ever runs the commit TFBuddy was asked to run (see Runner
  mode). The class is decided from the MR's current changes, which are its
  head's, so TFBuddy also refuses an Auto Mode plan or apply of a commit that
  is no longer the head, such as one a delayed push event or comment asks
  for. A `tfc apply` of an Auto Mode author's MR that fell back to Manual Mode
  is refused for such a commit too, even after its author is removed from
  `authors`: the author is automation that may push again at any time.
* TFBuddy posts a `TFR/class` commit status on the head commit: pending while
  the plans run, and success once every affected workspace's plan pipeline
  has passed. When any plan pipeline failed (the class policy fails the job
  when it denies the plan), timed out, was canceled or wrote a summary TFBuddy
  refused, or a workspace the MR affects did not plan, the merge request
  falls back to Manual Mode, as below, and `TFR/class` becomes `skipped`.
  TFBuddy does not read the policy result itself: the job's outcome decides.
  TFBuddy records each plan's outcome, and whether a plan that passed has
  changes, in NATS (the `AUTO_MODE_CLASS_PLANS` key-value bucket) with
  compare-and-swap, so when the last plans finish together exactly one of
  them sees every outcome and sets the result. When an outcome or `TFR/class`
  cannot be written, or the MR's mode cannot be read, the event is handled
  again later, and a finished class whose `TFR/class` was not written is
  reported by that retry. A redelivered MR event keeps the plans its first
  delivery began; a new trigger for the same commit, such as a `tfc plan`
  comment, begins them again, and the pipelines and outcomes of the plans it
  replaced no longer count; a late redelivery of the replaced trigger leaves
  the newer plans alone.
* Once every plan has finished, TFBuddy posts one comment on the MR, and
  updates that same comment for later commits, with the class, the head SHA,
  each workspace's plan pipeline, its result and whether it has changes, and,
  for an MR in Manual Mode, why.

#### Terraform-aware classes

A class's `paths` say which files an MR may change, not how. A `.tf` edit
whose plan is empty, such as `lifecycle { ignore_changes = all }`, a removed
`prevent_destroy` or a new `data "external"`, changes nothing today but
weakens every later plan. `allowedChanges` closes that gap:

* For every `.tf` file the MR changes, TFBuddy parses its version at the
  MR's merge base and at the head commit, and compares them block by block
  and attribute by attribute. Expressions are compared token by token, so
  whitespace, line breaks and comments are not changes.
* An address is the block type and its labels, then each nested block's type
  and labels, then the attribute name and, for an object value with plain
  keys, the key, joined by dots: `module.vpc.version`,
  `resource.aws_s3_bucket.logs.lifecycle.prevent_destroy`, and
  `terraform.required_providers.aws.version` for the `version` of the `aws`
  entry in `required_providers`. Repeated blocks get an index, such as
  `ingress[1]`. In a pattern, `*` stands for one segment, or part of one.
* The MR fits the class only when every difference is a changed value of an
  attribute present at both commits, at an address one of the patterns
  matches. Anything else does not fit, and the MR falls back to Manual Mode
  with a reason that names the file and the address: an added, removed or
  relabelled block, an added or removed attribute, any other changed
  attribute, a new, deleted or renamed `.tf` file, a `.tf` file that does not
  parse, and any changed `.tf.json` file, which is not compared.
* Other files the class paths allow, such as lock files and `*.tfvars.json`,
  are not parsed, and fit by their path as before.
* `requiredFiles` are file names that must exist at the head commit in the
  directory of every workspace the MR affects, such as `.terraform.lock.hcl`
  for a class that bumps provider versions. A missing one does not fit
  either.
* TFBuddy reads the files through the GitLab API. For every class, with or
  without `allowedChanges`, it reads the MR's diff once per decision and uses
  it only when the diff's head is the commit it decides for. That one diff
  gives the MR's workspaces, the class path and guarded file checks, and the
  Terraform changes `allowedChanges` compares. A renamed file counts at its
  old path too, as in the MR's file list: moving a file out of `.gitlab/`
  changes `.gitlab/`. GitLab updates an MR's diff
  shortly after a push and serves the last commit's until then, so TFBuddy
  reads it again a few times within a few seconds. A diff that is still
  another commit's decides nothing: no plan runs, no status or fallback is
  recorded, and the event is handled again later.

These checks look at the MR's files. What its plan does is for the class
policy, which sees the plan.

#### Merge-only classes

A class with `mergeOnly: true` is one Auto Mode never applies. It suits
changes that should change nothing in live infrastructure, such as a
provider bump: when its plans show changes, a person should look.

```yaml
autoMode:
  classes:
  - name: renovate-safe-plan
    authors: [renovate-bot]
    paths: ["services/**/*.tf", "services/**/.terraform.lock.hcl"]
    workspaces: ["app-*"]
    mergeOnly: true
```

* Like the rest of `autoMode`, `mergeOnly` is read only from the default
  branch. A `mergeOnly` in the MR's own `.tfbuddy.yaml` is ignored, so an MR
  can neither make its class merge-only nor stop it being so.
* The class plans run as for any class. When every one of them passes
  without changes, an approval merges the MR without an apply, as in
  "Merging an MR without changes" below.
* A plan of the class that passes with changes puts the MR in Manual Mode,
  as a failed class plan does, with the reason "class `<name>` is merge-only,
  and the plan for `<workspace>` has changes". This holds for a later push
  too: an MR whose first commit planned without changes falls back once a
  push brings changes. TFBuddy records whether a run is merge-only when it
  starts the run, so the run's event can tell.
* An approval never starts an apply of the class. An approval of an MR whose
  recorded class plans have changes falls back to Manual Mode, in case the
  run event did not, for example because the class became merge-only after
  the plans ran. Once the MR has fallen back, an approval, or a redelivery of
  one, decides no class and starts nothing.
* A `tfc apply` comment on an MR of the class always takes the MR over, even
  when the Auto Mode gate passes (see "`tfc apply` on an Auto Mode MR"): the
  apply that follows is a Manual Mode apply, which needs a person's approval.
* If an Auto Mode apply of the class reaches the runner apply path anyway,
  for example because the config changed while an approval was handled, it
  runs nothing, and the MR falls back to Manual Mode.

#### Falling back to Manual Mode

Once an Auto Mode author's merge request falls back to Manual Mode, it stays in
Manual Mode until it merges. It falls back when:

* it fits no class: a commit fails the author check, a changed file is outside
  the class paths or is a denied path, a workspace is outside the class, or a
  workspace does not run in runner mode;
* a class check fails: a plan pipeline with `TFR_CLASS` does not pass, or a
  workspace does not plan, or a plan of a merge-only class has changes;
* an Auto Mode apply pipeline fails or is canceled, or TFBuddy cannot start
  it, for example because another MR holds a workspace's runner lock, the
  divergence check cannot run or the repository cannot be cloned. The apply
  job checks the class policy again before it applies anything, and TFBuddy
  does not tell a denied class from any other failure of the job. The runner
  has no policy override, so nobody applies past a failed class policy;
* an approval would merge an MR without changes (see below), but the target
  branch changed a workspace's paths since the MR's branch diverged;
* a person comments `tfc apply` while the Auto Mode gate does not pass, or
  on an MR of a merge-only class (see below): the person takes the MR over.

Every fallback takes the same path:

1. TFBuddy records the fallback for the merge request (project and IID) in
   NATS, in the `AUTO_MODE_MERGE_REQUESTS` key-value bucket, which has no TTL.
   It does not use a label, which anyone with Developer access can edit.
2. `TFR/class` becomes `skipped`, with the description `Manual Mode: <reason>`,
   on the commit that fell back, and every later plan of the MR does the
   same. `skipped` never passes the Auto Mode gate, and an approval bot that
   waits for `success` never approves the MR; unlike `failed`, it
   does not turn the pipeline red, so the Manual Mode MR can merge once it is
   applied. `TFR/class` is `failed` only when TFBuddy could not record the
   fallback, after retrying for a few seconds, or could not read it back. A
   fallback seen in a run event is then retried with the event.
3. The first fallback posts a comment that says why.
4. TFBuddy plans the head commit again without `TFR_CLASS`, so that a person
   reviews Manual Mode plans. The exceptions are a fallback decided while
   TFBuddy plans the commit (the MR fits no class), whose plan is already a
   Manual Mode plan, and a takeover by `tfc apply`, whose apply runs without
   `TFR_CLASS`. The plan never runs in the callback that saw the failure:
   TFBuddy publishes a merge request event of its own
   (`tfbuddy_manual_mode_replan`) to the hooks stream, and the merge request
   event worker plans the commit like a push, unless the MR is no longer open.
   When the MR has moved on to a newer head, TFBuddy plans that head instead:
   its push may have decided its mode before the fallback, even if it is
   still planning. A head its push already planned in Manual Mode is then
   planned twice. If the request cannot be published, the comment asks for a
   `tfc plan`.

From then on no pipeline of the merge request gets `TFR_CLASS`, whatever
later pushes, force-pushes or comments change, so the class policy does not
fail it again, and its approval starts no apply. A person approves it and
someone comments `tfc apply`, as for any Manual Mode MR. TFBuddy deletes the
record once the merge request merges. A closed merge request keeps it, so
reopening it does not bring Auto Mode back. If the record cannot be read,
TFBuddy runs nothing for the merge request rather than guess its mode.

Automation may have approved the MR before it fell back: an approval bot,
for example, may approve on a green `TFR/class` and, as a code owner of the
class files, its approval alone can satisfy GitLab's approval rules. So for a
fallen-back MR, TFBuddy refuses `tfc apply`, and says why, unless at least one
current approval comes from a user who is neither listed under
`automaticApprovers` nor an Auto Mode author. This holds even if the author is
later removed from `authors`; if the default branch no longer has an
`autoMode` section to tell automatic approvers apart, TFBuddy refuses the
apply:

```yaml
autoMode:
  automaticApprovers: [approver-bot]
```

#### Applying on approval

When GitLab sends the `approved` merge request event (the one sent once every
approval rule is satisfied), TFBuddy applies an Auto Mode merge request only when
all of these hold, and otherwise says why on the MR:

1. The MR is open, not a Draft and has no conflicts.
2. It is approved. Turn on GitLab's "reset approvals on push" in the repo, so
   that every push removes the approvals and an approval always covers the
   head commit.
3. Every `TFR/plan/<workspace>` status on the head commit is green, and
   `TFR/class` has passed. Only statuses that TFBuddy's own GitLab account
   posted count. Anyone with Developer access can post a status with any
   name, so a `TFR/plan/*` or `TFR/class` status from anyone else is ignored,
   and one of those names that only someone else posted blocks the apply.
   GitLab lists a name once for each pipeline of the commit it was posted on,
   for example a pending plan posted before the MR pipeline existed and its
   result posted on that pipeline later, so only TFBuddy's newest status of
   each name counts. The head commit's class plans recorded in NATS must also have finished
   and passed, with the class the apply would use: `TFR/class` is only what
   TFBuddy last wrote to GitLab, and a write that failed, or a late one from
   plans begun again since, can leave it green.
4. The head commit has a CI pipeline of this MR (a merge request pipeline)
   or, without one, of its source branch (a push pipeline), and every job in
   the newest one has succeeded, whatever `TFBUDDY_REQUIRE_PIPELINE_SUCCESS`
   says. No other pipeline of the commit counts: TFBuddy's own runner
   pipelines, which GitLab lists as created through the API, a pipeline of
   another MR or branch with the same commit, which reviews other changes,
   and one started by hand, through the API, a trigger or a schedule, which
   can carry variables a person set. As for `tfc apply`, a `manual` or
   `skipped` job, a job allowed to fail, and TFBuddy's own `TFR/*` statuses
   do not block. TFBuddy picks the pipeline before it reads the commit's
   statuses, so that they include its jobs. A failed or canceled pipeline
   never passes, even when none of its jobs blocks, and neither does one with
   no job statuses yet.
5. Every job listed under `autoMode.requiredJobs` is in that pipeline, and its
   latest run has succeeded. Here a `manual`, `skipped` or allowed-to-fail job
   does not count: a review job that never ran does not pass. TFBuddy reads
   the jobs from GitLab's pipeline jobs API, which lists only jobs the pipeline
   ran from its CI config, so a commit status posted with a job's name cannot
   stand in for one. A job in a child pipeline is not seen, and so blocks. With
   no `requiredJobs`, nothing beyond step 4 is required, so list the review
   jobs an automatic approver relies on, such as an AI review job:

   ```yaml
   autoMode:
     requiredJobs: ["<AI review job>"]
   ```
6. Auto-merge is on and every affected workspace has `autoMerge: true`, because
   Auto Mode must merge what it applies.

An `approved` event for a commit that is no longer the MR's head starts
nothing and posts nothing: the head's own approval sends its own event. The
apply reads the head again, and runs nothing if it has moved on.

An MR of a merge-only class is never applied on approval: it merges as in
"Merging an MR without changes", or falls back to Manual Mode (see
"Merge-only classes").

The apply then decides the MR's mode again, through the same code as a plan,
and runs nothing if the MR no longer runs in Auto Mode: an approval never
starts a Manual Mode apply. For Auto Mode, a divergence check that cannot run
blocks every workspace instead of posting a warning, and the MR falls back to
Manual Mode; for a plan, that is a failed class check. Then every affected workspace goes through the runner
apply path, exactly as for `tfc apply`: TFBuddy refuses it without a separate
apply identity, checks the code owners of guarded paths, takes the
workspace's runner lock, reads from GitLab that the MR targets the default
branch, is approved by GitLab's verdict on all of its approval rules and has
the commit as its head, creates the `tfr/apply/` branch at that commit, and
creates the `tfr:apply` pipeline with the apply identity and
`TFR_CLASS=<class>`. Once every workspace has applied, the MR merges through
GitLab auto-merge, pinned to that commit. An Auto Mode apply pipeline that
fails or is canceled, or that TFBuddy cannot start for a workspace, falls
back to Manual Mode, so a retry is a Manual Mode `tfc apply`, which needs a
person's approval. A canceled apply may have stopped part way through its
changes, and whoever canceled it stopped automation on purpose. Auto-merge
counts the applies of the newest apply command for each workspace. An
approval is one command, begun once: a redelivery of it begins nothing again,
so it never replaces the applies of a newer `tfc apply`.

An Auto Mode MR whose plans have changes in only some workspaces applies all
of its affected workspaces, as `tfc apply` does: a runner apply without
changes applies nothing, and auto-merge needs every affected workspace
applied.

#### Merging an MR without changes

A runner plan without changes posts no `TFR/apply/<workspace>` status, so an
Auto Mode MR whose class plans all passed without changes, such as a provider
bump that changes nothing, has nothing to apply. On its `approved` event,
after the same checks as above, TFBuddy merges it instead of starting apply
pipelines that would change nothing:

1. The head commit's recorded class plans must have finished, all passed,
   none with changes, for this class and exactly the MR's affected
   workspaces. Otherwise the approval applies as above, unless the class is
   merge-only: then nothing runs, and the MR falls back to Manual Mode.
2. The target branch must not have changed a workspace's paths since the MR's
   branch diverged. When it has, the plans without changes may be stale, so
   the MR falls back to Manual Mode and nothing merges.
3. The runner's apply check passes: the MR targets the default branch, GitLab
   says it is approved under all of its approval rules, and its head is the
   commit that was planned.
4. TFBuddy takes each affected workspace's runner lock for the MR, as an
   apply does, and holds it until the MR merges or closes. Another open MR
   that holds a lock may have applied changes it has not merged yet, and its
   divergence check has already run, so it would not see this merge. A lock
   held by another open MR, or by automation, refuses the merge. Nothing was
   applied, so the MR stays in Auto Mode: approve it again or comment
   `tfc apply` once the lock is released. A refused merge releases the locks
   it took, so it never holds a workspace another MR waits for. A lock the MR
   already held, from an apply, stays held, and so does one that another
   attempt of the MR, such as a `tfc apply` at the same time, relied on since
   the merge took it: each lock names the attempt that took it or last
   relied on it.
5. With every lock held, TFBuddy runs the divergence check of step 2 again:
   an MR that held a lock may have merged since the first check, and no other
   MR can apply these workspaces now. A change it finds, or a check that
   cannot run, releases the locks the merge took, and the MR falls back to
   Manual Mode.
6. Each workspace whose lock the merge took gets a `skipped`
   `TFR/apply/<workspace>` status, "nothing to apply". An earlier plan of the
   same commit with changes left a pending one, which a plan without changes
   does not clear, and it would hold the merge. A workspace whose lock the MR
   already held keeps its status: an apply of the MR may still run there. A
   status that cannot be written refuses the merge and releases the locks
   the merge took: approve it again. Another attempt of the MR, such as a
   `tfc apply` at the same time, marks a lock as its own before it starts
   its pipeline, and its apply may then be running. So the merge checks that
   every lock is still its own before it writes these statuses and again
   before it requests the merge. When one is not, the merge is refused, and
   that attempt merges the MR once it has applied.
7. Right after the last lock check, TFBuddy requests GitLab auto-merge
   pinned to that commit, so GitLab still enforces approvals, conflicts and
   required pipelines, and then posts a comment. A redelivery of the same approval merges nothing again. A merge
   GitLab refuses is reported on the MR and releases the locks the merge
   took: merge it by hand. A request that fails without an answer from
   GitLab keeps them, since GitLab may have scheduled the merge.

No pipeline runs. A `tfc apply` comment on such an MR is a person asking for
an apply, so it applies as usual, unless the class is merge-only: then the
person takes the MR over, as below.

#### `tfc apply` on an Auto Mode MR

A `tfc apply` comment on an Auto Mode merge request takes the same checks
after the usual ones for `tfc apply`. When they all hold, the apply runs in
Auto Mode, as on approval, with `TFR_CLASS`. When one does not, for example
because a review job failed or `TFR/class` did not pass, the person who
commented takes the MR over: it falls back to Manual Mode until it merges, and
the apply runs at once as a Manual Mode runner apply, without `TFR_CLASS`.
Like any fallen-back MR's, it needs an approval from a person, so a person can
always fix and apply what automation could not. On an MR of a merge-only
class the person always takes the MR over, whatever the checks say: Auto
Mode never applies that class. If TFBuddy cannot record the takeover,
nothing runs.

#### Known limits

* A transient error on a class plan or an Auto Mode apply, or a lock another
  MR or automation holds when an Auto Mode apply starts, puts the MR in
  Manual Mode for good. How long an Auto Mode apply should wait for a lock is
  not decided.
* In a repository listed in `TFBUDDY_RUNNER_GUARDED_REPOS`, runner plans wait
  for an approval, but an approval bot approves only after `TFR/class`
  passed, so every Auto Mode MR there falls back to Manual Mode. Do not turn
  on Auto Mode for such a repository.
* An MR whose changes trigger no workspace is not judged, so it gets no
  fallback either.
* A merge without changes is not counted in the auto-merge metrics as an
  auto-merge.
* Auto Mode does not run on Terraform Cloud: nothing passes the class there.
