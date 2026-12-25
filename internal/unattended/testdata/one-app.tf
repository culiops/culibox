# CuliBox: lets your apps read AWS when nobody is signed in.
#
# Account 123456789012, region ap-southeast-1, setup 0a1b2c3d.
#
# Put this file in a folder of its own and apply it with your own sign-in:
#   terraform init
#   terraform apply
# Keep the folder: Terraform needs its state to change or remove this later.
#
# What it adds, all under names that start with "agentbox-":
#   1. a trust anchor: AWS accepts certificates that this CuliBox signs
#   2. one role for each app and list of reads, which allows that list only
#   3. a profile: it opens those roles and no other, for 15 minutes at a time
#   4. a policy on the write role agentbox-agent-write: a write window
#      cannot change any of this
#
# There is no secret in this file. The key stays with CuliBox.

terraform {
  required_providers {
    aws = { source = "hashicorp/aws", version = "~> 6.0" }
  }
}

provider "aws" {
  region              = "ap-southeast-1"
  allowed_account_ids = ["123456789012"]
}

variable "only_from" {
  type        = list(string)
  default     = []
  description = "Public address ranges the apps may call AWS from, for example [\"203.0.113.7/32\"]. Empty means any address."

  validation {
    condition     = alltrue([for range in var.only_from : can(cidrhost(range, 0))])
    error_message = "Write each entry as an address range, for example 203.0.113.7/32."
  }
}

# Each app role, and every AWS action it allows. All of them are reads.
locals {
  app_roles = {
    "agentbox-app-1cost-0a1b2c3d-953cb478" = {
      app = "1cost"
      actions = [
        "ce:GetCostAndUsage",
        "ce:GetCostForecast",
        "ec2:DescribeVolumes",
      ]
    }
  }
}

# 1. The trust anchor. This is CuliBox's public certificate.
resource "aws_rolesanywhere_trust_anchor" "apps" {
  name    = "agentbox-apps-0a1b2c3d"
  enabled = true

  source {
    source_type = "CERTIFICATE_BUNDLE"
    source_data {
      x509_certificate_data = <<-PEM
      -----BEGIN CERTIFICATE-----
      MIIBmzCCAUGgAwIBAgIUJYxqB5vjds2xlFI1RM/sR0wwarwwCgYIKoZIzj0EAwIw
      GzEZMBcGA1UEAwwQQ3VsaUJveCBhcHAgcnVuczAeFw0yNjEyMjQxNDUzNTJaFw0y
      ODEyMjMxNDUzNTJaMBsxGTAXBgNVBAMMEEN1bGlCb3ggYXBwIHJ1bnMwWTATBgcq
      hkjOPQIBBggqhkjOPQMBBwNCAAT5rs4uR4JYh/tG8/HVwc4BY1LgHc089D67B6N2
      GVyT3KgKZtoh14V03sSSo+oR+3Dm5b1uB7T4jgtWtSiND98to2MwYTAdBgNVHQ4E
      FgQUCK2s5yxvjGiAkgYKMmHsVZ4XVtcwHwYDVR0jBBgwFoAUCK2s5yxvjGiAkgYK
      MmHsVZ4XVtcwDwYDVR0TAQH/BAUwAwEB/zAOBgNVHQ8BAf8EBAMCAgQwCgYIKoZI
      zj0EAwIDSAAwRQIhAKwJhuglWXNYf9TA6f7N/7M28f8j7XjqYbzbj6nM263EAiAd
      zHOSQhrLl07yRm/KWqq+y5z4n3QQPhwCj0Yt2K4axw==
      -----END CERTIFICATE-----
      PEM
    }
  }
}

# 2. The app roles. Each accepts only this trust anchor, and only the
#    certificate made for its own app.
resource "aws_iam_role" "app" {
  for_each = local.app_roles

  name        = each.key
  description = "CuliBox app ${each.value.app}, reads only, used when nobody is signed in."

  assume_role_policy = <<-JSON
  {
    "Version": "2012-10-17",
    "Statement": [
      {
        "Effect": "Allow",
        "Principal": {
          "Service": "rolesanywhere.amazonaws.com"
        },
        "Action": [
          "sts:AssumeRole",
          "sts:TagSession",
          "sts:SetSourceIdentity"
        ],
        "Condition": {
          "ArnEquals": {
            "aws:SourceArn": "${aws_rolesanywhere_trust_anchor.apps.arn}"
          },
          "StringEquals": {
            "aws:PrincipalTag/x509Subject/CN": "culibox-app-${each.value.app}"
          }
        }
      }
    ]
  }
  JSON
}

# The one policy of each role: its list of reads. With only_from set, the list
# works only from those addresses.
locals {
  app_reads = {
    for name, role in local.app_roles : name => jsonencode({
      Version = "2012-10-17"
      Statement = [merge(
        {
          Effect   = "Allow"
          Action   = role.actions
          Resource = "*"
        },
        { for key, value in { Condition = { IpAddress = { "aws:SourceIp" = var.only_from } } } : key => value if length(var.only_from) > 0 },
      )]
    })
  }
}

resource "aws_iam_role_policy" "app" {
  for_each = local.app_roles

  name   = "reads"
  role   = aws_iam_role.app[each.key].name
  policy = local.app_reads[each.key]

  lifecycle {
    precondition {
      condition     = length(local.app_reads[each.key]) <= 10240
      error_message = "only_from is too long: with it, the policy of ${each.key} passes the 10240 characters AWS takes. Use fewer or wider address ranges."
    }
  }
}

# 3. The profile. A certificate opens a role only through a profile that lists it.
resource "aws_rolesanywhere_profile" "apps" {
  name             = "agentbox-apps-0a1b2c3d"
  enabled          = true
  duration_seconds = 900
  role_arns        = [for role in aws_iam_role.app : role.arn]
}

# 4. What a write window may not do: change IAM Roles Anywhere, change a role or
#    a policy named agentbox-*, or take this policy off its role.
resource "aws_iam_policy" "app_trust" {
  name        = "agentbox-app-trust-0a1b2c3d"
  description = "CuliBox: a write window cannot change what lets apps read AWS without a sign-in."
  policy      = <<-JSON
  {
    "Version": "2012-10-17",
    "Statement": [
      {
        "Sid": "CuliBoxAppTrustKept",
        "Effect": "Deny",
        "Action": [
          "rolesanywhere:Create*",
          "rolesanywhere:Delete*",
          "rolesanywhere:Disable*",
          "rolesanywhere:Enable*",
          "rolesanywhere:Import*",
          "rolesanywhere:Put*",
          "rolesanywhere:Reset*",
          "rolesanywhere:Tag*",
          "rolesanywhere:Untag*",
          "rolesanywhere:Update*"
        ],
        "Resource": "*"
      },
      {
        "Sid": "CuliBoxAppRolesKept",
        "Effect": "Deny",
        "Action": [
          "iam:Attach*",
          "iam:Create*",
          "iam:Delete*",
          "iam:Detach*",
          "iam:Put*",
          "iam:Set*",
          "iam:Tag*",
          "iam:Untag*",
          "iam:Update*"
        ],
        "Resource": [
          "arn:aws:iam::123456789012:role/agentbox-*",
          "arn:aws:iam::123456789012:policy/agentbox-*"
        ]
      },
      {
        "Sid": "CuliBoxAppTrustAttached",
        "Effect": "Deny",
        "Action": "iam:DetachRolePolicy",
        "Resource": "*",
        "Condition": {
          "StringEquals": {
            "iam:PolicyARN": "arn:aws:iam::123456789012:policy/agentbox-app-trust-0a1b2c3d"
          }
        }
      }
    ]
  }
  JSON
}

resource "aws_iam_role_policy_attachment" "app_trust" {
  role       = "agentbox-agent-write"
  policy_arn = aws_iam_policy.app_trust.arn
}

# CuliBox finds these by itself. If it cannot, it asks for this output.
output "culibox_unattended" {
  value = jsonencode({
    id               = "0a1b2c3d"
    account          = "123456789012"
    region           = "ap-southeast-1"
    trust_anchor_arn = aws_rolesanywhere_trust_anchor.apps.arn
    profile_arn      = aws_rolesanywhere_profile.apps.arn
    role_arns        = [for role in aws_iam_role.app : role.arn]
  })
}
