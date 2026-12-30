# AWS access

How a credential reaches the agent. The profile and role names in it are examples.

![How an AWS credential reaches the agent, in seven steps. 1: you sign in with AWS SSO on the host, and the SSO session stays there. 2: a command in the box asks the CuliBox broker over its own socket, carrying no AWS secret. 3: the broker assumes a read-only role, and a session policy narrows it further. 4: AWS returns temporary credentials. 5: the box gets credentials that expire in 15 minutes, and a write role only in a window you grant. 6: the mint is recorded in the audit log (session, account, role), never the value. 7: CloudTrail records the agent session, not you.](images/aws-broker-flow.svg)

## Several AWS accounts in one session

An **AWS connection** is a saved, named way into one AWS account: its own source profile, role, region, session policy, egress hosts and optional write role. You create connections once, on the Credentials screen, and a profile lists the ones it may use by name. A profile can list several, so one session can reach a staging account and a production account, say. A project with connections can be saved as Host (`runtime: "host"`) and then opens there; one saved as Box can still be started on Host from New session (or the API with `host_drops_bindings: true`). On Host the connections are the default credentials, not a limit: the broker serves that session over its own unix socket, and the session's AWS environment points at a CuliBox-written `aws-config` with a `credential_process` for each connection, so `aws --profile <connection>` and the SDKs get the same read-only credentials, and the same write window (with the same approval and audit), as in a box. The agent keeps your full access to this machine. On Host, you can instead pick "your login" for AWS at spawn (Change on the Host card, which offers it for any project that binds AWS; the default is always the connections, and CuliBox does not need to detect a login of yours first, such as a profile in `AWS_CONFIG_FILE` or `~/.aws/config`, or AWS from environment variables): the choice covers all the profile's connections together, because a session has one `AWS_CONFIG_FILE` and a kept connection hides `~/.aws/config`. Then CuliBox sets and strips no AWS variable and your own `~/.aws` applies. The session sets `AWS_CONFIG_FILE` to CuliBox's file and `AWS_SHARED_CREDENTIALS_FILE` to an empty one, so your `~/.aws` profiles and credentials file do not apply, but your shell's rc files can export `AWS_PROFILE` again, and any process of yours can read your SSO cache. CuliBox does not edit your AWS config. Host needs no `node`: the credential helper runs the `culibox` program. On a machine without Docker, the broker still runs, for Host sessions and `culibox env`: Host sessions get the connections and the page's AWS sign-in works. A write window is refused, because write windows need boxes: ``write windows need boxes, which do not work on this computer; run `culibox doctor` to see why``. The websites list is a box's alone and does not apply on Host. See [Security](SECURITY.md#known-limits). On macOS a boxed session goes through the websites list (the list is verified on a Mac; AWS credentials through the broker there are not yet; see [docs/MACOS.md](MACOS.md#every-box)).

**1. Create the connections.** Open **Settings → Credentials**, choose **Add credential → Add AWS accounts**, and pick the host AWS profiles to use as the source profile (the screen can start the SSO sign-in for one that has expired). For each, choose the role, the region and, under **Advanced**, extra egress hosts, S3 read and an elevate role. Saving runs the base-role check below. The connection is stored in `credentials.json` in CuliBox's data directory and takes effect at once: no restart is needed, and a profile or a new session sees it straight away (sessions already running keep the definition they were spawned with).

Connections can also be declared in `config.json`, next to `static_tokens`. These are read at daemon start, so adding or changing one needs a restart. The Credentials screen lists them as defined in `config.json` and does not edit or delete them:

```json
"aws_connections": [
  { "name": "staging-read", "label": "Staging", "description": "Staging account, read-only",
    "source_profile": "acme-sso", "region": "eu-west-1",
    "role_arn": "arn:aws:iam::111111111111:role/agentbox-agent" },
  { "name": "prod-read", "label": "PROD", "prod": true, "description": "Production account; writes need a granted window",
    "source_profile": "acme-sso", "region": "eu-west-1",
    "role_arn": "arn:aws:iam::222222222222:role/agentbox-agent",
    "elevate": { "role_arn": "arn:aws:iam::222222222222:role/agentbox-agent-write", "max_minutes": 30 } }
]
```

Each entry takes `source_profile`, `role_arn`, `region`, `s3_read`, `egress_allow`, `label`, `prod` and `elevate` (see [docs/aws/agent-role](aws/agent-role/README.md) for the roles), plus:

| Field | Rules |
|---|---|
| `name` | Required, unique. `^[a-z0-9][a-z0-9-]{0,62}$`. `default` and `agentbox` are reserved. Profiles refer to the connection by it, and it is the AWS profile name inside the box. |
| `description` | Optional, at most 200 characters, one line. Shown in the UI and in `agentbox-env --list`. |
| `region` | Required for every connection. |
| `mode` | Optional. Absent means the agent role. `"sso_direct"` uses the SSO permission set directly (see [SSO role directly](#sso-role-directly-opt-in)); then `role_arn`, `elevate` and `s3_read` must be left out. |
| `s3_read` | Optional. Buckets (`bucket`) or prefixes (`bucket/prefix/`) whose objects the agent may read; every other object read is denied. General purpose buckets only: S3 Express One Zone directory buckets are never readable through a connection, in the read scope or a write window, whatever this list says. |

**2. Pick them in a profile.** Set the profile's runtime to Box or Host, then tick the connections in the profile's **AWS connections** block. In `config.json` or the profile's JSON, set `"runtime": "box"` or `"host"` explicitly (without it: `aws_connections require runtime: box or host (set it explicitly)`) and list the names:

```json
{ "name": "claude-aws", "bin": "claude", "runtime": "box", "aws_connections": ["staging-read", "prod-read"] }
```

A profile binds at most 16 connections, with no duplicates, and each must be defined. Saving or spawning a profile that names an undefined connection is refused. A connection that a profile still uses cannot be deleted.

**Older profiles with an inline `aws` binding.** Before saved connections, a profile carried its AWS settings inline, as an `"aws": { ... }` object. Such a profile still works unchanged. The UI shows it as **Old-style AWS** and offers **Convert to a connection** (**Move to a saved connection** on the profile page): CuliBox creates a connection from the binding (named after the profile) and points the profile at it, and the profile's next session gets a new box. A profile uses either the inline binding or `aws_connections`, never both, so convert or remove the inline binding before adding connections. Use connections for anything new.

**How the agent uses it.** At start, CuliBox tells a boxed Claude session which credentials it has: the names, which are PROD and how to use each kind. It never tells it a value, an account or a role. `agentbox-env --list` shows the details and each connection's write window, live. Each connection is an AWS profile of the same name inside the box:

```sh
aws s3 ls --profile staging-read
agentbox-env --list              # connections: name, label, prod, account, role, region, write-capable, write window (live), description
aws configure list-profiles      # also lists them
```

```hcl
provider "aws" {
  profile = "staging-read"       # Terraform picks up the profile's region
}
```

- **No default with two or more connections.** A bare `aws` command fails with `agentbox: the default AWS profile has no credentials; pick a connection with --profile <name> or AWS_PROFILE; run agentbox-env --list` (the AWS CLI adds its own error text in front). Terraform without a `profile` shows only a generic "No valid credential sources found"; run `agentbox-env --list` to see the names. With exactly one connection bound, `AWS_PROFILE` is set to it, so a bare `aws` command uses it; a command that asks for the default profile by name (`--profile default`) still gets the message above.
- **Region.** `AWS_REGION` and `AWS_DEFAULT_REGION` are set only when every bound connection shares one region, because they would override each profile's own region. When regions differ they are left unset and each profile supplies its own. Some scripts read only `AWS_REGION`; pass `--region` (or set it for that one command) there.

**Write access.** A connection with `elevate` can be widened to its write role for a fixed window, but only **one connection per session at a time**:

- Granting a different connection while a window is open is refused: drop the first one.
- After you drop a window, the write credentials already issued stay valid until they expire (15 minutes at most). A *different* connection can be granted only after that; the refusal names the time. Granting the same connection again is allowed at once.
- A session that binds any write-capable connection is exclusive: it gets its own box, even if you never grant a window, so no other session can read its credentials from the box's processes.
- Its folder is shared until you grant a window: "+ Shell" and other sessions can open in it. A grant is refused while another box uses the folder (or a folder inside or around it); the refusal names the sessions in that box, so end them first. While the window is open, and while write credentials from a dropped window are still valid, no other box can start in the folder; the refusal says a write window is open and until when. Ending, killing or restarting the session does not shorten this for this CuliBox's boxes. A session that exited with its window still open keeps the window, so the folder stays closed until the window's end time; drop the window to shorten that to the expiry of the credentials already issued. A killed or removed session holds the folder until the write credentials it was given have expired. A restarted session waits too. One that a restart of CuliBox stopped, and that you Restart or bring back with Reopen all, then opens by itself when the wait is over: its row says when (after yet another restart of CuliBox, ask again). After such a restart a folder is closed only when the audit log shows that write access may be left, or cannot say ([how it decides](SECURITY.md#hold-after-restart)). This covers the folder as a workspace only, not as another profile's `context_paths`, and not, once the session's box is gone, a box of another CuliBox instance on the same Docker daemon (see [docs/SECURITY.md](SECURITY.md#known-limits)). Files another session left in the folder are still there when the window opens, so look before you grant (see [docs/SECURITY.md](SECURITY.md)). On a daemon that shares Docker with another CuliBox instance, a box of that instance in the folder still refuses any spawn next to a write-capable session, because this instance cannot see the other's windows.
- `agentbox-env --list` in the box shows the window of each connection, live from CuliBox. It shows until when the window is open and which role new credentials use. In the window's last 16 minutes, new credentials use the base role, which may itself be able to write; write credentials issued before the last 16 minutes stay valid into them (up to the window's end), and the line shows until when. After a drop, it shows until when write credentials already issued stay valid. Within 16 minutes of a CuliBox restart, it shows until when write credentials given before the restart may stay valid, unless the audit log shows that there are none. A connection with no write role says so. It shows `unknown (...)` when it cannot ask CuliBox, never `none`.
- A connection other than the elevated one stays on its own `role_arn` while a window is open, so it can write only if that role can (see the base-role check below).

The elevate block takes these optional limits, which the grant panel and the connection editor show:

| `elevate` field | Effect |
|---|---|
| `allow_iam` | Lets the window change IAM. The agent can then create and use its own roles and change existing ones, so the window's blocks are advisory (see [Known limits](SECURITY.md#known-limits)). |
| `pass_role_prefix` | Roles the window may pass with `iam:PassRole`: only those named `<prefix>*`. Code running as such a role is not bound by the window's blocks (data reads, bucket policies and ACLs). Left out, no role can be passed, so Lambda, ECS and instance-profile applies fail. 3 to 40 role-name characters; `agentbox-`, `aws` and `service-role` stems are refused. |
| `box_bucket_prefix` | Objects in buckets named `<prefix>*` are readable in the window, and those buckets' policies, ACLs and public access blocks can change (config file only). Left out, the window's credentials cannot change any bucket's policy, ACL or public access block; code running as a role passed with `pass_role_prefix` is not bound by that. Directory buckets get no exception. Shared stems such as `aws`, `cdk-` and `sagemaker-` are refused. |

Details and what each one weakens: [docs/aws/agent-role](aws/agent-role/README.md).

**The write guardrail.** The module in [docs/aws/agent-role](aws/agent-role/README.md#write-role-elevation) also creates `agentbox-write-guardrail`, attached to the write role, and `agentbox-workload-boundary`, a permissions boundary for roles the agent creates when `allow_iam` is on. The guardrail denies, in every window, the credential, audit, billing, account-setting and data-sharing calls that the window's size-limited session policy cannot hold. It also denies an irreversible class: deleting databases, instances, volumes, snapshots, backups, VPCs and file systems, scheduling a KMS key's deletion, and deleting backup vaults and recovery points. The grant panel says it as "Cannot delete databases, instances, volumes, snapshots, backups or VPCs, or schedule a key's deletion." **A window needs the guardrail.** At every grant and extend CuliBox checks the write role's policies. If the guardrail is missing, or is an older copy without the irreversible class, the window is refused and the panel says to run `terraform apply` in [docs/aws/agent-role](aws/agent-role/README.md#write-role-elevation) and grant again. If the check cannot answer, the window is refused too, and the panel gives the reason and says to try again; when the check timed out or hit an error, CuliBox tries it twice before it says so (an expired sign-in or missing permissions is not retried). An extend whose check cannot answer may go ahead on the same window's last verified result, when that result is no older than the connection's longest window (60 minutes by default); the audit row then says `_last_verified`. A first grant never does. A refused extend leaves the current window to run to its end. With the guardrail and `allow_iam` off, the window uses a slimmer session policy and the guardrail covers the rest. **Opting out of the irreversible class.** For a throwaway account, set the module's `allow_irreversible_deletes` variable to `true` and apply it. The window then can delete those resources. CuliBox reads this at every grant and does not store it: the grant panel shows a red line, the audit row records `guardrail` as `deletes_allowed`, `culibox doctor` warns, and a connection marked `prod: true` refuses windows on that account. With `allow_iam` on the window always uses the full session policy, a role or user the agent creates must carry the boundary, and the check also reads the boundary: one that does not deny the irreversible class and has no opt-out marker refuses the window. An existing role without the boundary can still be changed (see Known limits). A write role set up before this change needs one re-apply of the module ([Upgrading](UPGRADING.md#upgrading-to-a-culibox-with-392-re-apply-the-agent-role-module)). Details and limits: [docs/aws/agent-role](aws/agent-role/README.md#write-role-elevation) and [Known limits](SECURITY.md#known-limits).

Read-only comes from the role, not from CuliBox: point each connection's `role_arn` at a read-only role and put write access only in `elevate.role_arn`. The session policy CuliBox adds narrows data reads; it does not remove writes, so a connection whose `role_arn` can write can write at any time.

**Base-role check.** At spawn, CuliBox asks each base role whether it can write. It runs IAM policy simulation of 11 broad write actions (`s3:PutObject`, `s3:DeleteObject`, `s3:CreateBucket`, `ec2:RunInstances`, `ec2:TerminateInstances`, `iam:CreateUser`, `iam:AttachRolePolicy`, `lambda:UpdateFunctionCode`, `rds:DeleteDBInstance`, `dynamodb:PutItem`, `cloudformation:CreateStack`) with the role's own credentials. The UI, `agentbox-env --list` and `culibox doctor` then show one of:

- **role can write**, with the allowed actions.
- **no broad writes found**.
- **unverified**, with a short reason: `SSO expired`, `assume-role denied`, `role cannot simulate itself`, `timed out`, `check failed`, `not checked` or `probe disabled`.

"No broad writes found" is not proof of read-only. A write grant scoped to one resource or behind a condition is not detected, and permission boundaries and SCPs count only as far as IAM simulation evaluates them.

The result is fixed at spawn and cached for up to 1 hour. Respawn to pick up a role change. An unverified result is checked again after the next successful base (non-elevated) credential mint for that connection, for example after an SSO sign-in. The exceptions are `role cannot simulate itself` and `assume-role denied`: a sign-in cannot fix those, so the check stops. Fix the role, then respawn. When the role's trust policy does not trust the signer, the check shows **Copy request for the admin**: it copies a message that names the signer (its ARN when AWS can tell, else the SSO pattern or the AWS profile) and the role, and asks for `sts:AssumeRole` and `sts:SetSourceIdentity` on that role for read-only use. The message holds ARNs and a profile name only, no secret. A custom role needs `iam:SimulatePrincipalPolicy` on itself (`ReadOnlyAccess` includes it). The check only warns. It does not refuse a spawn. (A connection in `sso_direct` mode has no agent role; it gets the read-only gate below instead, which does refuse.)

### Limits and operations

- **Host and your own login.** For a Host session, "your login" for AWS (Change on the Host card, offered for every project that binds AWS; the default stays the connections) drops every connection of the profile at once (and the legacy inline `aws` binding). You cannot keep one connection and use your own login for the others. The choice is made per spawn, kept by Restart, and audited as `host_own_login`.
- Connections made on the Credentials screen apply at once. Connections declared in `config.json` are read at daemon start only: edit the file and restart CuliBox. A running session keeps the definition it was spawned with until you kill it, including a connection you have since removed; saving or spawning a profile that names a removed connection is refused.
- Each connection signs in through its own `source_profile`. If connections use different SSO sessions and one expires, only that connection's credential requests fail, and the UI shows which source to sign in to.
- `culibox doctor` prints one `aws-connection <name>` line per connection: whether the `source_profile` exists in the host's AWS config (a missing one fails), whether its SSO login is valid or expired (checked once per SSO session, so connections sharing a login cost one check), and whether the connection can be elevated. It reads the shell's own AWS config, not the daemon's environment. A second line, `aws-connection <name> base role`, runs the base-role check above; a connection with `elevate` gets a third, `aws-connection <name> write guardrail`, which is a PASS when the write role carries the current guardrail, a FAIL when it is missing or outdated (a window will be refused; the line names the fix), and a WARN when the check could not run or the account allows deletes (a FAIL for a connection marked `prod: true`); inline `aws` bindings (from `config.json` and the profile store) get `aws-binding <profile>`. A base role that can write, or one that could not be checked, is a WARN; none found is a PASS. The base-role check is never a FAIL.
- **The Sign-in column** on the Credentials screen reads the host's SSO token cache (`~/.aws/sso/cache`, in the profile's sso_session or start URL key; the AWS config comes from `AWS_CONFIG_FILE` when set), with no AWS call. **Signed in** (green, with the expiry) means a cached token that has not expired. **Sign-in expired** (amber) is an expired one that cannot be renewed; **Renews on use** is an expired session token the SDK can refresh, with a client registration that has not lapsed (whether the refresh still works is only known by asking AWS, so it is not green); **Not signed in** has no cache file; **Unknown** could not be read; **Not SSO** is a static-key or other non-SSO source profile (the AWS SDK's own order decides: static keys win over an sso_session; an `sso_direct` connection needs a pure SSO profile, so it shows **Not an SSO profile** otherwise); **SSO profile incomplete** has SSO settings that are missing (a start URL, region, account or role) or that do not match its sso-session (a different start URL or region); **Profile not found** is a source profile missing from the AWS config. Only the state and the expiry reach the browser, never a token. It is a local read, so a token revoked on the AWS side still shows as signed in until its expiry.
- **Before a session needs it.** New session shows the same sign-in state for each connection the profile uses, under "This agent will be able to", and offers **Sign in** when the sign-in has expired, was never made, or ends within 15 minutes. It is the same device sign-in as the Credentials screen. The **Sign in** button is on the desktop only; on the phone, New session shows the sign-in state as text (for example "Sign-in: expires in 7 min") and no button. A running session's Access view shows "expires in N min" in its SSO column when less than an hour is left, read for the source profile that session recorded when it started. The text is bold under 15 minutes and green above that, never amber, and the column offers **Sign in** when the sign-in has expired, was never made, or ends within 15 minutes. It signs in through the session's own route, which starts the sign-in for the profile the session recorded, and draws the same address and code under the row. The phone has no Access view.
- **Rolling back to an older binary (operator step).** An older CuliBox ignores the `aws_connections` key, so a profile that uses it spawns **unbound**: no AWS credentials, and also no websites list, so its box reaches any public website like any unbound profile. Saving such a profile in the old UI drops the key permanently, and restored sessions get a fresh box. So before rolling back, kill every session that uses `aws_connections`, and do not edit those profiles in the old UI until you roll forward. Profiles with an older inline `aws` binding are unaffected.

## Apps that run without a sign-in

An app's run on a schedule needs your AWS sign-in to be live. With `apps_unattended` on (off by default, [CONFIG](CONFIG.md)) you can let the apps of one connection run without it. **This is not tested on real AWS yet.** Read [Security](SECURITY.md#apps-and-their-aws-access) first: removing your SSO access does not stop apps that run this way, and the key that lets them in is on this computer.

It works for a connection that uses an agent role, not for `sso_direct`, and needs at least one app turned on for that connection. Each app keeps its approval and the date it ends.

1. Set `"apps_unattended": true` in `config.json` and restart CuliBox.
2. In Settings, Credentials, the connection's line reads "Runs without you: off". Press *Manage*, then *Set up*.
3. The page shows a Terraform file, `culibox-<connection>.tf`. Put it in a folder of its own and apply it with your own sign-in to that account:

```bash
terraform init
AWS_PROFILE=my-profile terraform apply
```

Put the name of your own AWS profile for that account in place of `my-profile`. The file refuses any other account.

4. Keep the folder. Terraform needs its state to change or remove this later.
5. If a connection of that account writes through a different write role than this connection does, or has `elevate.allow_iam`, first run `terraform apply` in [docs/aws/agent-role](aws/agent-role/README.md) with its current files. *Check* fails until then.
6. Press *Check*. If it cannot find what the file made, paste what `terraform output culibox_unattended` prints into the box and press *Check* again. When it lists roles that another IAM Roles Anywhere profile could open with CuliBox's certificate, read them and accept each one, or fix them in AWS first.
7. Press *Turn on*. It is refused while a write window is open on that account.

**What the file adds** to the account. There is no secret in it.

- a trust anchor, `agentbox-apps-<id>`, holding CuliBox's public certificate;
- one role for each app and list of reads, `agentbox-app-<app>-<id>-<hash>`, which allows that list and nothing else;
- a profile, `agentbox-apps-<id>`, which opens those roles and no other, for 15 minutes at a time;
- when the connection has a write role, the policy `agentbox-app-trust-<id>` on it, so that a write window cannot change any of this.

**Only from your addresses.** The file has a variable, `only_from`. With it set to your public address ranges, the apps' reads work only from there. Put it in `terraform.tfvars` in the same folder, so that the next file keeps it:

```hcl
only_from = ["203.0.113.7/32"]
```

Then run `terraform apply`, *Check* and *Turn on*. *Check* lists the addresses while the limit is on, but cannot test them: a wrong address shows when an app's reads fail. When the limit is gone or changed after *Turn on*, the weekly check stops the apps until you press *Check* and *Turn on*.

**When the apps change.** A new app, or one that asks for more reads, needs the new file: apply it in the same folder, then press *Check* and *Turn on*. Until then what the applied file does not cover is refused, and the other apps go on.

**Write windows.** From *Turn on* to *Turn off*, a write window on any connection of that account opens only when its write role cannot change the above. The file does that for this connection's write role, and step 5 covers the others.

**When something is wrong** the line reads "Runs without you: broken"; press *Fix* to see what to do. The card of each app on that connection says so too, with the same *Fix*, and *Turn off* beside it. The apps on that connection do not run until it is mended. Some changes only take something away, for example a trust anchor that was disabled. CuliBox looks at those again about every hour while you are signed in, and when all is as it was, the apps go on without a press. They never go back to your sign-in by themselves; *Turn off* does that.

**A new certificate.** The certificate is good for two years, and the page warns 60 days before it ends. Press *Turn off*, then *Set up*, replace the old file in the folder with the new one, run `terraform apply` as in step 3, then *Check* and *Turn on*. Until then the apps need your AWS sign-in.

**Removing it all.**

1. Press *Turn off* on the connection. CuliBox deletes its key on this computer, and the apps on the connection need your AWS sign-in again.
2. In the folder with the file, run:

```bash
AWS_PROFILE=my-profile terraform destroy
```

Until then what the file made stays in AWS. If the key may have been copied, disable or delete the trust anchor in AWS at once, and any other trust anchor that holds CuliBox's certificate: *Turn off* does not end a copy.

## SSO role directly (opt-in)

The recommended way to give an agent AWS access is the **agent role**: a role you create (see [docs/aws/agent-role](aws/agent-role/README.md)), assumed for 15 minutes at a time with a session policy that narrows it, and recorded in CloudTrail as the agent session. That stays the default.

In some accounts you cannot create that role. For those, a connection can opt in to **`"mode": "sso_direct"`** (on the Credentials screen, "SSO role directly" next to "Agent role (recommended)" under "Credentials the agent gets"): the agent is given your SSO permission set's own credentials. It is meant for permission sets that are **read-only**, and CuliBox uses it only when the gate passes or you have acknowledged its result as full access (see "Acknowledged full access" below): a check of the permission set's own identity policies (see "What the gate does not see" below).

In `config.json` the same connection reads:

```json
"aws_connections": [
  { "name": "company-read", "label": "Company, read-only", "mode": "sso_direct",
    "source_profile": "company-sso", "region": "eu-west-1" }
]
```

The UI states what you give up:

> SSO role directly: the agent gets your permission set's own credentials, valid for up to N h. CloudTrail shows you, not the agent, and they cannot be revoked when the session ends. A permission set that is not read-only needs an acknowledgement and then has full access.

- **No session policy, no S3-read scoping, no elevate.** For a session nothing narrows the permission set, and a write window cannot be granted in this mode.
- **An app run can be limited.** With `apps_scoped_sso` on (off by default, **not tested on real AWS yet**) CuliBox asks AWS to limit the credential of an app run to the app's own reads, with `sts:GetScopedCredentials` in the connection's region. The permission set must allow that action. An app that was never limited runs as before when AWS does not limit it, and its card says "Not limited to these reads". An app that was limited once does not run without the limit until you allow it, also after you turn the setting off.
- **Long-lived.** Credentials keep the expiry of your SSO role credentials (up to N hours), not 15 minutes, and cannot be revoked when the agent session ends.
- **No agent attribution.** CloudTrail shows you, not an `agentbox-*` session.
- **SSO profiles only.** The `source_profile` must be a plain IAM Identity Center profile. Static keys, a `credential_process` or an assume-role chain are refused, so no long-lived key is ever handed out.

**The read-only gate.** CuliBox reads the permission set's own inline and attached policies. Every Allow must be a read verb or a reviewed non-standard one, only an unconditional `Resource: "*"` Deny removes an Allow, and a screen over an embedded catalog of AWS actions, plus a reviewed list of secret-returning reads, requires credential-minting and secret-returning actions to be denied. An IAM policy simulation then confirms that writes, side-effecting reads (such as `sqs:ReceiveMessage`) and those actions are denied. The gate runs when you save, when a session spawns, in `culibox doctor`, and on **every** credential mint (a refresh, about 5 minutes before expiry, is a mint). A permission set that gains a write mid-session is refused at the next mint; credentials already issued keep working until they expire (up to N hours), under the permission set's current policy, because the gate only re-checks at a mint. Anything it cannot verify (SSO expired, a timeout, a missing IAM read permission) refuses, except that a refusal for breadth, a missing policy read, an unevaluable condition or a permission set that cannot simulate itself can be acknowledged (below). The refusal lists every action that failed.

**`ReadOnlyAccess` alone is refused.** It allows `sqs:ReceiveMessage`, `ec2:GetPasswordData`, ECR and CodeArtifact authorization tokens and more, about 270 actions in all. Add an inline Deny to the same permission set that denies them unconditionally (no `Condition`, `Resource: "*"`); a tag- or principal-based exception is refused. The refusal message gives the list to write the guardrail from, and [docs/aws/agent-role](aws/agent-role/README.md#sso-direct-mode-read-only-permission-sets) has an example and the permission set's own IAM read requirements. One exception keeps API Gateway readable: `apigateway:GET` returns API key values only on the key paths, so it also passes when an unconditional Deny of `apigateway:GET` names `arn:aws:apigateway:*::/apikeys*` and `arn:aws:apigateway:*::/usageplans/*/keys*` (with your partition written out in place of `aws`; every region, no `Condition`, no `NotResource`). The gate checks those Resource patterns itself, then confirms with a simulation on those paths.

**Acknowledged full access.** If you cannot use a read-only permission set, the Credentials screen lets you acknowledge a refusal for breadth (`not_read_only`), a policy it could not fully read (`missing_permissions`), a condition it could not evaluate (`missing_context`) or a permission set that cannot run `iam:SimulatePrincipalPolicy` on itself (`simulate_denied`). The connection then has **full access**: it is labelled "Full access: no read-only default, no write window" everywhere it shows, on Box and on Host. Identity refusals, an expired sign-in, a timeout or other error (also when it cut short a check that had already found refused patterns: check again), a failed role assume, the inline `aws` binding and anything set in `config.json` can never be acknowledged; a connection defined in `config.json` must be re-created on the Credentials screen to be acknowledged. A new refused item or missing permission needs a new acknowledgement, and one for `NotAction`, a missing `Action` or `simulate_denied` is pinned to the policy contents, so any policy change needs a new one. One made from `missing_permissions` covers whatever the permission set allows, now or later, while the policy stays unreadable to the gate; if it becomes readable and the gate finds refused patterns, a new acknowledgement is needed. A running session keeps the acknowledgement it was spawned with: respawn after acknowledging again, and end running sessions after withdrawing one. The agent role stays the recommended default. Details: [docs/aws/agent-role](aws/agent-role/README.md#acknowledged-full-access).

**What the gate does not see.** This is a check of the permission set's identity policies, not a guarantee.

- Resource-based policies (bucket, queue and key policies) are invisible: AWS cannot simulate them for roles.
- Denies that live only in an SCP or a permission boundary do not count.
- Secrets stored in configuration (Lambda environment variables, EC2 user data and launch templates, CloudFront origin headers, SSM parameters, and, with `apigateway:GET` allowed outside the key paths, API Gateway stage variables and integration static parameters) are only reported by the data-read report or not at all, never blocked.
- Performance Insights reads (`pi:DescribeDimensionKeys`, `pi:GetDimensionKeyDetails`) return SQL text, which can hold literals such as a password in an `ALTER ROLE` statement. Like secrets put in configuration, the gate does not screen it.
- The gate reads the source profile's settings from the host's AWS config, including `endpoint_url`. A local endpoint set on that profile answers the gate too.
- The list of reads that return secrets is kept by hand and is not complete. Some reads whose replies may carry a secret are deliberately not blocked, because a deny would remove a core read: Redshift and RDS `PendingModifiedValues.MasterUserPassword`, which AWS documents as a response field and which may be masked (not verified against live AWS), EC2 VPN `PreSharedKey`, and DMS and DataSync `Password`.
- Actions AWS adds after the catalog snapshot (2026-10-30) are unscreened under a wildcard the permission set already allows, until it is refreshed with `go run ./internal/awsprobe/gencatalog`.

Prefer the agent role whenever you can create it. The account guidance in [docs/aws/agent-role](aws/agent-role/README.md#which-accounts) applies to this mode too.
