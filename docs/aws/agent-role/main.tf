terraform {
  required_providers {
    aws = { source = "hashicorp/aws", version = "~> 6.0" }
  }
}

variable "sso_permission_sets" {
  type        = list(string)
  description = "Permission-set names whose SSO roles may mint agent credentials, e.g. [\"AdministratorAccess\"]."
}

variable "role_name" {
  type    = string
  default = "agentbox-agent"
}

data "aws_caller_identity" "this" {}

data "aws_partition" "this" {}

variable "write_role_name" {
  type    = string
  default = "agentbox-agent-write"
}

variable "allow_irreversible_deletes" {
  type        = bool
  default     = false
  description = "true leaves out the CuliBox deny on deleting databases, instances, volumes, snapshots, backups, VPCs and KMS keys: write windows on this account can then delete them. CuliBox shows it in red and refuses windows for connections marked prod."
}

variable "write_policy_arns" {
  type        = list(string)
  description = "Managed policies on the write role, besides the agentbox-write-guardrail policy this template creates and attaches. The elevated session policy (M3b) trims IAM writes unless allow_iam, and always denies credential minting, edits to agentbox-* roles, CloudTrail changes and iam:PassRole (except on roles named elevate.pass_role_prefix*); the guardrail denies the same classes without the session policy's 2,048-character limit."
  default = [
    "arn:aws:iam::aws:policy/PowerUserAccess",
    "arn:aws:iam::aws:policy/IAMFullAccess",
  ]
}

locals {
  account   = data.aws_caller_identity.this.account_id
  partition = data.aws_partition.this.partition
  # The two policy ARNs are built from the account and partition, not read from
  # the aws_iam_policy resources: the guardrail names the boundary and itself,
  # so reading them back would be a dependency cycle. A policy's ARN is fixed by
  # its name (default path "/").
  guardrail_name = "agentbox-write-guardrail"
  boundary_name  = "agentbox-workload-boundary"
  guardrail_arn  = "arn:${local.partition}:iam::${local.account}:policy/${local.guardrail_name}"
  boundary_arn   = "arn:${local.partition}:iam::${local.account}:policy/${local.boundary_name}"
  # One trust policy for both roles: only the named SSO permission sets, and only
  # with SourceIdentity = agentbox-<session>.
  agent_trust = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { AWS = "arn:aws:iam::${local.account}:root" }
      Action    = ["sts:AssumeRole", "sts:SetSourceIdentity"]
      Condition = {
        ArnLike    = { "aws:PrincipalArn" = [for p in var.sso_permission_sets : "arn:aws:iam::${local.account}:role/aws-reserved/sso.amazonaws.com/*AWSReservedSSO_${p}_*"] }
        StringLike = { "sts:SourceIdentity" = "agentbox-*" }
      }
    }]
  })
}

# The agent identity. CuliBox assumes it from the engineer's SSO role with a
# session policy and SourceIdentity = agentbox-<session>, so CloudTrail shows the
# agent, not the human. ReadOnlyAccess is the ceiling; the session policy narrows it.
resource "aws_iam_role" "agent" {
  name                 = var.role_name
  max_session_duration = 3600
  assume_role_policy   = local.agent_trust
}

resource "aws_iam_role_policy_attachment" "readonly" {
  role       = aws_iam_role.agent.name
  policy_arn = "arn:aws:iam::aws:policy/ReadOnlyAccess"
}

output "role_arn" {
  value = aws_iam_role.agent.arn
}

# The write identity (M3b). Only a human grant in the CuliBox UI mints it, for
# 15 minutes at a time and never past the grant's window; the session policy
# narrows it further.
resource "aws_iam_role" "agent_write" {
  name                 = var.write_role_name
  max_session_duration = 3600
  assume_role_policy   = local.agent_trust
}

resource "aws_iam_role_policy_attachment" "write" {
  for_each   = toset(var.write_policy_arns)
  role       = aws_iam_role.agent_write.name
  policy_arn = each.value
}

output "write_role_arn" {
  value = aws_iam_role.agent_write.arn
}

# The write-window guardrail (#331). The elevated session policy is at STS's
# 2,048-character limit, so the denies that do not depend on a connection's
# config live here, in a managed policy attached to the write role (6,144
# characters). The session policy cannot take them away, and an agent with
# allow_iam cannot remove them (CuliBoxPoliciesKept, CuliBoxGuardrailAttached,
# and the session policy's iam:* deny on agentbox-* roles). Unless
# allow_irreversible_deletes is true it also denies a fixed class of irreversible
# deletes (#392). Changes to IAM Roles Anywhere and to agentbox-* roles and
# policies are denied so that a window cannot change what lets apps run without a
# sign-in (CuliBoxAppTrustKept, CuliBoxAppRolesKept).
resource "aws_iam_policy" "write_guardrail" {
  name        = local.guardrail_name
  description = "CuliBox write window: credential, audit, billing, account and data-sharing denies the session policy has no room for."
  policy = templatefile("${path.module}/guardrail.json.tftpl", {
    partition                  = local.partition
    account                    = local.account
    guardrail_arn              = local.guardrail_arn
    boundary_arn               = local.boundary_arn
    allow_irreversible_deletes = var.allow_irreversible_deletes
  })
}

resource "aws_iam_role_policy_attachment" "write_guardrail" {
  role       = aws_iam_role.agent_write.name
  policy_arn = aws_iam_policy.write_guardrail.arn
}

# The permissions boundary for roles and users the agent creates when allow_iam
# is on (the guardrail refuses a create without it): Allow everything, minus the
# account-integrity denies and the boundary's own protection.
resource "aws_iam_policy" "workload_boundary" {
  name        = local.boundary_name
  description = "CuliBox permissions boundary for roles and users an agent creates: no credential minting, no audit, billing or account changes, no unbounded roles."
  policy = templatefile("${path.module}/boundary.json.tftpl", {
    partition                  = local.partition
    account                    = local.account
    guardrail_arn              = local.guardrail_arn
    boundary_arn               = local.boundary_arn
    allow_irreversible_deletes = var.allow_irreversible_deletes
  })
}

output "write_guardrail_arn" {
  value = aws_iam_policy.write_guardrail.arn
}

output "workload_boundary_arn" {
  value = aws_iam_policy.workload_boundary.arn
}
