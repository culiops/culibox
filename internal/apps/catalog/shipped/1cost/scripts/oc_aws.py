"""AWS constants for the app. The fetch code that uses them is added where it is built."""

# Cost Explorer lives in us-east-1 only; the CLI call passes it explicitly.
CE_REGION = "us-east-1"

# The CloudTrail regions the app may call, so its egress list can be static.
# Source: the "aws" partition of botocore/data/endpoints.json in AWS CLI 2.40.3
# (/usr/local/aws-cli/v2/2.40.3/dist/awscli/botocore/data/endpoints.json),
# measured 2026-12-21. Not read at runtime: the manifest egress must match this
# tuple (test_manifest) and the installed CLI (test_paid), so an image bump that
# adds a region fails a test instead of being silently refused at the proxy.
TRAIL_REGIONS = (
    "af-south-1",
    "ap-east-1",
    "ap-east-2",
    "ap-northeast-1",
    "ap-northeast-2",
    "ap-northeast-3",
    "ap-south-1",
    "ap-south-2",
    "ap-southeast-1",
    "ap-southeast-2",
    "ap-southeast-3",
    "ap-southeast-4",
    "ap-southeast-5",
    "ap-southeast-6",
    "ap-southeast-7",
    "ca-central-1",
    "ca-west-1",
    "eu-central-1",
    "eu-central-2",
    "eu-north-1",
    "eu-south-1",
    "eu-south-2",
    "eu-west-1",
    "eu-west-2",
    "eu-west-3",
    "il-central-1",
    "me-central-1",
    "me-south-1",
    "mx-central-1",
    "sa-east-1",
    "us-east-1",
    "us-east-2",
    "us-west-1",
    "us-west-2",
)

MAX_CE_PAGES = 10
MAX_TRAIL_PAGES = 3
