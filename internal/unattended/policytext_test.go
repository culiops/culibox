package unattended

import (
	"net/url"
	"slices"
	"strings"
	"testing"
)

func TestTrustIs(t *testing.T) {
	right := roleTrustJSON(testAnchor, "demo")
	reordered := `{"Statement":{"Condition":{"StringEquals":{"aws:PrincipalTag/x509Subject/CN":["culibox-app-demo"]},"ArnEquals":{"aws:SourceArn":"` + testAnchor + `"}},` +
		`"Action":["sts:TagSession","sts:SetSourceIdentity","sts:AssumeRole"],"Principal":{"Service":["rolesanywhere.amazonaws.com"]},"Effect":"Allow"},"Version":"2012-10-17"}`
	for name, text := range map[string]string{"as written": right, "as IAM returns it": url.PathEscape(right), "another spelling": reordered} {
		if !trustIs(text, testAnchor, "demo") {
			t.Errorf("%s: refused", name)
		}
	}
	for name, text := range map[string]string{
		"another anchor":   roleTrustJSON(otherAnchor, "demo"),
		"another app":      roleTrustJSON(testAnchor, "other"),
		"second statement": strings.Replace(reordered, `"Statement":{`, `"Statement":[{"Effect":"Allow","Principal":{"AWS":"arn:aws:iam::123456789012:root"},"Action":"sts:AssumeRole"},{`, 1),
		"no condition":     `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":{"Service":"rolesanywhere.amazonaws.com"},"Action":["sts:AssumeRole","sts:TagSession","sts:SetSourceIdentity"]}}`,
		"IfExists":         strings.Replace(right, `"ArnEquals"`, `"ArnEqualsIfExists"`, 1),
		"second anchor":    strings.Replace(reordered, `"`+testAnchor+`"`, `["`+testAnchor+`","`+otherAnchor+`"]`, 1),
		"second service":   strings.Replace(reordered, `["rolesanywhere.amazonaws.com"]`, `["rolesanywhere.amazonaws.com","ec2.amazonaws.com"]`, 1),
		"a name twice":     strings.Replace(reordered, `"Effect":"Allow"`, `"Effect":"Allow","effect":"Allow"`, 1),
		"something after":  right + "{}",
		"empty":            "",
	} {
		if text != "" && text == right {
			t.Fatalf("%s: the case changes nothing", name)
		}
		if trustIs(text, testAnchor, "demo") {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestReadsAre(t *testing.T) {
	actions := []string{"ec2:DescribeVolumes", "ce:GetCostAndUsage"}
	policy := func(statement string) string { return `{"Version":"2012-10-17","Statement":` + statement + `}` }
	const list = `"Action":["ce:GetCostAndUsage","ec2:DescribeVolumes"]`
	for name, text := range map[string]string{
		"plain":     policy(`[{"Effect":"Allow",` + list + `,"Resource":"*"}]`),
		"encoded":   url.PathEscape(policy(`{"Effect":"Allow",` + list + `,"Resource":["*"]}`)),
		"only_from": policy(`[{"Effect":"Allow",` + list + `,"Resource":"*","Condition":{"IpAddress":{"aws:SourceIp":["203.0.113.7/32"]}}}]`),
	} {
		from, ok := readsAre(text, actions)
		if !ok || name == "only_from" != slices.Equal(from, []string{"203.0.113.7/32"}) {
			t.Errorf("%s: %v, from %v", name, ok, from)
		}
	}
	for name, text := range map[string]string{
		"one more action":   policy(`[{"Effect":"Allow","Action":["ce:GetCostAndUsage","ec2:DescribeVolumes","s3:GetObject"],"Resource":"*"}]`),
		"one less action":   policy(`[{"Effect":"Allow","Action":"ce:GetCostAndUsage","Resource":"*"}]`),
		"a pattern":         policy(`[{"Effect":"Allow","Action":"*","Resource":"*"}]`),
		"second statement":  policy(`[{"Effect":"Allow",` + list + `,"Resource":"*"},{"Effect":"Allow","Action":"s3:GetObject","Resource":"*"}]`),
		"NotAction":         policy(`[{"Effect":"Allow",` + list + `,"NotAction":"a:b","Resource":"*"}]`),
		"another condition": policy(`[{"Effect":"Allow",` + list + `,"Resource":"*","Condition":{"Bool":{"aws:SecureTransport":"true"}}}]`),
		"a deny":            policy(`[{"Effect":"Deny",` + list + `,"Resource":"*"}]`),
	} {
		if _, ok := readsAre(text, actions); ok {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestOpenTo(t *testing.T) {
	const service = `"Principal":{"Service":"rolesanywhere.amazonaws.com"}`
	st := func(principal, cond string) string {
		if cond != "" {
			cond = `,"Condition":` + cond
		}
		return `{"Version":"2012-10-17","Statement":[{"Effect":"Allow",` + principal + `,"Action":["sts:AssumeRole","sts:TagSession"]` + cond + `}]}`
	}
	third := strings.Replace(otherAnchor, "0002", "0009", 1)
	passes := func(arn string) string {
		if arn == testAnchor {
			return "ours"
		}
		return ""
	}
	for name, trust := range map[string]string{
		"another service":       st(`"Principal":{"Service":["ec2.amazonaws.com","lambda.amazonaws.com"]}`, ""),
		"an account":            st(`"Principal":{"AWS":"arn:aws:iam::123456789012:root"}`, ""),
		"pinned ArnEquals":      st(service, `{"ArnEquals":{"aws:SourceArn":"`+otherAnchor+`"}}`),
		"pinned, a list":        st(service, `{"StringEquals":{"AWS:sourcearn":["`+otherAnchor+`","`+third+`"]}}`),
		"pinned ArnLike, exact": url.PathEscape(st(service, `{"ArnLike":{"aws:SourceArn":"`+otherAnchor+`"}}`)),
		"a deny":                `{"Statement":{"Effect":"Deny",` + service + `,"Action":"*"}}`,
		"ours and a narrower":   st(service, `{"ArnEquals":{"aws:SourceArn":["`+testAnchor+`","`+otherAnchor+`"]},"StringEquals":{"aws:SourceArn":"`+otherAnchor+`"}}`),
	} {
		if why := openTo(trust, passes); why != "" {
			t.Errorf("%s: %s", name, why)
		}
	}
	for name, trust := range map[string]string{
		"no condition":        st(service, ""),
		"by account":          st(service, `{"StringEquals":{"aws:SourceAccount":"123456789012"}}`),
		"by subject name":     st(service, `{"StringEquals":{"aws:PrincipalTag/x509Subject/CN":"worker"}}`),
		"by issuer name":      st(service, `{"StringEquals":{"aws:PrincipalTag/x509Issuer/CN":"Team CA"}}`),
		"by wildcard":         st(service, `{"ArnLike":{"aws:SourceArn":"arn:aws:rolesanywhere:eu-west-1:123456789012:trust-anchor/*"}}`),
		"one exact, one not":  st(service, `{"ArnLike":{"aws:SourceArn":["`+otherAnchor+`","arn:aws:rolesanywhere:*"]}}`),
		"by IfExists":         st(service, `{"ArnEqualsIfExists":{"aws:SourceArn":"`+otherAnchor+`"}}`),
		"by ForAllValues":     st(service, `{"ForAllValues:StringEquals":{"aws:SourceArn":"`+otherAnchor+`"}}`),
		"by a negation":       st(service, `{"ArnNotEquals":{"aws:SourceArn":"`+testAnchor+`"}}`),
		"by a variable":       st(service, `{"StringEquals":{"aws:SourceArn":"${aws:SourceArn}"}}`),
		"empty list":          st(service, `{"ArnEquals":{"aws:SourceArn":[]}}`),
		"our anchor":          st(service, `{"ArnEquals":{"aws:SourceArn":"`+testAnchor+`"}}`),
		"everyone":            st(`"Principal":"*"`, ""),
		"everyone, as AWS":    st(`"Principal":{"AWS":"*"}`, ""),
		"NotPrincipal":        st(`"NotPrincipal":{"AWS":"arn:aws:iam::123456789012:root"}`, ""),
		"service in capitals": st(`"principal":{"service":"RolesAnywhere.amazonaws.com"}`, ""),
		"second statement": `{"Statement":[{"Effect":"Allow",` + service + `,"Action":"sts:AssumeRole","Condition":{"ArnEquals":{"aws:SourceArn":"` + otherAnchor + `"}}},` +
			`{"Effect":"Allow",` + service + `,"Action":"sts:AssumeRole"}]}`,
		"twice the same key": st(service, `{"ArnEquals":{"aws:SourceArn":"`+otherAnchor+`","aws:sourcearn":"`+testAnchor+`"}}`),
		"unreadable":         "%zz",
		"no statement":       `{"Version":"2012-10-17"}`,
	} {
		if openTo(trust, passes) == "" {
			t.Errorf("%s: called closed", name)
		}
	}
}
