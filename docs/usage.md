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
|`TFBUDDY_RUNNER_ENABLED`|`--runner-enabled`|Proof of concept, off by default. Plan and apply the workspaces on `TFBUDDY_RUNNER_WORKSPACES` whose root declares `backend "s3"` in a GitLab CI pipeline of the merge request's project instead of Terraform Cloud. When false, TFBuddy never reads a root's backend and every workspace runs in Terraform Cloud. See Runner mode.|`false`|
|`TFBUDDY_RUNNER_WORKSPACES`|`--runner-workspaces`|Comma-separated workspaces runner mode may take over, when `TFBUDDY_RUNNER_ENABLED` is true. Entries without an organization use the default Terraform Cloud organization. A listed workspace runs in a pipeline only while its root declares `backend "s3"`; otherwise it runs in Terraform Cloud as before.||
|`TFBUDDY_RUNNER_PIPELINE_TIMEOUT`|`--runner-pipeline-timeout`|How long a runner pipeline may take, from its creation, before TFBuddy reports the run as errored. TFBuddy does not cancel the pipeline. Accepts a Go duration string (e.g. 60m).|`1h0m0s`|
|`TFBUDDY_RUNNER_APPLY_GITLAB_TOKEN`|`--runner-apply-gitlab-token`|GitLab token of a separate, apply-only identity. Runner mode creates apply pipelines (`TFR_ACTION=apply`) with it, and only after the usual `tfc apply` checks pass; plan pipelines, notes and statuses keep TFBuddy's own token. When it is empty, or is TFBuddy's own token, runner mode refuses every `tfc apply` on a runner workspace and never uses TFBuddy's own token for one. Make this identity the only deployer of the protected environment the apply job uses. See Runner mode.||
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

Runner mode plans and applies a workspace in a GitLab CI pipeline of the merge
request's project instead of Terraform Cloud. TFBuddy never runs Terraform
itself: it creates the pipeline, waits for it, and reports the result the way
it reports a Terraform Cloud run. It is a proof of concept, off by default, and
GitLab only.

#### Turning it on

| Setting | Meaning |
|---|---|
| `TFBUDDY_RUNNER_ENABLED=true` | Turns runner mode on. When it is false (the default) TFBuddy behaves exactly as without it: it never reads a root's backend and creates no runner NATS bucket. |
| `TFBUDDY_RUNNER_WORKSPACES` | The workspaces runner mode may take over, for example `services-example-staging-us-east-1`. Entries without an organization use `TFBUDDY_DEFAULT_TFC_ORGANIZATION`. |
| `TFBUDDY_RUNNER_PIPELINE_TIMEOUT` | How long a pipeline may take before TFBuddy reports the run as errored (default `60m`). TFBuddy does not cancel it. |
| `TFBUDDY_RUNNER_APPLY_GITLAB_TOKEN` | The token of the apply identity (see below). Set it from a secret, never on the command line. Without it plans still run, and every `tfc apply` on a runner workspace is refused with a note. |

A listed workspace runs in runner mode only while its root directory declares
`backend "s3"` in a `terraform` block at the merge request's head commit.
TFBuddy reads the root's `.tf` and `.tf.json` files (not subdirectories) through
the GitLab API and follows Terraform's rules, including override files. A
`cloud` block, `backend "remote"`, any other backend, or no backend means
Terraform Cloud, as before. If the files cannot be read or parsed, or declare
more than one backend, TFBuddy runs nothing for that workspace and says why:
running it in Terraform Cloud after its state moved to S3 would use the old
state.

#### The apply identity

A pipeline TFBuddy creates runs the source branch's own CI configuration and
Terraform code, and every job in it can request an ID token that names the
GitLab user who created the pipeline. If plan and apply pipelines were created
by the same user, code in a merge request could use a plan pipeline's token to
get apply credentials before anyone approved it. So runner mode creates the two
with different GitLab identities:

* Plan pipelines, every read, notes and commit statuses use TFBuddy's own
  token (`GITLAB_TOKEN`).
* Apply pipelines (`TFR_ACTION=apply`) are created only with
  `TFBUDDY_RUNNER_APPLY_GITLAB_TOKEN`, and only after the `tfc apply` checks
  (Draft, approvals, conflicts, pipeline) pass. TFBuddy never falls back to its
  own token: when the apply token is empty, or is TFBuddy's own token, it
  refuses the apply before taking the lock and says so in the merge request.

To set it up:

1. Create a GitLab identity used for nothing else, for example a project access
   token or a service account in the project that runs the pipelines, with the
   Developer role and the `api` scope.
2. Make it the only identity allowed to deploy to the protected environment the
   `tfr:apply` job uses. TFBuddy's own user must not be able to deploy there.
3. Bind the apply credentials to it. For an AWS role assumed with the GitLab ID
   token, the trust policy checks the token's `user_id` claim against this
   identity's GitLab user ID (with `project_id` and `pipeline_source` `api`),
   never TFBuddy's own user ID. Do the same for any other secret store the
   apply job reads. A plan trust may check TFBuddy's own user ID.

#### What happens

* **Plan** (a push, or `tfc plan`): TFBuddy creates a pipeline on the merge
  request's source branch with the variables below, polls it, reads
  `tfr-summary.json` from the `tfr:plan` job, and posts the usual plan note
  (counts and resource lists) in a "Terraform runner (GitLab CI)" thread. Its
  commit statuses are `TFR/plan/<workspace>` and `TFR/apply/<workspace>`, so
  they can't be mistaken for Terraform Cloud's `TFC/*` ones. An import-only
  plan counts as a change and waits for an apply.
* **Apply** (`tfc apply`): the same Draft, approval, conflict and pipeline
  checks as for Terraform Cloud, then a pipeline with `TFR_ACTION=apply` at the
  merge request's head commit, created by the apply identity and read from the
  `tfr:apply` job. Auto-merge works as for Terraform Cloud.
* **Locks**: `tfc apply` locks a runner workspace for its merge request in the
  `RUNNER_LOCKS` NATS KV bucket instead of a `tfbuddylock-<iid>` tag. Taking it
  is atomic. It is released when the merge request merges or closes, or by
  `tfc unlock -w <workspace>`. A lock held by a merged or closed merge request
  is released by the next apply. `tfc lock` is not supported.
* **Failures** become a note in the workspace's thread and a failed `TFR/*`
  status: a pipeline that can't be created, a failed or canceled pipeline, a
  missing `tfr:<action>` job or artifact, a summary that doesn't match, or a
  pipeline that runs past the timeout. TFBuddy never reports a plan it can't
  read.
* **Branch moved**: when GitLab creates the pipeline on a newer commit than the
  one TFBuddy asked for, because the branch moved in between, TFBuddy fails the
  run at once with "branch moved, plan again" instead of waiting for the job
  to fail.

#### The CI contract

TFBuddy creates the pipeline with `POST /projects/:id/pipeline`, `ref` = the
merge request's source branch, and these variables:

| Variable | Value |
|---|---|
| `TFR_ACTION` | `plan` or `apply` |
| `TFR_DIR` | The root directory, for example `services/example/staging/us-east-1` |
| `TFR_WORKSPACE` | The workspace name |
| `TFR_MR_IID` | The merge request IID |
| `TFR_SHA` | The commit the job must plan or apply. The job must refuse to run when it is not `CI_COMMIT_SHA`. TFBuddy also stops tracking a pipeline GitLab created on another commit and reports "branch moved, plan again". |

The `tfr:plan` or `tfr:apply` job writes `tfr-summary.json` as an artifact:

```json
{
  "workspace": "services-example-staging-us-east-1",
  "action": "plan",
  "sha": "<TFR_SHA>",
  "status": "planned",
  "add": 1, "change": 0, "destroy": 0, "import": 2,
  "resources": [
    {"address": "aws_s3_bucket.this", "action": "import"}
  ]
}
```

TFBuddy refuses a summary with a missing or unknown field, a different
workspace, action or commit, a status other than `planned` or `success` for a
plan (`applied` or `success` for an apply), a resource action other than
`create`, `update`, `delete`, `replace` or `import`, or a plan with changes that
lists no resources. The summary must never contain attribute values; plan files
and `terraform show -json` output stay out of the artifacts.

#### Not supported yet

* Cost estimates, Sentinel or other policy checks, and health assessments or
  drift detection.
* `-t` (targeted runs) and `-v` (Terraform version) on runner workspaces.
* `tfc lock`, and GitHub.
* Merge requests from forks: the pipeline runs on the source branch in the
  merge request's own project.
