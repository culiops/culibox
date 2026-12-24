package rafake

import (
	"strings"
	"testing"
)

const (
	cn     = "culibox-app-demo"
	anchor = "arn:aws:rolesanywhere:eu-west-1:123456789012:trust-anchor/00000000-0000-4000-8000-000000000001"
)

func TestTrustPolicyAllows(t *testing.T) {
	whole := TrustPolicy(cn, anchor)
	const unpinned = `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":{"Service":"rolesanywhere.amazonaws.com"},"Action":["sts:AssumeRole","sts:TagSession","sts:SetSourceIdentity"]}}`
	split := `{"Version":"2012-10-17","Statement":[
		{"Sid":"One","Effect":"Allow","Principal":{"Service":["ec2.amazonaws.com","rolesanywhere.amazonaws.com"]},"Action":["sts:AssumeRole","sts:SetSourceIdentity"],
		 "Condition":{"StringEquals":{"aws:SourceArn":"` + anchor + `"}}},
		{"Effect":"Allow","Principal":{"Service":"rolesanywhere.amazonaws.com"},"Action":"sts:TagSession",
		 "Condition":{"StringEquals":{"aws:PrincipalTag/x509Subject/CN":["x","` + cn + `"]}}}]}`
	for name, c := range map[string]struct{ policy, cn, anchor string }{
		"both conditions": {whole, cn, anchor},
		// AWS opens a role that has no pin, so the fake does too.
		"no condition":         {unpinned, "anyone", "arn:any"},
		"split over statement": {split, cn, anchor},
	} {
		if err := allows(c.policy, c.cn, c.anchor); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := allows(split, "other", anchor); err == nil {
		t.Error("one statement's condition failed, and the role still opened")
	}
}

func TestTrustPolicyRefuses(t *testing.T) {
	good := TrustPolicy(cn, anchor)
	if err := allows(good, "culibox-app-other", anchor); err == nil {
		t.Error("another name was let in")
	}
	if err := allows(good, cn, anchor+"0"); err == nil {
		t.Error("another anchor was let in")
	}
	for name, change := range map[string][2]string{
		"another service":        {"rolesanywhere.amazonaws.com", "ec2.amazonaws.com"},
		"an account":             {`"Service"`, `"AWS"`},
		"no sts:AssumeRole":      {`"sts:AssumeRole",`, ``},
		"no sts:TagSession":      {`"sts:TagSession",`, ``},
		"no source identity":     {`,"sts:SetSourceIdentity"`, ``},
		"unknown action":         {`"sts:TagSession"`, `"sts:*"`},
		"Deny":                   {`"Allow"`, `"Deny"`},
		"unknown element":        {`"Effect"`, `"NotAction":"x","Effect"`},
		"wrong case":             {`"Effect"`, `"effect"`},
		"no version":             {`,"Version":"2012-10-17"`, ``},
		"old version":            {"2012-10-17", "2008-10-17"},
		"unknown operator":       {`"StringEquals"`, `"StringLike"`},
		"unknown condition key":  {"x509Subject/CN", "x509Subject/OU"},
		"name as an ARN":         {`"StringEquals"`, `"ArnLike"`},
		"wildcard in the anchor": {anchor, "arn:aws:rolesanywhere:*:123456789012:trust-anchor/*"},
		"variable in the name":   {cn, "${aws:PrincipalTag/x509Subject/CN}"},
		"no values":              {`"` + cn + `"`, `[]`},
		"a number":               {`"` + cn + `"`, `7`},
	} {
		bad := strings.Replace(good, change[0], change[1], 1)
		if bad == good {
			t.Fatalf("%s: the policy has no %s to change: %s", name, change[0], good)
		}
		if err := allows(bad, cn, anchor); err == nil {
			t.Errorf("%s: let in by %s", name, bad)
		}
	}
	for name, bad := range map[string]string{"empty": "", "null": "null", "cut off": good[:len(good)-1], "no statement": `{"Version":"2012-10-17","Statement":[]}`,
		"more after it": good + good, "the same key twice": strings.Replace(good, `"Effect":"Allow"`, `"Effect":"Deny","Effect":"Allow"`, 1)} {
		if err := allows(bad, cn, anchor); err == nil {
			t.Errorf("%s: let in", name)
		}
	}
}
