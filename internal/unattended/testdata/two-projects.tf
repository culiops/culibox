# CuliBox: lets your apps read AWS when nobody is signed in.
#
# Account 111122223333, region us-east-1, setup 9f8e7d6c.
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
#
# There is no secret in this file. The key stays with CuliBox.

terraform {
  required_providers {
    aws = { source = "hashicorp/aws", version = "~> 6.0" }
  }
}

provider "aws" {
  region              = "us-east-1"
  allowed_account_ids = ["111122223333"]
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
    "agentbox-app-1cost-9f8e7d6c-61e73831" = {
      app = "1cost"
      actions = [
        "ce:GetCostAndUsage",
        "ec2:DescribeVolumes",
        "rds:DescribeDBInstances",
      ]
    }
    "agentbox-app-1cost-9f8e7d6c-cfcff51d" = {
      app = "1cost"
      actions = [
        "ce:GetCostAndUsage",
        "ce:GetCostForecast",
      ]
    }
    "agentbox-app-idle_check-9f8e7d6c-6f3c8cb2" = {
      app = "idle_check"
      actions = [
        "cloudwatch:GetMetricData",
        "ec2:DescribeInstances",
      ]
    }
  }
}

# 1. The trust anchor. This is CuliBox's public certificate.
resource "aws_rolesanywhere_trust_anchor" "apps" {
  name    = "agentbox-apps-9f8e7d6c"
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
  name             = "agentbox-apps-9f8e7d6c"
  enabled          = true
  duration_seconds = 900
  role_arns        = [for role in aws_iam_role.app : role.arn]
}

# CuliBox finds these by itself. If it cannot, it asks for this output.
output "culibox_unattended" {
  value = jsonencode({
    id               = "9f8e7d6c"
    account          = "111122223333"
    region           = "us-east-1"
    trust_anchor_arn = aws_rolesanywhere_trust_anchor.apps.arn
    profile_arn      = aws_rolesanywhere_profile.apps.arn
    role_arns        = [for role in aws_iam_role.app : role.arn]
  })
}
