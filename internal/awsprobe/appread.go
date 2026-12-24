package awsprobe

import (
	"fmt"

	"github.com/culiops/culibox/internal/awsscope"
)

// AppReadRule says, in plain words, what AppRead asks of an app's AWS action.
// Every refusal of AppRead ends with it.
const AppReadRule = "each AWS action of an app must be a harmless read: one exact action CuliBox knows, that changes nothing, returns no password, key, token, signed link or other secret, and does not read the stored data CuliBox keeps from apps"

// appReadRefused are actions named and listed like reads that are not harmless
// ones (IAM action pattern -> why, worded to follow "it"). AppRead refuses each.
//
// Added by hand, on purpose, and not complete: a name does not say what an
// action does, and the catalog holds only names. What stands behind the table
// is that only the app packages shipped with CuliBox load, and those are
// reviewed. The secret rows rest on the reply fields AWS's API models document;
// a reason that says "inferred" rests on the action's name.
//
// A signed link counts as a secret, as in SecretReturning: it works for whoever
// holds it, outside the box, with no check and no audit row of CuliBox. A reply
// that repeats a signed link someone gave AWS counts too.
//
// Known limits, not listed: replies that model a password AWS may mask (see
// SecretReturning), and data reads the project's fences do not cover either
// (kinesis:GetRecords, cassandra:Select, athena:GetQueryResults, ...).
var appReadRefused = map[string]string{
	// Reads that change something.
	"states:GetActivityTask":  "takes a waiting task away from the worker that should do it, and returns its task token",
	"cognito-identity:GetId":  "creates an identity in the identity pool when there is none",
	"iot:GetRegistrationCode": "creates the account's registration code when there is none",
	"ec2messages:GetMessages": "takes messages meant for the SSM agent of an instance (inferred)",

	// Reads that return a secret, a key or a token.
	"quicksight:GetIdentityContext":                 "returns an identity token that sts:AssumeRole accepts",
	"mobiletargeting:GetGcmChannel":                 "returns the API key of the Google push service",
	"mobiletargeting:GetBaiduChannel":               "returns the API key of the Baidu push service",
	"iotwireless:GetWirelessDevice":                 "returns the device's root and session keys",
	"ec2:DescribeVpnConnections":                    "returns the pre-shared keys of the VPN tunnels",
	"ec2:GetVpnConnectionDeviceSampleConfiguration": "returns a VPN device configuration, which can hold the tunnels' pre-shared keys",
	"profile:GetUploadJobPath":                      "returns a signed upload link and the key that encrypts the upload",
	"datazone:GetConnection":                        "returns the connection's access keys, tokens and passwords",
	"datazone:ListConnections":                      "returns the connections' passwords",
	"gamelift:GetPlayerConnectionDetails":           "returns the players' gateway tokens",
	"invoicing:GetProcurementPortalPreference":      "returns the shared secret of the procurement portal",
	"snowball:GetJobUnlockCode":                     "returns the code that unlocks the job's device",

	"ivs:GetChannel":                  "returns the channel's SRT passphrase",
	"ivs:BatchGetChannel":             "returns the channels' SRT passphrases",
	"ivs:GetIngestConfiguration":      "returns the stream key",
	"wickr:GetOidcInfo":               "returns the client secret and the tokens of the sign-in service",
	"wickr:GetOpentdfConfig":          "returns the client secret of the OpenTDF provider",
	"glue:GetJob":                     "returns the job's source control token",
	"glue:GetJobs":                    "returns the jobs' source control tokens",
	"glue:BatchGetJobs":               "returns the jobs' source control tokens",
	"iot:GetTopicRule":                "returns the token of a rule that sends to Salesforce",
	"dataexchange:GetAsset":           "returns an API key and a download link of the asset",
	"dataexchange:ListRevisionAssets": "returns API keys and download links of the assets",
	"thinclient:GetEnvironment":       "returns the code that registers a device",
	"thinclient:ListEnvironments":     "returns the codes that register a device",
	"codebuild:BatchGetProjects":      "can return the secret token of a project's webhook",

	// Reads that return a signed link.
	"cognito-idp:DescribeUserImportJob":                       whyUploadLink,
	"cognito-idp:ListUserImportJobs":                          whyUploadLink,
	"ses:GetAddressListImportJob":                             whyUploadLink,
	"ses:ListAddressListImportJobs":                           whyUploadLink,
	"devicefarm:GetUpload":                                    whyUploadLink,
	"devicefarm:ListUploads":                                  whyUploadLink,
	"artifact:GetReport":                                      whyDownloadLink,
	"artifact:GetTermForReport":                               whyDownloadLink,
	"bedrock:GetDocumentContent":                              whyDownloadLink,
	"bedrock-agentcore:GetDataset":                            whyDownloadLink,
	"connect:GetAttachedFile":                                 whyDownloadLink,
	"connect:GetPromptFile":                                   whyDownloadLink,
	"dataexchange:GetJob":                                     whyDownloadLink,
	"dataexchange:ListJobs":                                   whyDownloadLink,
	"devicefarm:ListArtifacts":                                whyDownloadLink,
	"devicefarm:ListSamples":                                  whyDownloadLink,
	"ec2:DescribeConversionTasks":                             whyDownloadLink,
	"elasticloadbalancing:GetTrustStoreCaCertificatesBundle":  whyDownloadLink,
	"elasticloadbalancing:GetTrustStoreRevocationContent":     whyDownloadLink,
	"end-user-messaging:GetBrandProfileAttribute":             whyDownloadLink,
	"gamelift:DescribeFleetEvents":                            whyDownloadLink,
	"glue:GetJobUpgradeAnalysis":                              whyDownloadLink,
	"greengrass:GetComponentVersionArtifact":                  whyDownloadLink,
	"imagebuilder:GetMarketplaceResource":                     whyDownloadLink,
	"invoicing:GetInvoicePDF":                                 whyDownloadLink,
	"iotsitewise:DescribePortal":                              whyDownloadLink,
	"lex:GetExport":                                           whyDownloadLink,
	"lex:DescribeExport":                                      whyDownloadLink,
	"lex:DescribeBotRecommendation":                           whyDownloadLink,
	"lex:DescribeTestSetDiscrepancyReport":                    whyDownloadLink,
	"notifications:GetManagedNotificationEvent":               whyDownloadLink,
	"qbusiness:GetDocumentContent":                            whyDownloadLink,
	"quicksight:DescribeAssetBundleExportJob":                 whyDownloadLink,
	"quicksight:DescribeAssetBundleImportJob":                 whyDownloadLink,
	"ses:GetArchiveMessage":                                   whyDownloadLink,
	"ses:GetExportJob":                                        whyDownloadLink,
	"ses:GetImportJob":                                        whyDownloadLink,
	"snowball:DescribeJob":                                    whyDownloadLink,
	"snowball:DescribeReturnShippingLabel":                    whyDownloadLink,
	"snowball:GetJobManifest":                                 whyDownloadLink,
	"snowball:GetSoftwareUpdates":                             whyDownloadLink,
	"social-messaging:ListWhatsAppFlowAssets":                 whyDownloadLink,
	"ssm:DescribeAutomationExecutions":                        whyDownloadLink,
	"ssm:GetAutomationExecution":                              whyDownloadLink,
	"ssm:GetDeployablePatchSnapshotForInstance":               whyDownloadLink,
	"tax:GetTaxRegistrationDocument":                          whyDownloadLink,
	"translate:GetParallelData":                               whyDownloadLink,
	"translate:GetTerminology":                                whyDownloadLink,
	"wisdom:GetContent":                                       whyDownloadLink,
	"wisdom:GetImportJob":                                     whyDownloadLink,
	"wisdom:GetMessageTemplate":                               whyDownloadLink,
	"emr-serverless:GetDashboardForJobRun":                    whyPageLink,
	"emr-serverless:GetResourceDashboard":                     whyPageLink,
	"aws-marketplace:GetBuyerDashboard":                       whyPageLink,
	"social-messaging:GetWhatsAppFlow":                        whyPageLink,
	"social-messaging:GetWhatsAppFlowPreview":                 whyPageLink,
	"amplifyuibuilder:GetCodegenJob":                          whyMaybeLink,
	"appstream:DescribeApplications":                          whyMaybeLink,
	"appstream:DescribeImages":                                whyMaybeLink,
	"discovery:DescribeExportConfigurations":                  whyMaybeLink,
	"discovery:DescribeExportTasks":                           whyMaybeLink,
	"glue:GetSystemLogsForJobRun":                             whyMaybeLink,
	"iotdeviceadvisor:GetSuiteRunReport":                      whyMaybeLink,
	"securityagent:BatchGetFindings":                          whyMaybeLink,
	"transcribe:GetCallAnalyticsJob":                          whyMaybeLink,
	"transcribe:GetTranscriptionJob":                          whyMaybeLink,
	"transcribe:GetMedicalVocabulary":                         whyMaybeLink,
	"transcribe:GetVocabulary":                                whyMaybeLink,
	"transcribe:GetVocabularyFilter":                          whyMaybeLink,
	"aws-marketplace:GetSellerDashboard":                      whyInferredLink,
	"partnercentral:GetPartnerDashboard":                      whyInferredLink,
	"sagemaker-mlflow:GetDownloadURIForModelVersionArtifacts": whyInferredLink,

	// Other ways to the data that the project's S3 and DynamoDB fences cover.
	"ebs:GetSnapshotBlock":                        "reads the raw blocks of a disk snapshot",
	"backup-storage:Get*":                         "reads the raw data of a backup (inferred)",
	"dax:GetItem":                                 "reads DynamoDB items through a DAX cache",
	"dax:BatchGetItem":                            "reads DynamoDB items through a DAX cache",
	"dax:Query":                                   "reads DynamoDB items through a DAX cache",
	"dax:Scan":                                    "reads DynamoDB items through a DAX cache",
	"dynamodb:ReadDataForReplication":             "reads DynamoDB items",
	"dynamodb:SearchVectors":                      "reads DynamoDB items (inferred)",
	"s3-outposts:GetObject":                       "reads stored S3 objects",
	"s3-outposts:GetObjectVersion":                "reads stored S3 objects",
	"s3-outposts:GetObjectVersionForReplication":  "reads stored S3 objects",
	"s3-object-lambda:GetObject":                  "reads stored S3 objects",
	"s3-object-lambda:GetObjectVersion":           "reads stored S3 objects",
	"s3:GetObjectTorrent":                         "gives a way to download a stored S3 object",
	"s3:GetObjectVersionTorrent":                  "gives a way to download a stored S3 object",
	"s3:GetObjectVersionForReplication":           "reads stored S3 objects",
	"s3:GetObjectAnnotation":                      "reads what is stored with an S3 object",
	"s3:GetObjectVersionAnnotation":               "reads what is stored with an S3 object",
	"s3:GetObjectVersionAnnotationForReplication": "reads what is stored with an S3 object",
	"s3tables:GetTableData":                       "reads the rows of an S3 table",
}

// Reasons of the signed link rows of appReadRefused.
const (
	whyUploadLink   = "returns a signed link that uploads a file"
	whyDownloadLink = "returns a signed link that opens a file"
	whyPageLink     = "returns a link that opens a page with no sign-in"
	// AWS documents a link and does not say what protects it, so it counts as signed.
	whyMaybeLink    = "returns a link to a file, which may be a signed one"
	whyInferredLink = "returns a link that needs no sign-in (inferred)"
)

// AppRead reports whether an app may have the AWS action: nil when it is a
// harmless read, else an error that names the action, the reason and
// AppReadRule. The app package check and the broker both call it. It ignores
// letter case, as IAM does for action names.
//
// It stands alone: no session policy has to back it up, so it refuses what the
// step's session policy denies too. It is not the sso_direct gate either:
// the gate weighs what a person's permission set holds, and accepts actions no
// app may have. An action the catalog does not list is refused, so an app that
// needs one AWS added later waits for a refreshed catalog.
func AppRead(action string) error {
	if why := appReadRefusal(action); why != "" {
		return fmt.Errorf("%q is refused for every app: it %s; %s", action, why, AppReadRule)
	}
	return nil
}

// appReadRefusal is why an app may not have action, worded to follow "it", or
// "" when it may.
func appReadRefusal(action string) string {
	if awsscope.ValidAllowAction(action) != nil {
		return "is not one exact action like ce:GetCostAndUsage"
	}
	// The two scope checks come before the catalog: they hold for an action
	// the catalog does not list too, such as a new one of sts.
	if !awsscope.IdentityActionAllowed(action) {
		return "breaks the rule for identity services (" + awsscope.IdentityRule + ")"
	}
	if awsscope.DeniedByScope(action) {
		return "reads secrets or stored data that CuliBox's own AWS fences deny"
	}
	if !Known(action) {
		return "is not in CuliBox's list of AWS actions"
	}
	read := isReadVerb(action)
	for p, e := range NonStandard {
		if !MatchAction(p, action) {
			continue
		}
		if len(e.SideEffect) > 0 {
			return "has a side effect"
		}
		read = true
	}
	if !read {
		return "is not a read"
	}
	if mustDeny, unknown := MintingScreen([]string{action}); len(mustDeny)+len(unknown) > 0 {
		return "may return a credential or a secret"
	}
	for p, why := range appReadRefused {
		if MatchAction(p, action) {
			return why
		}
	}
	return ""
}
