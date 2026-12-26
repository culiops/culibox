# agent role for the credential broker

`main.tf` creates the IAM role a boxed CuliBox session works as when its profile uses an
[AWS connection](../../AWS.md#several-aws-accounts-in-one-session). The broker on the host assumes this role from the engineer's own SSO role,
for 15 minutes at a time, and hands the credentials to the box through `credential_process`.

- **Name:** `agentbox-agent` (variable `role_name`).
- **Permissions:** the AWS-managed `ReadOnlyAccess` policy. That is the ceiling. Each mint
  also carries a session policy generated from the connection, which denies data reads
  (S3 objects outside the connection's `s3_read` allowlist, S3 Express directory bucket
  sessions and S3 Access Grants credentials, Secrets Manager values, SSM parameters,
  DynamoDB items, KMS decrypt outside S3). Effective permissions are the intersection of
  the two.
  CuliBox simulates the role's own policy at spawn to check whether it can write, so a
  custom permissions policy must allow `iam:SimulatePrincipalPolicy` on the role itself
  (`ReadOnlyAccess` already does).
- **Trust:** only the account's IAM Identity Center (SSO) roles of the permission sets you
  name in `sso_permission_sets`, and only with a `SourceIdentity` matching `agentbox-*`.
  CuliBox sets `SourceIdentity = RoleSessionName = agentbox-<session id>`, so CloudTrail
  records the agent session, not the human. A plain `aws sts assume-role` without that
  source identity is refused.
- **Session length:** `max_session_duration` is 1 hour. Role chaining (SSO role to this role)
  caps sessions at 1 hour anyway; the broker asks for 15 minutes.

## Apply

Pick the permission set whose SSO profile the connection uses as `source_profile`. Its name is
the middle part of the role in `aws sts get-caller-identity --profile <profile>`:
`assumed-role/AWSReservedSSO_<PermissionSet>_<suffix>/<you>`.

That permission set must itself allow `sts:AssumeRole` and `sts:SetSourceIdentity` on this
role (an administrator permission set does). Then:

```bash
aws sts get-caller-identity --profile <profile> || aws sso login --profile <profile>
terraform init   # add -lockfile=readonly to keep the committed provider pins
terraform validate
AWS_PROFILE=<profile> terraform plan -var 'sso_permission_sets=["<PermissionSet>"]' \
  -state="$HOME/.local/state/agentbox/agent-role.tfstate" -out tf.plan
AWS_PROFILE=<profile> terraform apply -state="$HOME/.local/state/agentbox/agent-role.tfstate" tf.plan
rm -f tf.plan
```

Keep the state outside this checkout (the `-state` path above, or your own backend), so it
outlives the checkout. Check first that no role of that name exists
(`aws iam get-role --role-name agentbox-agent` must say `NoSuchEntity`); this file does not
import an existing role.

The `role_arn` output is the value for the connection's role; `write_role_arn` is the
value for the elevate role (see "Write role" below).

Then create the connection on the Credentials screen (**Settings → Credentials → Add
credential → Add AWS accounts**): pick the host profile as the source profile, choose the
`agentbox-agent` role (the screen lists the roles the profile can see, or type the ARN) and the
region, and under **Advanced** add `s3_read` buckets if the agent needs to read objects.
The connection applies at once, with no restart. Then tick it in a boxed profile's
**AWS connections** block (the profile must set `"runtime": "box"`). The same connection in
`config.json`, which is read at daemon start:

```json
"aws_connections": [
  {
    "name": "sandbox",
    "source_profile": "<profile>",
    "role_arn": "arn:aws:iam::123456789012:role/agentbox-agent",
    "region": "<region>",
    "s3_read": ["<state-bucket>", "<log-bucket>/AWSLogs/"],
    "label": "sandbox"
  }
]
```

```json
{ "name": "claude-aws", "bin": "claude", "runtime": "box", "aws_connections": ["sandbox"] }
```

Older profiles may still carry the same fields inline, as an `"aws": { ... }` object on the
profile. That form still works; the UI shows it as **Old-style AWS** and offers **Convert to a
connection**. Use a connection for anything new.

## Which accounts

Only a sandbox or lab account for now. **Do not apply this to a company or production
account until CuliBox can redact command output, which it cannot yet:** with read access an agent can still pull data
into its transcript that `ReadOnlyAccess` allows and the session policy does not deny
(Lambda code URLs, ECR layers, Athena and Glue results, CloudWatch Logs, among others).

**What the read scope denies, exactly.** The session policy denies these data classes and no
others: S3 objects outside `s3_read` (their annotations, the replication reads of an object, S3 Express directory bucket sessions and S3 Access Grants
credentials included), Secrets Manager secret values, Parameter Store values, DynamoDB items (stream records included), and KMS
decryption other than through S3. An object's annotations can still be listed (their names and sizes, not their content), as object keys can, and objects on S3 on Outposts have actions of their own (`s3-outposts:`) that this set does not name. Every other data store stays readable **by design**, because an
investigation needs it: Kinesis Data Streams records, SQS messages, CloudWatch Logs events and the
like. That includes copies: a DynamoDB table that delivers its item changes to a Kinesis Data
Streams destination exposes those items through the stream
([#306](https://github.com/culiops/culibox/issues/306)). So does S3 Metadata's annotation table: with
it on, AWS keeps the text of every annotation in an S3 table, which a read-only session can read.

## SSO-direct mode (read-only permission sets)

Everything above is the **agent role** mode: the broker assumes `agentbox-agent` and adds a
session policy. It is the recommended mode and the default. Use it whenever you can create the
role.

Some accounts do not let you create `agentbox-agent` (a company account, say). For those a
connection can opt in to `"mode": "sso_direct"`: the agent gets the SSO permission set's **own**
credentials, with no role to create. It is opt-in per connection, for permission sets that pass a
read-only gate (a check of the permission set's own identity policies; see Known limits below),
or that you acknowledge as full access (see [Acknowledged full access](#acknowledged-full-access)),
and it gives up the protections of the agent role:

- **No narrowing.** There is no session policy and no S3-read scoping. The agent can do
  whatever the permission set allows, and nothing narrows it further.
- **No elevate.** A connection in this mode cannot be widened to a write role (`role_arn`,
  `elevate` and `s3_read` must be empty; the save is refused otherwise).
- **Lifetime.** The credentials keep the expiry of your SSO role credentials (up to N hours,
  N shown in the UI), not 15 minutes. They cannot be revoked when the agent session ends.
- **Attribution.** CloudTrail shows **you**, not an `agentbox-*` session.

The UI says this next to the mode choice (`Agent role (recommended)` / `SSO role directly`):

> SSO role directly: the agent gets your permission set's own credentials, valid for up to N h. CloudTrail shows you, not the agent, and they cannot be revoked when the session ends. A permission set that is not read-only needs an acknowledgement and then has full access.

On the Credentials screen this is **Credentials the agent gets → SSO role directly**. In
`config.json`:

```json
"aws_connections": [
  {
    "name": "company-readonly",
    "mode": "sso_direct",
    "source_profile": "<sso-profile>",
    "region": "<region>",
    "label": "company-readonly"
  }
]
```

`source_profile` must be a pure IAM Identity Center profile (`sso_session` or `sso_account_id`
in `~/.aws/config`). A profile with static keys, a `credential_process`, a `credential_source`
or an assume-role chain is refused at save, spawn and every mint, so this mode never hands out
a long-lived key.

The "Which accounts" caveat applies to this mode too: agent output can carry anything the
permission set can read, and output redaction has not shipped.

### The read-only gate

A permission set is used only when the **gate** passes it (see Known limits for what that
does and does not cover). Only a definite "read-only", or a result you acknowledged as full
access, lets credentials out, a save happen or a spawn proceed. Anything the gate cannot verify (SSO
expired, a timeout, a throttled call, a missing permission, a policy it cannot parse) refuses.
The only way past a refusal is the audited acknowledgement under
[Acknowledged full access](#acknowledged-full-access), and only for the kinds of result listed
there. The gate runs when you save the connection, when a session
spawns, in `culibox doctor`, and again on **every** credential mint, a refresh included
(about 5 minutes before the credentials expire). A permission set that gains a write
mid-session is refused at the next mint. Credentials already issued keep working until they
expire (up to N h), and AWS applies the permission set's current policy to them immediately;
only the gate's re-check waits for the next mint.

What it does, in plain words:

1. Checks that the credentials are an Identity Center permission-set session in the profile's
   own account, then reads the role's real ARN.
2. Reads the permission set's **own** policies: every inline policy and every attached managed
   policy (default version, every page). A permission boundary only restricts, so it is not read.
3. Works out which Allow patterns are left after the permission set's own Denies. Only an
   **unconditional** Deny counts: no `Condition`, no `NotResource`, `Resource: "*"`. An Allow with
   `NotAction`, or without `Action`, refuses.
4. Checks every remaining Allow pattern. It must be a read verb (`Get`, `List`, `Describe`,
   `BatchGet`, `BatchDescribe`, `Search`, `Lookup`, `View`, `Query`, `Scan`, `Select`; case is
   ignored, so `apigateway:GET` is one) or on a reviewed list of non-standard verbs, each marked
   harmless or side-effecting (for example `logs:StartQuery` is harmless; `sqs:Receive*` is not,
   because `sqs:ReceiveMessage` hides messages from your real consumers). `*`, `s3:*` and an
   unknown verb refuse.
5. Screens every action the remaining patterns cover for **credential minting**, against an
   embedded copy of AWS's action catalog (see below): any action whose name contains
   credential, token, password, access, key, secret, session, login, auth or url must be
   denied, unless it is on a reviewed harmless list (for example `iam:GetAccessKeyLastUsed`).
   A second reviewed list adds secret-returning reads the name does not give away:
   `lambda:GetFunction` and `lambda:GetLayerVersion` (presigned code URLs),
   `cognito-idp:DescribeUserPoolClient` (client secret), `apigateway:GET` (API key values; a
   Deny scoped to the key paths is enough, see the example below),
   and `sts:AssumeRole`, `AssumeRoleWithSAML`, `AssumeRoleWithWebIdentity` and `AssumeRoot`.
6. Runs an IAM policy simulation (`iam:SimulatePrincipalPolicy`, sent in batches of 100 actions)
   for the 11 broad write actions the base-role check uses, every side-effect action from step 4,
   and every action from step 5. Each must come back denied. **"Denied" is strict:** the
   simulation must say `explicitDeny` *and* an unconditional `Resource: "*"` Deny statement in
   the permission set's own policies must cover the action, or the simulation must say
   `implicitDeny` with no Allow in the permission set covering it. A conditional or tag-based
   Deny, a Deny that only lives in an SCP or a permission boundary, or a simulation that needs
   condition values it cannot know, does not count. The one exception is `apigateway:GET`, which may instead be denied
   on the key paths only (see the example below).
7. Reports, without blocking, which data reads (Secrets Manager values, SSM parameters,
   DynamoDB items, S3 objects, KMS decrypt) the permission set denies and which it still allows.
   S3 objects count as denied only when the set denies `s3:GetObject`, `s3:GetObjectVersion`, the
   annotation and replication reads (together `s3:GetObject*ation*`) and `s3:GetDataAccess`.

The refusal lists **every** refusing pattern or action, not only the first, so one guardrail can
be written from it.

**The permission set needs to read itself.** The gate calls, with the permission set's own
credentials, `sts:GetCallerIdentity`, `iam:GetRole`, `iam:ListRolePolicies`,
`iam:GetRolePolicy`, `iam:ListAttachedRolePolicies`, `iam:GetPolicy` and
`iam:GetPolicyVersion`, plus `iam:SimulatePrincipalPolicy` on its own role. `ReadOnlyAccess`
includes them. A custom permission set that lacks one is refused, and the message names the
IAM actions to grant (the simulation is the one step that reports `role cannot simulate itself`
instead).

### ReadOnlyAccess alone is refused

The AWS-managed `ReadOnlyAccess` is the obvious candidate, and on its own it **fails the gate**.
Despite the name it allows reads that hand the caller something it should not have:

- `sqs:ReceiveMessage` (hides messages from production consumers and counts toward redrive),
- `ec2:GetPasswordData`,
- `ecr:GetAuthorizationToken` and `codeartifact:GetAuthorizationToken`,
- `cognito-identity:GetCredentialsForIdentity` and `GetOpenIdToken`,
- `s3:GetDataAccess`, `ssm:GetAccessToken`,
- `lambda:GetFunction` (a presigned URL to the code package),
- `cognito-idp:DescribeUserPoolClient`, and `apigateway:GET`,
- and many more: as of `ReadOnlyAccess` v190 and the catalog snapshot below, roughly 270 actions.

`ViewOnlyAccess` is refused for the same kind of reason. To use a managed read policy, add an
**inline Deny** to the same permission set. A guardrail passes when its Deny statements have no
`Condition`, no `NotResource` and `Resource: "*"`, and between them cover every action in the
refusal: `sqs:ReceiveMessage`, the credential-minting reads, and the secret-returning reads. A
tag- or principal-based exception is refused. A `NotAction` Deny that lists only the services you
keep is accepted too. Denying data reads (Secrets Manager values, SSM parameters, DynamoDB items,
S3 objects, KMS decrypt) is optional: the gate only reports them.

An illustration of the shape, **not a complete list**: take the full list from your own refusal
message, because it depends on the policy version and on the catalog snapshot.

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Sid": "AgentBoxReadOnlyGuardrail",
      "Effect": "Deny",
      "Resource": "*",
      "Action": [
        "sqs:ReceiveMessage",
        "ec2:GetPasswordData",
        "ecr:GetAuthorizationToken",
        "codeartifact:GetAuthorizationToken",
        "cognito-identity:GetCredentialsForIdentity",
        "cognito-identity:GetOpenIdToken",
        "cognito-idp:DescribeUserPoolClient",
        "s3:GetDataAccess",
        "ssm:GetAccessToken",
        "lambda:GetFunction",
        "lambda:GetLayerVersion",
        "apigateway:GET"
      ]
    }
  ]
}
```

`apigateway:GET` is on the list because it also returns API key values. To keep the other API
Gateway reads, deny it only on the key paths instead: an unconditional Deny of `apigateway:GET`
on `arn:aws:apigateway:*::/apikeys*` and `arn:aws:apigateway:*::/usageplans/*/keys*` (your
partition written out in place of `aws`, every region, no `Condition`, no `NotResource`) also passes. The gate
matches those Resource patterns itself and confirms them with a simulation on the key paths.
Stage variables and integration parameters stay readable then; a secret put there is not screened.

### Acknowledged full access

A permission set the gate refuses can still be used, by acknowledging it. This is a deliberate
exception for accounts where you cannot create the agent role and the permission set you have is
not read-only. **The agent role stays the recommended default**; use this only when you cannot.

- **Where.** Only on the Credentials screen, when you save the connection: the screen lists what
  the gate found and asks you to tick "I understand: the agent gets everything this permission
  set allows, now or later, for the whole session, with no read-only default and no write window.
  CuliBox lists what it found above." The save records who acknowledged and when.
- **What can be acknowledged.** A permission set that is broader than read-only (`not_read_only`),
  one whose policies the gate could not fully read (`missing_permissions`), one that uses a
  condition key the gate cannot evaluate (`missing_context`), and one that cannot run
  `iam:SimulatePrincipalPolicy` on itself (`simulate_denied`), also when the gate had already
  found refused patterns before the simulation was denied.
- **What never can.** Identity refusals (the caller, the account, the role, the source profile),
  an expired sign-in (`sso_expired`), `timeout`, `error`, `assume_denied`, `probe_disabled`,
  `not_checked`, the inline `aws` binding, and anything set in `config.json`: an acknowledgement
  in the file is ignored, so a connection defined there must be re-created on the Credentials
  screen to be acknowledged. A check cut short by a timeout, an error or an expired sign-in is
  never acknowledgeable, even when it had already found refused patterns: check again. The gate
  still runs, and still refuses these, on every mint.
- **What the acknowledgement covers.** It is pinned to the permission-set caller and to the
  refused items (or missing permissions) you saw. A later result that is no wider than that still
  passes. Anything new, whether another refused item, another missing permission or a different
  caller, is refused until you acknowledge again on the Credentials screen, even when another
  pattern you already acknowledged would seem to cover it. An acknowledgement of a refusal for
  `NotAction` or a statement with no `Action`, or of `simulate_denied`, is also pinned to the
  policy contents, so **any** change to the permission set's policies, a narrowing included,
  needs a new acknowledgement. Other acknowledgements survive a narrowing.
- **`missing_permissions` sees nothing.** The gate could not read the policy, so an
  acknowledgement made from it cannot say what the permission set allows. It covers whatever
  the permission set allows, now or later, as long as the policy stays unreadable to the gate.
  If it becomes readable and the gate finds refused patterns, the acknowledgement no longer
  covers them and you need a new one.
- **The label.** Everywhere the connection appears (New session, the profile picker, the Host
  confirm, the session row, the Access tab, the Credentials card) it reads "Full access: no
  read-only default, no write window", and `culibox doctor` reports it as a WARN, or as a FAIL
  when the acknowledgement no longer covers the permission set, or when the result is one that
  could be acknowledged and has no acknowledgement.
- **A running session keeps its spawn-time acknowledgement.** The broker mints with the
  acknowledgement the session was spawned with. After you acknowledge again, respawn the session.
  A new acknowledgement, or clearing one, changes the connection's identity, so later sessions
  get a new box. Running sessions keep theirs.
  When the acknowledgement stops covering the permission set, spawns and mints are refused, and
  a box gets a static message telling it to ask on the host.
- **Withdrawing.** Delete the connection, or save it once the permission set is read-only (the
  acknowledgement is then cleared). Either takes effect at the **next spawn**: a running session
  keeps minting under the acknowledgement it started with, and credentials already issued keep
  working until they expire. End running sessions to stop them.
- **Audit.** Each acknowledgement, and each clearing of one by a read-only save, is a `full_access_ack`
  row in the credential audit, with the actor; deleting the connection is the usual `deleted` row. Every mint made under one is marked `full_access` in the mint audit.
- **Same on Box and Host.** There is no write window and no read-only default in either tier,
  and a connection in this mode still cannot be elevated.

### Known limits

The gate is a strong check on the permission set's identity policies. It is **not** proof that
the agent can do no harm:

- **Resource-based policies are invisible.** A bucket, queue or key policy that grants your
  role access is not seen by the gate: AWS cannot simulate resource policies for roles. A bucket
  policy that lets your role write is a write the gate cannot find.
- **SCPs and permission boundaries do not count.** A Deny that lives only there is not
  something the gate can inspect, so it never turns a refusal into a pass.
- **Secrets stored in configuration are only reported, never blocked.** Lambda environment
  variables, EC2 user data and launch templates, CloudFront origin headers and SSM parameters
  are readable through ordinary `Get*`/`Describe*` calls. The data-read report (step 7) says
  what the permission set can still read; it does not stop it.
- **New AWS actions are unscreened until the snapshot is refreshed.** The credential-minting
  screen expands wildcards against an embedded copy of the AWS service reference taken on
  **2026-10-30** (`CatalogDate` in `internal/awsprobe/catalog.go`). An action AWS adds later,
  under a wildcard your permission set already allows, is not screened until the snapshot is
  refreshed. A *named* action missing from the snapshot refuses. Refresh with
  `go run ./internal/awsprobe/gencatalog`, update `CatalogDate`, and rerun the tests. There is
  no automatic age check.
- **The secret-returning list is hand-reviewed.** A read that returns a secret under a name the
  screen does not catch, and that is not on the list, passes. Report it.
- **Retired services.** The catalog no longer lists `codestar`, `deepcomposer`, `evidently`,
  `iot1click` and `iotevents`, which `ReadOnlyAccess` still grants. Those patterns are skipped
  by the screen (they expand to nothing) instead of being reported as unknown.
- Credentials already issued stay valid until their own expiry (shown in the UI as up to N h),
  after the agent session ends or the permission set changes.
- **An acknowledged connection has full access.** Every session of every profile that binds it
  gets everything the permission set allows, now or later, on Box and on Host, with no read-only
  default and no write window. An acknowledgement made from `missing_permissions` could not see
  the policy at all, and holds only while the policy stays unreadable to the gate.
- **Withdrawing an acknowledgement does not stop running sessions.** The broker mints with the
  acknowledgement the session was spawned with. Removing it, or deleting the connection, takes
  effect at the next spawn: end the running sessions to stop them.

## Known limits between sessions

- **Between boxes:** a broker token works only from the box its session runs in.
  Presented from any other box it is refused and audited as `denied_box`, so a
  token that leaks into another box is no use there.
- **Within one box:** processes share a uid and can read each other's
  `/proc/*/environ`, so one session can present another's broker token. Attribution
  (the audit and CloudTrail `SourceIdentity`) is best-effort between sessions that share a
  box (same connections).
- **Shared workspace:** two sessions in the same project folder get separate boxes but
  share that folder read-write. An unbound session, or one with different connections, can
  plant a file the bound session will run (for example under `.terraform/`, a git hook, a
  script). That code runs inside the bound box, can read its token and credentials from the
  environment, and so gets the bound session's access. Give a bound session its own
  workspace.

## Write role (elevation)

The same module also creates `agentbox-agent-write` (variable `write_role_name`), the identity
a boxed session works as while a human has granted it write access.

- **Permissions:** the managed policies in `write_policy_arns`, by default `PowerUserAccess`
  and `IAMFullAccess`. That is the ceiling; the elevated session policy (below) narrows it on
  every mint. The module also attaches the `agentbox-write-guardrail` managed policy (see
  "The write guardrail and the workload boundary" below).
- **Trust:** identical to the read role (one shared definition): only the named SSO
  permission sets, only with `SourceIdentity = agentbox-*`.
- **Who mints it:** only a human grant in the CuliBox steer rail. Each credential lasts
  15 minutes and is never issued past the grant's window (30 or 60 minutes). The agent cannot
  ask for it on its own.

The connection gets an `elevate` block next to the read role (the `write_role_arn` output is the
value for `elevate.role_arn`; on the Credentials screen it is the **Elevate role ARN** under
**Advanced**). In `config.json`:

```json
"aws_connections": [
  {
    "name": "sandbox",
    "source_profile": "<profile>",
    "role_arn": "arn:aws:iam::123456789012:role/agentbox-agent",
    "region": "<region>",
    "s3_read": ["<state-bucket>"],
    "label": "sandbox",
    "elevate": {
      "role_arn": "arn:aws:iam::123456789012:role/agentbox-agent-write",
      "max_minutes": 60,
      "allow_iam": false,
      "box_bucket_prefix": "culibox-",
      "pass_role_prefix": "culibox-"
    }
  }
]
```

`elevate.role_arn` must be in the same account and partition as `role_arn` and differ from it.
`max_minutes` is 30 or 60 (default 60). `box_bucket_prefix` is optional and off when left out
(see the box-bucket exception below). `pass_role_prefix` is optional too: left out, the window
cannot pass any IAM role (see below). A connection with `elevate` gets one box per session and
refuses shared workspaces: the session needs its own folder or worktree, and a spawn is
refused while any other box overlaps that folder.

**Elevated session policy.** Every write credential carries a session policy: `Allow * *`
intersected with the role's policies, then the same data-read denies as the read role. On top
of that, always-on guard denies keep the window a real bound and the audit trail intact:
`sts:AssumeRo*` (every `AssumeRole` call and `AssumeRoot`), `GetFederationToken` and `GetSessionToken` (a chained or root credential could
outlive the window), the calls that create long-lived credentials (`iam:CreateAccessKey`,
`CreateLoginProfile`, `UpdateLoginProfile`, `CreateServiceSpecificCredential`,
`UploadSSHPublicKey`), any `iam:*` on `agentbox-*` roles (the agent cannot edit its own
roles), and the CloudTrail changes that would blind the trail (`StopLogging`, `DeleteTrail`,
`UpdateTrail`, `PutEventSelectors`). IAM writes are denied too unless the connection sets
`allow_iam`; with them denied, the credential calls above that `iam:Create*` and `iam:Update*`
already cover are not written twice, to keep the policy under STS's 2,048 characters.

**The write guardrail and the workload boundary.** The session policy has to fit STS's 2,048
characters, and it is full, so some classes could not be denied in it. The module therefore also
creates two customer-managed policies, which are not bound by that limit (6,144 characters each):

- `agentbox-write-guardrail`, attached to the write role. It denies, with no condition, on every
  resource: the data reads the session policy also denies (Secrets Manager values, DynamoDB items,
  `s3:GetDataAccess`); the managed copies of that data listed below; the S3, DynamoDB, SSM and
  Secrets Manager exposure calls listed in this section; and the classes the window used to leave
  open: STS token calls (`sts:Get*Token`, together with `sts:AssumeRo*`); IAM calls that mint or
  reset long-lived credentials for a user (access keys, login profiles, service-specific
  credentials, `iam:Upload*`, MFA devices) and, with them, the account's password policy and
  alias; IAM temporary-delegation calls (accepting a request, sending its token); CloudTrail
  changes (trails and event data stores); budget and cost-anomaly changes and billing
  preferences; account settings (contact details, closing the account, regions,
  leaving the organization, the account's public access block, EBS default encryption,
  snapshot and image block public access, serial console access, instance metadata defaults);
  DynamoDB Kinesis streaming destinations; and S3 access point policy deletes (directory bucket
  access points included) and access point public access blocks; and the irreversible class
  (see "The irreversible class and its opt-out" below). It also denies creating a role
  or a user, or setting a permissions boundary, unless the boundary below is named; removing a boundary; changing or deleting the
  two policies; and detaching the guardrail from a role. Last, it denies what could change the trust
  that lets apps run without a sign-in (see below): every IAM Roles Anywhere change, and every IAM
  change to a role or policy whose name starts with `agentbox-`.
- `agentbox-workload-boundary`, a permissions boundary: `Allow` everything, minus the
  credential, audit, billing and account-setting classes above, the irreversible class, and the same protection of the
  two policies and of the trust for apps. A role or user the agent creates with `allow_iam` on must carry it, so that role
  cannot mint credentials, tamper with CloudTrail, budgets or account settings, create a role
  without the boundary, or remove the guardrail. In Terraform the agent sets
  `permissions_boundary = "arn:aws:iam::123456789012:policy/agentbox-workload-boundary"` on every role and user it
  creates; a create without it gets an AccessDenied from the guardrail's explicit deny (confirm
  the exact message on a real account). **The boundary does
  not deny data reads**: a lab's Lambda function reading its own DynamoDB table must keep
  working, so with `allow_iam` on the data-read blocks stay advisory, as stated above.

`terraform apply` of this module creates and attaches both. To do it by hand, create the two
policies with exactly those names from `guardrail.json.tftpl` and `boundary.json.tftpl` (plain
JSON; replace `${guardrail_arn}` and `${boundary_arn}` with
`arn:aws:iam::123456789012:policy/agentbox-write-guardrail` and
`arn:aws:iam::123456789012:policy/agentbox-workload-boundary` for your account and partition, and
`${partition}` and `${account}` with your partition, usually `aws`, and your account id), and attach the
guardrail to the write role. A guardrail kept in an inline policy or under another name also
counts, as long as the check below finds the same denies.

**Apps that run without a sign-in.** When you turn this on for a connection, CuliBox gives you one
Terraform file of its own. It adds an IAM Roles Anywhere trust anchor and profile, one narrow role
for each app (`agentbox-app-*`), and a policy `agentbox-app-trust-<id>` on the connection's write
role. A write window must not be able to change any of that. Two statements deny it, the same ones
in the guardrail, the boundary and that policy:

- `CuliBoxAppTrustKept`: every change to IAM Roles Anywhere, on every resource;
- `CuliBoxAppRolesKept`: every IAM change to roles and policies named `agentbox-*` in the account.

The policy also denies detaching itself from any role, as the guardrail does, so it holds for a
write role with any name. That one file is enough when no connection of the account has `allow_iam`
on and no role or user carries the workload boundary. Otherwise apply this module again too, so
that the boundary has the two statements. For this feature the denies must be in one managed policy
whose name starts with `agentbox-`: an inline policy, or one with another name, could be changed in a
window with `allow_iam` on, so it does not count here. The denies go by name, so they also hold for
roles and policies of your own that are named `agentbox-*`: a window with `allow_iam` on cannot
change them, and neither can a workload that carries the boundary. If you do not use this feature you need not apply
anything again: the check below does not ask for these two statements, and a guardrail without them
still counts as attached.

**The irreversible class and its opt-out.** Both policies also deny, on every resource, a fixed
class of actions that delete a resource or its recovery copy. The list is `IrreversibleDenies()` in
`internal/awsscope/awsscope.go`, and the same actions are in the `CuliBoxIrreversibleDenies`
statement of `guardrail.json.tftpl` and `boundary.json.tftpl`; that statement is the list to read.
The groups:

- relational databases: RDS, Aurora, Neptune and DocumentDB instances, clusters, global clusters,
  snapshots and automated backups, including tenant databases and Aurora Limitless shard groups;
- Aurora DSQL clusters;
- DynamoDB tables and backups;
- ElastiCache and MemoryDB clusters, replication groups, serverless caches and snapshots;
- Redshift clusters and snapshots, Redshift Serverless namespaces and snapshots;
- DocumentDB elastic clusters and snapshots;
- OpenSearch domains and OpenSearch Serverless collections;
- EC2 instances (terminate), volumes and snapshots, and VPCs;
- EFS and FSx file systems, FSx volumes and FSx backups;
- KMS: scheduling a key's deletion, and deleting imported key material;
- AWS Backup: vaults, recovery points, a vault's lock configuration, and a recovery point's
  lifecycle.

Not in the class: deleting an EKS cluster, an S3 bucket or an object, and deregistering an AMI (none
loses data by itself). A new AWS action is not in the class until the list is updated.

With the class denied, a Terraform apply that has to replace a database or instance (destroy, then
create) fails. Replace it by hand, or opt the account out.

- **Variable `allow_irreversible_deletes`** (bool, default `false`). When `true`, the class statement
  is replaced in both policies by a statement with `Sid` `CuliBoxDeletesAllowed`, a deny that
  changes nothing (`iam:DeletePolicy` on the guardrail itself, which the module already denies).
  The window on that account can then delete everything in the class. Use it for throwaway
  accounts only.
- **What CuliBox shows for an opted-out account.** CuliBox reads the opt-out at every grant and
  extend. The grant panel shows a red line, "This account allows deletes: this window can delete
  databases, instances, volumes, snapshots and backups." The approval or refusal row in the audit log records
  `guardrail` as `deletes_allowed`. `culibox doctor` warns. A connection marked `prod: true` refuses
  the window, and doctor fails.
- **After upgrading CuliBox, apply the module again.** A write role set up before the class existed
  has an older guardrail. Run `terraform apply` in this folder for each account. Until you do, a
  window on that account is refused and the panel says so. Windows open at upgrade time run to
  their end. See [Upgrading](../../UPGRADING.md#upgrading-to-a-culibox-with-392-re-apply-the-agent-role-module).

**The check, and what it does to a grant.** CuliBox checks, at every grant and extend, whether the
write role carries the guardrail. It mints the read role (the same way the base-role check does),
reads the write role's policy documents with it, and looks for an unconditional `Resource: "*"` Deny
covering each action the guardrail denies and each action of the irreversible class. The check
decides whether a window opens:

- **attached:** the window opens.
- **deletes_allowed:** the window opens; the panel shows the red line; a `prod: true` connection is
  refused.
- **outdated:** the guardrail's own denies are there but the class is not covered, and the opt-out
  marker is not there (an older guardrail). The window is refused.
- **missing:** some of the guardrail's own denies are not covered. The window is refused.
- **unverified:** the check could not answer (SSO expired, the read role cannot read IAM, a
  timeout, an error). The window is refused, and the panel gives the reason and says to try again.
  The check runs twice, 8 seconds each, for a timeout or an error before it gives up.
- **attached_last_verified, deletes_allowed_last_verified:** an extend whose live check could not
  answer went ahead on the same window's own last verified result, which is no older than the
  connection's longest window (60 minutes by default). A first grant never does this, and a check
  that answers "missing" or "outdated" still refuses the extend.

A refused extend leaves the current window to run to its end; it only cannot be extended.

What the check reads:

- **Any policy on the write role counts.** A custom copy, an inline policy or your own IaC passes
  when it denies every action of the guardrail and of the class. The template's `Sid`s are not
  required. The one exception is the opt-out marker, `CuliBoxDeletesAllowed`, which is used only to
  tell an opted-out account from an outdated one when the class is not fully covered. When the class
  is fully covered, a marker next to it is ignored.
- **With `allow_iam` on, the boundary too.** The check also reads the boundary named in the
  guardrail's `CuliBoxBoundaryRequired` condition. A boundary that does not deny the class, and has
  no marker, refuses the window as outdated.
- **An Organizations SCP cannot be seen.** The read role cannot read SCPs, so a class enforced only
  by an SCP reads as outdated and the window is refused. Apply this module anyway: duplicate denies
  do no harm.

Window mode, once the check passes:

- **Slim session policy** (the check passed and `allow_iam` is off). The session policy drops the
  denies the guardrail carries and keeps only what depends on the connection (`s3_read`, the
  prefixes, the IAM write denies, replication and S3 exposure calls, the `agentbox-*` role deny). The
  guardrail applies on top of it in every credential, so the window denies the same or more than
  before.
- **Full session policy** (every window with `allow_iam` on). The role-attached guardrail still
  applies to the window's own calls, and a role or user the agent creates must carry the boundary;
  only the session policy stays full. The boundary binds only what the agent creates: an existing
  role or user without it can still have its trust policy or its policies changed in the window,
  and what then runs as that role is held by neither the guardrail nor the boundary. Why: with
  `allow_iam` off the session policy refuses every IAM change, so the agent cannot remove the
  guardrail or edit the write role. With it on, a write role that has another name, or keeps its
  denies in an inline policy, could be edited during the window, so CuliBox does not rely on the
  guardrail to stand in for the session policy.

The check does not verify the boundary statements (the creation, boundary, policy and detach
protections); with `allow_iam` on it reads the boundary only for the irreversible class. A human who detaches the guardrail while a window is open does not change that window's
mode: it keeps the mode it was granted with until it ends (60 minutes at most), and the next grant or
extend checks again and is refused.

Where the result shows: the grant panel (Access tab and the steer rail) says why a window was
refused, with `terraform apply` to copy when the guardrail is missing or outdated, or the reason and
"Try again" when the check could not answer. Right after CuliBox starts, until its own check of the
running sessions lands (a few seconds), the panel shows no guardrail line; Grant then runs the check
itself, and a refusal shows its reason in the panel's error line. `culibox doctor` prints the result
in the terminal. The approval or refusal row in the audit log records `guardrail` as `attached`,
`deletes_allowed`, `outdated`, `missing`, `unverified`, `attached_last_verified` or
`deletes_allowed_last_verified`. `culibox doctor` prints one line per connection with `elevate`:
`aws-connection <name> write guardrail` (`aws-binding <name> write guardrail` for a profile's own
binding). It is a PASS when attached. It FAILs when the guardrail is missing or outdated, because a
window will be refused. It is a WARN when the check could not answer (with the reason), and a WARN
when the account allows deletes; on a connection marked `prod: true` an account that allows deletes
is a FAIL.

What the guardrail costs a lab: an apply in a window cannot touch these classes (budgets, account
settings, Kinesis destinations of a DynamoDB table, credential minting for users, CloudTrail, and the
irreversible deletes above unless the account opts out),
and with `allow_iam` on every role and user it creates needs the boundary.

**Policy size.** STS takes at most 2,048 characters of session policy. CuliBox's own denies use
about 1,500 of them (the full policy); every `s3_read` entry, `box_bucket_prefix` and
`pass_role_prefix` add the rest. A connection over the limit is refused when the config loads or the connection is saved,
and the message gives the policy's size, the limit and how much of it is CuliBox's own. A newer
CuliBox can deny more in the window, so a connection close to the limit may be refused after an
upgrade: shorten or drop `s3_read` entries, or shorten the prefixes. Three long `s3_read` entries
with both prefixes at their 40-character maximum fit. To fit, the policy writes some groups of
denied actions as one pattern (`ssm:GetParameter*` for the four parameter reads,
`dynamodb:*GetItem`, `dynamodb:Export*`, `s3:Put*Replication*`, `s3:PutBucketOwn*`,
`s3:PutBucketPublic*`, and `s3:GetObject*ation*` for the annotation and replication reads of an
object; the read role's session policy writes `dynamodb:*GetItem` and `s3:GetObject*ation*` too). Each pattern matches exactly
the actions it replaces in AWS's action list as of the snapshot the read-only gate embeds, and
an action AWS adds later under a pattern is denied too: a pattern never denies less than the
names it replaces.

With the guardrail attached and `allow_iam` off, the slim session policy leaves that room:
about 800 characters of CuliBox's own and under 1,400 for the largest connection (three long
`s3_read` entries, both prefixes at 40 characters), measured. The slim policy is never longer than the full one for
the same connection, so the limit above is checked against the full policy only: a connection
that loads fits in both modes. The guardrail and boundary are separate policies with their own
6,144-character limit, and the template test pins both under it.

**`iam:PassRole` is denied unless you name a prefix.** A service that runs as a passed role
(Lambda, ECS, Glue, CodeBuild, Step Functions) reads whatever that role can read, and the session
policy never limits it, so allowing PassRole on any role makes the data-read deny advisory
([#302](https://github.com/culiops/culibox/issues/302)). Left out, `pass_role_prefix` denies `iam:PassRole` on every role: a stack that creates a
Lambda function, an ECS task or an instance profile fails to apply in the window. With
`"pass_role_prefix": "culibox-"` the window may pass only roles named `culibox-*` (3 to 40 IAM
role-name characters, no wildcards, no `/`; `agentbox-`, `aws` and `service-role` stems are
refused). The match is on the text after `role/`, and `*` also matches `/`: `role/culibox-x/Admin` matches `culibox-*`, `role/team/culibox-x` does not. Name the roles your labs use with that
prefix. Passing is not creating: a role of that name must already exist, or `allow_iam` must be
on. **With `allow_iam` on, the agent can create a role of that name or any trust and use it, so
the data-read blocks are advisory in that window**; the grant panel and the editor say so.

**Making S3 data public is denied, except on box buckets
([#307](https://github.com/culiops/culibox/issues/307)).** The data-read deny binds only these
credentials. A bucket made public can be read with an unsigned request, and a bucket shared
with another account can be read from there, so the window denies:

- `s3:Put*Policy*`: bucket, access point (Object Lambda included), Multi-Region Access Point and
  Access Grants policies;
- `s3:DeleteBucketPolicy`: a bucket policy can hold the deny that keeps an older grant from working;
- `s3:Put*Acl`: bucket, object and object-version ACLs, which also covers a `CreateBucket`,
  `PutObject` or `CopyObject` sent with an ACL;
- `s3:PutBucketPublicAccessBlock`: putting or deleting a bucket's public access block;
- `s3:PutBucketOwnershipControls`: putting or deleting a bucket's object ownership setting,
  which can turn ACLs back on;
- `s3:PutAccountPublicAccessBlock`: the account's public access block. It has no bucket, so it
  is denied with or without a prefix.

With `box_bucket_prefix` set, all but the last are allowed on buckets named `<prefix>*` and on
their objects, so a stack can still set a policy, an ACL or a public access block on the buckets
it creates. Access point policies stay denied even for a box bucket: an access point ARN carries
no bucket name. Without the prefix they are denied on every bucket, so a stack that sets a bucket
policy, an ACL, a public access block or ownership controls fails to apply in the window, even
when the change would tighten the bucket. Name the buckets your labs create with the prefix.
Reads are unchanged: `GetBucketPolicy`, `GetBucketAcl` and the other reads Terraform's refresh
makes stay allowed.

What this does not stop: a box bucket can be made public, including a bucket a human created with
that name; code run as a passed role (with `pass_role_prefix`) is not bound by the session policy
and can change any bucket that role can; and with `allow_iam` on, the agent can create a role that
does it.

**S3 Access Grants is off
([#322](https://github.com/culiops/culibox/issues/322)).** `s3:GetDataAccess` returns credentials
of an Access Grants location's IAM role, and the session policy does not bound those, so its
object-read deny would not hold for them. Both the read role's session policy and the window deny
`s3:GetDataAccess` (it is one of the data reads; `ReadOnlyAccess` allows it through `s3:Get*`).
The window also denies every Access Grants change (`s3:*eAccessGrant*`: creating, updating,
associating, deleting or dissociating grants, locations, instances and the Identity Center link;
the instance resource policy is `s3:Put*Policy*` above). Reads (`GetAccessGrant`,
`ListAccessGrants` and the like) stay allowed. A grant, location or instance carries no bucket
name, so box buckets get no exception: a stack that changes Access Grants cannot apply in the
window.

**S3 Express directory buckets are closed
([#323](https://github.com/culiops/culibox/issues/323)).** A directory bucket's objects are not
read with `s3:GetObject`: `s3express:CreateSession` returns session credentials for the whole
bucket. `ReadOnlyAccess` allows it in `ReadOnly` mode, so both the read role's session policy and
the window deny `s3express:CreateSession` on every directory bucket. `s3_read` does not reach
them: a session covers the whole bucket, so a `bucket/prefix/` entry could not be honoured. The
window also denies `s3express:Put*Policy` (bucket and access point policies) and
`s3express:DeleteBucketPolicy`, with no box-bucket exception: an exception would cost a
directory-bucket ARN in a policy that is near STS's limit (see Policy size), and with sessions
denied the window cannot use a directory bucket anyway. Creating one and the reads
(`GetBucketPolicy`, `ListAllMyDirectoryBuckets`) stay allowed; a stack that reads or writes its
objects cannot apply in the window.

**Resource policies on the other denied data are denied
([#324](https://github.com/culiops/culibox/issues/324)).** A resource policy can give another
account the items, parameters or secret values the window denies the session, with no read by the
session. The window denies, with no exception (no setting names a prefix for tables, parameters
or secrets):

- `dynamodb:PutResourcePolicy` and `dynamodb:DeleteResourcePolicy` (tables, streams, indexes);
- `ssm:*ResourcePolicy`: `PutResourcePolicy` and `DeleteResourcePolicy` (parameters can be
  shared with other accounts; sharing through AWS RAM attaches the same policy);
- `secretsmanager:PutResourcePolicy` and `secretsmanager:DeleteResourcePolicy`.

Removing a policy is denied too, because it can hold the deny that keeps someone out. The reads
(`GetResourcePolicy`, `GetResourcePolicies`) stay allowed, so Terraform can refresh; a stack that
sets one of these policies cannot apply in the window. **KMS key policies and grants are not
denied**: a key policy or grant alone gives another account no item, parameter or secret value
(it would also need the resource policy above), and `kms:CreateGrant` is what EBS, RDS and other
services call during an ordinary apply. The grant panel says so.

Two exceptions let Terraform plan and destroy in the window; the read role has neither:

- **AWS public parameters.** `ssm:GetParameter`, `GetParameters`, `GetParametersByPath` and `GetParameterHistory`
  work on AWS's public parameters under `/aws/service/` (AMI ids, the ECS-optimized AMI), so a
  `data "aws_ssm_parameter"` on one plans. Every parameter in your account stays denied: a
  public parameter's ARN has an empty account field (`arn:aws:ssm:<region>::parameter/aws/service/...`),
  yours carry the account id, and SSM refuses names that start with `aws`.
- **Box buckets, opt-in.** With `"box_bucket_prefix": "culibox-"` in `elevate`, `s3:GetObject`,
  `GetObjectVersion` and the annotation and replication reads of an object also work in buckets whose name starts with the prefix, the buckets the
  box creates, so Terraform can refresh the `aws_s3_object`s it uploaded. The prefix is 3 to 40
  lowercase letters, digits and `-`, ends in `-`, and has no wildcards. Stems that AWS tools
  create in shared buckets (`aws`, `cdk-`, `sagemaker-`, `elasticbeanstalk-`, `amplify-`,
  `cf-templates-`, `codepipeline-`, `config-bucket-`) and `agentbox-` are refused. Off by default.

**What `box_bucket_prefix` opens, honestly.** It weakens the window's limits in three ways:

- **Every bucket whose name starts with the prefix is readable in the window.** That includes
  one a human created with that name, and one in another account, because an S3 ARN has no
  account. Pick a prefix that only the box uses.
- **Data copied into a box bucket becomes readable to the agent.** A direct copy
  (`CopyObject`, `UploadPartCopy`) needs `s3:GetObject` on the source, which stays denied, and a
  bucket policy or ACL cannot grant the session more: an explicit deny in the session policy wins
  over any allow. Managed copies are different. A DynamoDB export runs with your S3 write, and
  the other managed copies run as a role the session passed with `iam:PassRole` (allowed only on
  `pass_role_prefix` roles, if you set one). The session policy never sees those reads. So the
  elevated policy always denies ([#301](https://github.com/culiops/culibox/issues/301)):
  - `dynamodb:ExportTableToPointInTime` (table export to S3);
  - `rds:StartExportTask` (snapshot or cluster export to S3);
  - `s3:CreateJob` (S3 Batch Operations, including Batch Replication);
  - `datasync:StartTaskExecution`;
  - `backup:StartRestoreJob` (an S3 restore can target any bucket). This also blocks restores
    of other resource types from AWS Backup in the window;
  - `s3:PutReplicationConfiguration`. With `box_bucket_prefix` set it is allowed on a box bucket,
    because replication *from* a box bucket moves only box data. Without it there is no
    exception: an `s3_read` entry may name just a prefix of a bucket, and replication copies the
    whole bucket.

  These denies are always on, whatever `s3_read` and `box_bucket_prefix` say: a DynamoDB export
  needs no PassRole and can write to a bucket outside the account that the agent then reads
  without signing. A lab that needs one of these actions cannot run it in a write window.

- **Every box bucket can be made public.** Bucket policies, ACLs and public access blocks are
  denied in the window except on box buckets (see above,
  [#307](https://github.com/culiops/culibox/issues/307)), so these credentials cannot expose a
  bucket outside the prefix, an `s3_read` bucket included. They can expose a box bucket, with
  whatever is in it.

**What the opt-in does not change.** Code run as a passed role (a Lambda function, an ECS task,
an EC2 instance profile, a Glue or CodeBuild job) reads whatever that role can read and can hand
it back without any bucket. Without `pass_role_prefix` the window cannot pass a role, so this
needs a role of the prefix (which `allow_iam` lets the agent create), or a compute resource that
already carries a role. Exports of data the window never denied (CloudWatch Logs, EC2 images, RDS
rows read through SQL) are not denied either: denying them would protect nothing.

**Why there is no tag-based exception for secrets, parameters, DynamoDB items or KMS.**
Terraform tags what it creates, so "read what carries the box tag" looks natural. But in
Secrets Manager, Parameter Store, DynamoDB and KMS, tagging a resource as you create it needs
the same permission as tagging an existing one (`secretsmanager:TagResource`,
`ssm:AddTagsToResource`, `dynamodb:TagResource`, `kms:TagResource`), and no condition key tells
the two apart. A session policy could not let Terraform tag a new secret without also letting
the agent put the box tag on a human's secret and then read it. Secret values, your own
parameters, DynamoDB items and KMS decryption (other than through S3) therefore stay denied in
the window. A stack whose plan reads one of them cannot run in a write window.

**Honest limit of `allow_iam: true`:** an agent that can `CreateRole` can create a role that
trusts an outside account. That is persistence past the window, and no session-policy
condition can check trust-policy content. With `allow_iam` on, the window is a bound on
*these credentials*, not on what the agent can set up. The same holds, more weakly, with
`allow_iam` off: resource policies and grants (a box bucket's policy, a KMS grant, an EC2 key
pair, a Lambda function URL) outlive the window.

### Emergency revoke

A drop or an expiry stops new write credentials at once, but ones already handed out stay
valid until their expiry (at most 15 minutes, never past the window). To cut them off now:
IAM console -> Roles -> `agentbox-agent-write` -> *Revoke sessions* -> *Revoke active
sessions*. That attaches a deny on `aws:TokenIssueTime` to the role; remove the policy
`AWSRevokeOlderSessions` afterwards if you want to keep it tidy.

Check without the console (with credentials for the account): the revoke policy is an inline policy, so
`list-role-policies` shows it; the managed policies (`write_policy_arns`) are listed by
`list-attached-role-policies`.

```bash
aws iam list-role-policies --role-name agentbox-agent-write           # inline: the revoke policy appears here
aws iam list-attached-role-policies --role-name agentbox-agent-write  # managed attachments
```
