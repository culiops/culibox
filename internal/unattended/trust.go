package unattended

import (
	"fmt"
	"slices"
	"strings"

	"github.com/culiops/culibox/internal/awsprobe"
)

// trustDenies are the actions that change IAM Roles Anywhere: whole verbs, so
// that an action AWS adds under one is denied too. They are denied on every
// resource, because CreateTrustAnchor, CreateProfile and ImportCrl take none.
var trustDenies = []string{
	"rolesanywhere:Create*", "rolesanywhere:Delete*", "rolesanywhere:Disable*", "rolesanywhere:Enable*",
	"rolesanywhere:Import*", "rolesanywhere:Put*", "rolesanywhere:Reset*", "rolesanywhere:Tag*",
	"rolesanywhere:Untag*", "rolesanywhere:Update*",
}

// trustRoleDenies are the actions that change an IAM role or managed policy,
// denied on those whose name starts with agentbox-.
var trustRoleDenies = []string{
	"iam:Attach*", "iam:Create*", "iam:Delete*", "iam:Detach*", "iam:Put*",
	"iam:Set*", "iam:Tag*", "iam:Untag*", "iam:Update*",
}

// TrustDenies are the IAM Roles Anywhere actions no write window may call while
// apps run without a sign-in. The guardrail and the workload boundary in
// docs/aws/agent-role hold the same list.
func TrustDenies() []string { return slices.Clone(trustDenies) }

// TrustNeed says whose trust is to be kept. PolicyARN is the managed policy that
// is attached to the write role and carries the denies. Its name must start with
// agentbox-, and it must also deny taking itself off a role.
type TrustNeed struct {
	Partition, Account string
	PolicyARN          string
}

// arn is the start of every IAM ARN of the account.
func (n TrustNeed) arn() string { return "arn:" + n.Partition + ":iam::" + n.Account + ":" }

// resources are the two groups of names the IAM half covers.
func (n TrustNeed) resources() []string {
	return []string{n.arn() + "role/agentbox-*", n.arn() + "policy/agentbox-*"}
}

func trustPartitionOK(p string) bool { return p == "aws" || p == "aws-cn" || p == "aws-us-gov" }

// TrustKept reports what a write window could still change of the trust that
// lets apps run without a sign-in: nothing missing means it is kept.
//
// One of docs must hold all three denies: Roles Anywhere changes on every
// resource, IAM changes on the agentbox-* roles and policies of the account,
// and taking need.PolicyARN off a role. Denies spread over several documents do
// not add up, because the one that does not protect itself can be detached. When
// no document holds everything, missing is what the closest one lacks.
//
// The texts do not say which policy they came from. So the caller asks once for
// each managed policy attached to the write role, with that policy's document
// and ARN, and one good answer is enough. An inline policy never counts: it has
// no ARN, and nothing here denies deleting it.
//
// For the workload boundary the caller gives its document with any ARN that was
// good for the write role, and tries each: several policies can be good there,
// and the boundary of docs/aws/agent-role keeps only the guardrail on its role.
//
// It errs on the side of missing: a condition, a narrower resource, another
// account, a form this code does not know. An error means a document could not
// be read or need names no account; everything is missing then.
func TrustKept(docs []string, need TrustNeed) (missing []string, err error) {
	missing = trustMissing(awsprobe.DenySet{}, need)
	if !trustPartitionOK(need.Partition) || !tfAccountRE.MatchString(need.Account) {
		return missing, fmt.Errorf("account %q in partition %q is not an AWS account", need.Account, need.Partition)
	}
	closest := missing
	for i, doc := range docs {
		ds, err := awsprobe.DenyStatements([]string{doc})
		if err != nil {
			return missing, fmt.Errorf("policy %d of %d: %w", i+1, len(docs), err)
		}
		if m := trustMissing(ds, need); len(m) < len(closest) {
			closest = m
		}
	}
	return closest, nil
}

// TrustPolicies are the ARNs of the managed policies on a write role that keep
// the trust, each on its own, in the order given. With none, missing is what
// the closest one lacks, and err names a policy that could have been one but
// cannot be read. An inline policy (no ARN) never counts.
func TrustPolicies(policies []awsprobe.RolePolicy, partition, account string) (good, missing []string, err error) {
	need := TrustNeed{Partition: partition, Account: account}
	if missing, err = TrustKept(nil, need); err != nil {
		return nil, missing, err
	}
	for _, p := range policies {
		if !strings.HasPrefix(p.ARN, need.arn()+"policy/agentbox-") {
			continue
		}
		need.PolicyARN = p.ARN
		m, readErr := TrustKept([]string{p.Doc}, need)
		if readErr != nil {
			err = fmt.Errorf("%s: %w", p.ARN, readErr)
			continue
		}
		if len(m) == 0 {
			good = append(good, p.ARN)
		} else if len(m) < len(missing) {
			missing = m
		}
	}
	if len(good) > 0 {
		return good, nil, nil
	}
	return nil, missing, err
}

// BoundaryRequired narrows good, the policies that keep the trust on a write
// role (TrustPolicies), to those that also make every role and user a window
// creates carry the boundary, and keep it there. Where a window may change IAM
// only these count, because the same policy has to do both: a rule in another
// one could be taken off the write role. With none left, missing is what they
// lack, and err names one that cannot be read.
func BoundaryRequired(policies []awsprobe.RolePolicy, good []string, boundaryARN string) (left, missing []string, err error) {
	missing = boundaryRulesMissing(awsprobe.DenySet{}, boundaryARN)
	for _, p := range policies {
		if p.ARN == "" || !slices.Contains(good, p.ARN) {
			continue
		}
		ds, readErr := awsprobe.DenyStatements([]string{p.Doc})
		if readErr != nil {
			err = fmt.Errorf("%s: %w", p.ARN, readErr)
			continue
		}
		if m := boundaryRulesMissing(ds, boundaryARN); len(m) == 0 {
			left = append(left, p.ARN)
		} else if len(m) < len(missing) {
			missing = m
		}
	}
	if len(left) > 0 {
		return left, nil, nil
	}
	return nil, missing, err
}

// BoundaryKept reports what a workload that carries the boundary could still
// change: nothing missing means the trust is kept from it too. good are the
// policies that keep it on a write role (TrustPolicies, and BoundaryRequired
// where a window may change IAM). The boundary has to keep one of them attached;
// the template names the guardrail and no other. It has to keep itself as well,
// on the workload and on every role the workload makes. And it must be named
// agentbox-*, or a window could rewrite it.
func BoundaryKept(boundary awsprobe.RolePolicy, good []string, partition, account string) (missing []string, err error) {
	need := TrustNeed{Partition: partition, Account: account}
	if missing, err = TrustKept(nil, need); err != nil {
		return missing, err
	}
	if !strings.HasPrefix(boundary.ARN, need.arn()+"policy/agentbox-") {
		return append(missing, "a boundary named agentbox-*"), nil
	}
	ds, err := awsprobe.DenyStatements([]string{boundary.Doc})
	if err != nil {
		return missing, fmt.Errorf("%s: %w", boundary.ARN, err)
	}
	for _, arn := range good {
		need.PolicyARN = arn
		if m := trustMissing(ds, need); len(m) < len(missing) {
			missing = m
		}
	}
	return append(missing, boundaryRulesMissing(ds, boundary.ARN)...), nil
}

// boundaryRulesMissing names what ds lacks to keep the boundary on every role and
// user: nobody takes it off, and none is made without it or given another.
func boundaryRulesMissing(ds awsprobe.DenySet, boundaryARN string) []string {
	var out []string
	for _, a := range []string{"iam:DeleteRolePermissionsBoundary", "iam:DeleteUserPermissionsBoundary"} {
		if !ds.Denies(a) {
			out = append(out, a+" on *")
		}
	}
	for _, a := range []string{"iam:CreateRole", "iam:CreateUser", "iam:PutRolePermissionsBoundary", "iam:PutUserPermissionsBoundary"} {
		if !ds.DeniesWithoutBoundary(a, boundaryARN) {
			out = append(out, a+" without the boundary "+boundaryARN)
		}
	}
	return out
}

// trustMissing names every deny that ds does not provably hold.
func trustMissing(ds awsprobe.DenySet, need TrustNeed) []string {
	var out []string
	for _, a := range trustDenies {
		if !ds.CoversOn(a, "*") {
			out = append(out, a+" on *")
		}
	}
	for _, r := range need.resources() {
		for _, a := range trustRoleDenies {
			if !ds.CoversOn(a, r) {
				out = append(out, a+" on "+r)
			}
		}
	}
	switch {
	case !strings.HasPrefix(need.PolicyARN, need.arn()+"policy/agentbox-"):
		// Under another name the IAM half does not cover it: a new version of
		// the policy could drop every deny.
		out = append(out, "a policy named agentbox-* that holds these denies")
	case !ds.DeniesDetach(need.PolicyARN):
		out = append(out, "iam:DetachRolePolicy of "+need.PolicyARN)
	}
	return out
}

// trustPolicyJSON is the policy for a write role: the three denies, the last
// one naming the policy itself.
func trustPolicyJSON(need TrustNeed) string {
	return tfJSON([]tfStatement{
		{Sid: "CuliBoxAppTrustKept", Effect: "Deny", Action: trustDenies, Resource: "*"},
		{Sid: "CuliBoxAppRolesKept", Effect: "Deny", Action: trustRoleDenies, Resource: need.resources()},
		{Sid: "CuliBoxAppTrustAttached", Effect: "Deny", Action: "iam:DetachRolePolicy", Resource: "*",
			Condition: map[string]map[string]string{"StringEquals": {"iam:PolicyARN": need.PolicyARN}}},
	})
}
