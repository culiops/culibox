package unattended

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/aws-sdk-go-v2/service/rolesanywhere"
	ratypes "github.com/aws/aws-sdk-go-v2/service/rolesanywhere/types"
	"github.com/aws/smithy-go"
)

// pagedAWS answers each list in two pages; the second holds what matters, the
// first of the boundary's list is empty, as IAM allows.
type pagedAWS struct {
	failSecond bool
	usage      iamtypes.PolicyUsageType
}

var errDenied = &smithy.GenericAPIError{Code: "AccessDeniedException", Message: "no"}

func (p *pagedAWS) second(token *string) (bool, error) {
	if token == nil {
		return false, nil
	}
	if p.failSecond {
		return true, errDenied
	}
	return true, nil
}

func (p *pagedAWS) ListTrustAnchors(_ context.Context, in *rolesanywhere.ListTrustAnchorsInput, _ ...func(*rolesanywhere.Options)) (*rolesanywhere.ListTrustAnchorsOutput, error) {
	second, err := p.second(in.NextToken)
	if err != nil {
		return nil, err
	}
	if !second {
		return &rolesanywhere.ListTrustAnchorsOutput{NextToken: aws.String("2"), TrustAnchors: []ratypes.TrustAnchorDetail{{TrustAnchorArn: aws.String(otherAnchor),
			Source: &ratypes.Source{SourceType: ratypes.TrustAnchorTypeAwsAcmPca, SourceData: &ratypes.SourceDataMemberAcmPcaArn{Value: "arn"}}}}}, nil
	}
	return &rolesanywhere.ListTrustAnchorsOutput{TrustAnchors: []ratypes.TrustAnchorDetail{anchorDetail()}}, nil
}

func anchorDetail() ratypes.TrustAnchorDetail {
	return ratypes.TrustAnchorDetail{TrustAnchorArn: aws.String(testAnchor), Name: aws.String("n"), Enabled: aws.Bool(true),
		Source: &ratypes.Source{SourceType: ratypes.TrustAnchorTypeCertificateBundle, SourceData: &ratypes.SourceDataMemberX509CertificateData{Value: "PEM"}}}
}

func (p *pagedAWS) GetTrustAnchor(_ context.Context, in *rolesanywhere.GetTrustAnchorInput, _ ...func(*rolesanywhere.Options)) (*rolesanywhere.GetTrustAnchorOutput, error) {
	if *in.TrustAnchorId != testAnchor[len(testAnchor)-36:] {
		return nil, &smithy.GenericAPIError{Code: "ResourceNotFoundException"}
	}
	d := anchorDetail()
	return &rolesanywhere.GetTrustAnchorOutput{TrustAnchor: &d}, nil
}

func (p *pagedAWS) ListProfiles(_ context.Context, in *rolesanywhere.ListProfilesInput, _ ...func(*rolesanywhere.Options)) (*rolesanywhere.ListProfilesOutput, error) {
	second, err := p.second(in.NextToken)
	if err != nil {
		return nil, err
	}
	if !second {
		return &rolesanywhere.ListProfilesOutput{NextToken: aws.String("2"), Profiles: []ratypes.ProfileDetail{{ProfileArn: aws.String("first")}}}, nil
	}
	return &rolesanywhere.ListProfilesOutput{Profiles: []ratypes.ProfileDetail{{ProfileArn: aws.String(testProfile), Enabled: aws.Bool(true),
		DurationSeconds: aws.Int32(900), RoleArns: []string{demoRole}, SessionPolicy: aws.String("{}"), ManagedPolicyArns: []string{"m"}, AcceptRoleSessionName: aws.Bool(true),
		AttributeMappings: []ratypes.AttributeMapping{{CertificateField: ratypes.CertificateFieldX509Subject, MappingRules: []ratypes.MappingRule{{Specifier: aws.String("CN")}}}}}}}, nil
}

func (p *pagedAWS) ListEntitiesForPolicy(_ context.Context, in *iam.ListEntitiesForPolicyInput, _ ...func(*iam.Options)) (*iam.ListEntitiesForPolicyOutput, error) {
	p.usage = in.PolicyUsageFilter
	second, err := p.second(in.Marker)
	if err != nil {
		return nil, err
	}
	if !second {
		return &iam.ListEntitiesForPolicyOutput{IsTruncated: true, Marker: aws.String("2")}, nil
	}
	return &iam.ListEntitiesForPolicyOutput{PolicyUsers: []iamtypes.PolicyUser{{UserName: aws.String("u")}}}, nil
}

func (p *pagedAWS) GetRole(_ context.Context, in *iam.GetRoleInput, _ ...func(*iam.Options)) (*iam.GetRoleOutput, error) {
	if in.RoleName != nil && *in.RoleName == "bounded" {
		return &iam.GetRoleOutput{Role: &iamtypes.Role{Arn: aws.String("r"), AssumeRolePolicyDocument: aws.String("{}"),
			PermissionsBoundary: &iamtypes.AttachedPermissionsBoundary{PermissionsBoundaryArn: aws.String("b")}}}, nil
	}
	return nil, &iamtypes.NoSuchEntityException{}
}

func TestAccountReadsEveryPage(t *testing.T) {
	ctx := context.Background()
	fake := &pagedAWS{}
	a := awsAccount{anywhere: fake, iam: fake}
	anchors, err := a.TrustAnchors(ctx)
	if err != nil || len(anchors) != 2 || anchors[0].Bundle != "" || anchors[1] != (TrustAnchor{ARN: testAnchor, Name: "n", Bundle: "PEM", Enabled: true}) {
		t.Errorf("anchors %+v, %v", anchors, err)
	}
	profiles, err := a.Profiles(ctx)
	if err != nil || len(profiles) != 2 || profiles[0].Seconds != 3600 || profiles[1].Seconds != 900 || !profiles[1].Enabled || len(profiles[1].Roles) != 1 {
		t.Errorf("profiles %+v, %v", profiles, err)
	}
	if p := profiles[1]; p.SessionPolicy != "{}" || len(p.Policies) != 1 || !p.OwnNames || !slices.Equal(p.Mappings, []string{"x509Subject/CN"}) {
		t.Errorf("profile %+v", p)
	}
	if r, err := a.Role(ctx, "bounded"); err != nil || r.Boundary != "b" {
		t.Errorf("%+v, %v", r, err)
	}
	if yes, err := a.Bounded(ctx, "p"); err != nil || !yes || fake.usage != iamtypes.PolicyUsageTypePermissionsBoundary {
		t.Errorf("Bounded = %v, %v with filter %q", yes, err, fake.usage)
	}
	if got, err := a.TrustAnchor(ctx, testAnchor); err != nil || got.Bundle != "PEM" {
		t.Errorf("TrustAnchor = %+v, %v", got, err)
	}
	// The id alone is asked for, so an ARN of another account must not pass.
	elsewhere := "arn:aws:rolesanywhere:eu-west-1:111122223333:trust-anchor/" + testAnchor[len(testAnchor)-36:]
	for _, arn := range []string{elsewhere, otherAnchor} {
		if _, err := a.TrustAnchor(ctx, arn); !NotFound(err) {
			t.Errorf("%s: %v, want not found", arn, err)
		}
	}
	if _, err := a.Role(ctx, "r"); !NotFound(err) {
		t.Errorf("Role: %v, want not found", err)
	}

	fake.failSecond = true
	_, err1 := a.TrustAnchors(ctx)
	_, err2 := a.Profiles(ctx)
	_, err3 := a.Bounded(ctx, "p")
	for _, err := range []error{err1, err2, err3} {
		if !errors.Is(err, errDenied) || NotFound(err) {
			t.Errorf("a page that failed gave %v", err)
		}
	}
}
