package awsprobe

import (
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/awsscope"
)

func TestAppRead(t *testing.T) {
	for _, a := range []string{
		"ce:GetCostAndUsage", "ce:GetAnomalies", "ce:GetCostForecast", "cloudtrail:LookupEvents",
		"sts:GetCallerIdentity", "ec2:DescribeInstances",
		// Not a read verb, but reviewed: by its own entry, and by a pattern.
		"access-analyzer:ValidatePolicy", "ecr:BatchCheckLayerAvailability",
	} {
		for _, v := range []string{a, strings.ToLower(a)} {
			if err := AppRead(v); err != nil {
				t.Errorf("AppRead(%q) = %v, want allowed", v, err)
			}
		}
	}

	refused := map[string][]string{
		"writes": {"ssm:SendCommand", "ec2:TerminateInstances", "lambda:InvokeFunction", "iam:PassRole",
			"kms:CreateGrant", "s3:PutBucketPolicy", "codebuild:StartBuild"},
		"credentials": {"ecr:GetAuthorizationToken", "ec2:GetPasswordData", "sts:AssumeRole", "sts:GetFederationToken",
			"sts:GetSessionToken", "sts:GetScopedCredentials", "sts:GetAccessKeyInfo", "lambda:GetFunction",
			"cognito-idp:DescribeUserPoolClient", "cognito-idp:DescribeIdentityProvider"},
		"not exact or unknown": {"s3:*", "ce:Get*", "ce:GetCostAndUsag?", "*", "nosuch:GetThing", "ce:GetNoSuchThing", "",
			"ce", "ce:", ":GetCostAndUsage", "GetCostAndUsage", " ce:GetCostAndUsage", "ce:GetCostAndUsage\n"},
		// Nothing else may stand behind the check, so it refuses what the
		// step's session policy denies as well.
		"what the session policy denies": {"secretsmanager:GetSecretValue", "ssm:GetParameter", "ssm:GetParameterHistory",
			"dynamodb:GetItem", "dynamodb:Query", "dynamodb:PartiQLSelect", "dynamodb:GetRecords", "s3:GetObject",
			"s3:GetObjectVersion", "s3:GetDataAccess", "s3express:CreateSession", "kms:Decrypt",
			"s3:GetObjectVersionForReplication"},
		"reads that change something": {"states:GetActivityTask", "cognito-identity:GetId"},
		"reads that return a secret": {"quicksight:GetIdentityContext", "mobiletargeting:GetGcmChannel",
			"iotwireless:GetWirelessDevice", "ec2:DescribeVpnConnections", "ec2:GetVpnConnectionDeviceSampleConfiguration",
			"profile:GetUploadJobPath", "wickr:GetOidcInfo", "wickr:GetOpentdfConfig", "glue:GetJob", "glue:GetJobs",
			"glue:BatchGetJobs", "ivs:GetChannel", "ivs:BatchGetChannel", "ivs:GetIngestConfiguration", "iot:GetTopicRule",
			"dataexchange:GetAsset", "dataexchange:ListRevisionAssets", "thinclient:GetEnvironment",
			"thinclient:ListEnvironments", "codebuild:BatchGetProjects"},
		"reads that return a signed upload link": {"cognito-idp:DescribeUserImportJob", "cognito-idp:ListUserImportJobs",
			"ses:GetAddressListImportJob", "ses:ListAddressListImportJobs", "devicefarm:GetUpload"},
		"reads that return a signed download link": {"artifact:GetReport", "artifact:GetTermForReport", "invoicing:GetInvoicePDF",
			"tax:GetTaxRegistrationDocument", "ses:GetArchiveMessage", "connect:GetAttachedFile", "bedrock:GetDocumentContent",
			"qbusiness:GetDocumentContent", "bedrock-agentcore:GetDataset", "dataexchange:GetJob", "dataexchange:ListJobs",
			"devicefarm:ListUploads", "devicefarm:ListArtifacts", "lex:GetExport", "lex:DescribeExport",
			"quicksight:DescribeAssetBundleExportJob", "snowball:GetJobManifest", "gamelift:DescribeFleetEvents",
			"emr-serverless:GetDashboardForJobRun", "emr-serverless:GetResourceDashboard"},
		"stored data read another way": {"ebs:GetSnapshotBlock", "dax:GetItem", "dax:BatchGetItem", "dax:Query", "dax:Scan",
			"dynamodb:ReadDataForReplication", "s3-outposts:GetObject", "s3:GetObjectAnnotation", "s3:GetObjectVersionAnnotation",
			"s3:GetObjectVersionAnnotationForReplication"},
	}
	for class, actions := range refused {
		for _, a := range actions {
			for _, v := range []string{a, strings.ToLower(a), strings.ToUpper(a)} {
				err := AppRead(v)
				if err == nil {
					t.Errorf("%s: AppRead(%q) is allowed, want refused", class, v)
				} else if !strings.Contains(err.Error(), AppReadRule) {
					t.Errorf("%s: AppRead(%q) = %q, which does not say the rule", class, v, err)
				}
			}
		}
	}
}

// All of sts but one call is refused by name, whatever the catalog or a list
// of reviewed actions says about it: an action AWS adds there hands out a
// session until someone shows it does not.
func TestAppReadRefusesSTSWhateverTheCatalogSays(t *testing.T) {
	for _, a := range []string{"sts:GetScopedCredentials", "sts:getscopedcredentials", "sts:GetFederationToken", "sts:GetSomethingNew"} {
		if err := AppRead(a); err == nil || !strings.Contains(err.Error(), awsscope.IdentityRule) {
			t.Errorf("AppRead(%q) = %v, want refused by the identity rule", a, err)
		}
	}
}

// Every row of the table refuses something the catalog lists (a misspelled row
// would refuse nothing), says why, and is what refuses it.
func TestAppReadRefusedRows(t *testing.T) {
	for p, why := range appReadRefused {
		if why == "" {
			t.Errorf("%s has no reason", p)
		}
		actions := Expand(p)
		if len(actions) == 0 {
			t.Errorf("%s matches no action of the catalog", p)
		}
		for _, a := range actions {
			if err := AppRead(a); err == nil || !strings.Contains(err.Error(), why) {
				t.Errorf("AppRead(%q) = %v, want refused because it %s", a, err, why)
			}
		}
	}
}

// Every concrete action a reviewed entry names as a side effect is refused.
func TestAppReadKnowsEverySideEffect(t *testing.T) {
	n := 0
	for p, e := range NonStandard {
		for _, a := range e.SideEffect {
			n++
			if strings.ContainsAny(a, "*?") {
				t.Errorf("%s: side effect %q is a pattern, not one action", p, a)
			}
			if err := AppRead(a); err == nil {
				t.Errorf("AppRead(%q) is allowed; %s lists it as a side effect", a, p)
			}
		}
	}
	if n == 0 {
		t.Fatal("no side effect was checked")
	}
}
