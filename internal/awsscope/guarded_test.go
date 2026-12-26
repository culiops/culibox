package awsscope

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
)

// ElevatedPolicyGuarded (#331) renders the write-window session policy for a
// role that has the agentbox-write-guardrail policy attached. Together with
// the guardrail it must decide every request as ElevatedPolicy alone does,
// except where the guardrail denies on purpose (guardrailAdds).

func loadRecords(t *testing.T, file string) []beforeRec {
	t.Helper()
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	var recs []beforeRec
	if err := json.NewDecoder(zr).Decode(&recs); err != nil {
		t.Fatal(err)
	}
	return recs
}

// testdata/policies_main_cbd1b3d4.json.gz is what SessionPolicy and
// ElevatedPolicy rendered on main cbd1b3d4, before #331 touched this package:
// one record per config of equivConfigs (152). A frozen record, never
// regenerated. #331 changed not a byte of either policy; since then #487 has,
// by the rewrites in since487 and nothing else.
func TestPoliciesByteIdenticalToMain(t *testing.T) {
	// since487 adds the object content reads and writes two denies as patterns
	// (the investigate statements also take the dynamodb:*GetItem pack).
	since487 := strings.NewReplacer(
		`"s3express:CreateSession"`, `"s3:GetObject*ation*","s3express:CreateSession"`,
		`"dynamodb:GetItem","dynamodb:BatchGetItem"`, `"dynamodb:*GetItem"`,
		`"s3:PutBucketOwnershipControls"`, `"s3:PutBucketOwn*"`,
		`"s3:PutBucketPublicAccessBlock"`, `"s3:PutBucketPublic*"`,
	)
	recs := loadRecords(t, "testdata/policies_main_cbd1b3d4.json.gz")
	if len(recs) != len(equivConfigs()) {
		t.Fatalf("%d recorded policies, %d configs", len(recs), len(equivConfigs()))
	}
	for i, rec := range recs {
		var now string
		var err error
		if rec.El == nil {
			now, err = SessionPolicy(rec.Partition, rec.S3Read)
		} else {
			now, err = ElevatedPolicy(rec.Partition, rec.S3Read, *rec.El)
		}
		if err != nil {
			t.Errorf("record %d (%s %v %+v): %v", i, rec.Partition, rec.S3Read, rec.El, err)
		} else if now != since487.Replace(rec.Policy) {
			t.Errorf("record %d (%s %v %+v) changed:\nmain: %s\nnow:  %s", i, rec.Partition, rec.S3Read, rec.El, rec.Policy, now)
		}
	}
}

func TestGuardedNeverLongerThanFull(t *testing.T) {
	n := 0
	for _, c := range equivConfigs() {
		if c.el == nil {
			continue
		}
		full, err := ElevatedPolicy(c.partition, c.s3Read, *c.el)
		if err != nil {
			t.Fatalf("%s %v %+v: full: %v", c.partition, c.s3Read, c.el, err)
		}
		guarded, err := ElevatedPolicyGuarded(c.partition, c.s3Read, *c.el)
		if err != nil {
			t.Fatalf("%s %v %+v: guarded: %v", c.partition, c.s3Read, c.el, err)
		}
		var doc struct{ Statement []struct{ Action any } }
		if err := json.Unmarshal([]byte(guarded), &doc); err != nil {
			t.Fatal(err)
		}
		for i, s := range doc.Statement {
			if len(strs(s.Action)) == 0 { // IAM refuses a statement with no actions
				t.Errorf("%s %v %+v: guarded statement %d has no actions", c.partition, c.s3Read, c.el, i)
			}
		}
		if len(guarded) > len(full) {
			t.Errorf("%s %v %+v: guarded %d > full %d", c.partition, c.s3Read, c.el, len(guarded), len(full))
		}
		n++
	}
	if n == 0 {
		t.Fatal("no elevated config")
	}
	// The worst config: three long s3_read entries, both prefixes at 40, the
	// longest partition. Spec §2 measured 1,324 for it.
	max, err := ElevatedPolicyGuarded("aws-us-gov", longS3Read, Elevation{BoxBucketPrefix: longBoxPrefix, PassRolePrefix: longRolePrefix})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("guarded, max config: %d characters", len(max))
	if len(max) >= 1400 {
		t.Errorf("guarded max config is %d characters, want < 1400", len(max))
	}
}

// guardrailAdds are the actions the guardrail denies that the full session
// policy allowed (allow -> deny is the only change the combination may make).
var guardrailAdds = func() map[string]string {
	m := map[string]string{}
	add := func(reason string, actions ...string) {
		for _, a := range actions {
			if _, dup := m[a]; dup {
				panic("guardrailAdds: " + a + " listed twice")
			}
			m[a] = reason
		}
	}
	add("open class (Known limits): a Kinesis stream gets every item change",
		"dynamodb:enablekinesisstreamingdestination", "dynamodb:updatekinesisstreamingdestination")
	add("open class (Known limits): an access point policy can be the deny that keeps an outside account out",
		"s3:deleteaccesspointpolicy", "s3:deleteaccesspointpolicyforobjectlambda")
	add("open class (Known limits): a directory-bucket access point policy can be the deny that keeps an outside account out",
		"s3express:deleteaccesspointpolicy")
	add("IAM temporary delegation: accepting a request and sending its token hands an outside provider temporary credentials",
		"iam:acceptdelegationrequest", "iam:associatedelegationrequest", "iam:senddelegationtoken")
	add("open class (Known limits): public access block of an access point",
		"s3:putaccesspointpublicaccessblock")
	add("new STS token calls: sts:Get*Token",
		"sts:getdelegatedaccesstoken", "sts:getservicebearertoken", "sts:getwebidentitytoken")
	add("IAM user credentials denied with or without allow_iam",
		"iam:updateaccesskey", "iam:resetservicespecificcredential", "iam:updateservicespecificcredential",
		"iam:uploadcloudfrontpublickey", "iam:uploadservercertificate", "iam:uploadsigningcertificate",
		"iam:updatesshpublickey", "iam:updatesigningcertificate", "iam:createvirtualmfadevice",
		"iam:enablemfadevice", "iam:resyncmfadevice", "iam:deactivatemfadevice", "iam:deletevirtualmfadevice")
	add("CloudTrail event data stores",
		"cloudtrail:deleteeventdatastore", "cloudtrail:updateeventdatastore", "cloudtrail:stopeventdatastoreingestion")
	add("budgets and cost controls",
		"budgets:modifybudget", "budgets:createbudgetaction", "budgets:updatebudgetaction", "budgets:deletebudgetaction",
		"budgets:executebudgetaction", "ce:updateanomalymonitor", "ce:deleteanomalymonitor",
		"ce:updateanomalysubscription", "ce:deleteanomalysubscription", "billing:updatebillingpreferences",
		"aws-portal:modifyaccount", "aws-portal:modifybilling", "aws-portal:modifypaymentmethods")
	add("account-level settings",
		"account:closeaccount", "account:putalternatecontact", "account:deletealternatecontact",
		"account:putcontactinformation", "account:startprimaryemailupdate", "account:acceptprimaryemailupdate",
		"account:putaccountname", "account:enableregion", "account:disableregion", "organizations:leaveorganization",
		"iam:updateaccountpasswordpolicy", "iam:deleteaccountpasswordpolicy", "iam:setsecuritytokenservicepreferences",
		"iam:enableoutboundwebidentityfederation", "iam:disableorganizationsrootcredentialsmanagement",
		"iam:disableorganizationsrootsessions", "iam:enableorganizationsrootcredentialsmanagement",
		"iam:enableorganizationsrootsessions", "iam:createaccountalias", "iam:deleteaccountalias",
		"ec2:disableebsencryptionbydefault", "ec2:modifyebsdefaultkmskeyid", "ec2:resetebsdefaultkmskeyid",
		"ec2:disablesnapshotblockpublicaccess", "ec2:disableimageblockpublicaccess", "ec2:enableserialconsoleaccess",
		"ec2:modifyinstancemetadatadefaults")
	add("boundary statements (allow_iam on): a role or user is created with the workload boundary, or not at all",
		"iam:createrole", "iam:createuser", "iam:putrolepermissionsboundary", "iam:putuserpermissionsboundary")
	add("boundary statements (allow_iam on): the boundary stays on",
		"iam:deleterolepermissionsboundary", "iam:deleteuserpermissionsboundary")
	add("boundary statements (allow_iam on): the guardrail and boundary policies stay as they are",
		"iam:createpolicyversion", "iam:deletepolicy", "iam:deletepolicyversion", "iam:setdefaultpolicyversion")
	add("boundary statements (allow_iam on): the guardrail stays attached", "iam:detachrolepolicy")
	add("#392 irreversible class: deleting a database, instance, volume, snapshot, backup, VPC or KMS key",
		"rds:deletedbinstance", "rds:deletedbcluster", "rds:deleteglobalcluster", "rds:deletedbsnapshot",
		"rds:deletedbclustersnapshot", "rds:deletedbinstanceautomatedbackup", "rds:deletedbclusterautomatedbackup",
		"rds:deletetenantdatabase", "rds:deletedbshardgroup", "dsql:deletecluster", "dynamodb:deletetable",
		"dynamodb:deletebackup", "elasticache:deletecachecluster", "elasticache:deletereplicationgroup",
		"elasticache:deleteglobalreplicationgroup", "elasticache:deleteserverlesscache",
		"elasticache:deletesnapshot", "elasticache:deleteserverlesscachesnapshot", "memorydb:deletecluster",
		"memorydb:deletemultiregioncluster", "memorydb:deletesnapshot", "redshift:deletecluster",
		"redshift:deleteclustersnapshot", "redshift-serverless:deletenamespace",
		"redshift-serverless:deletesnapshot", "docdb-elastic:deletecluster", "docdb-elastic:deleteclustersnapshot",
		"es:deletedomain", "es:deleteelasticsearchdomain", "aoss:deletecollection", "ec2:terminateinstances",
		"ec2:deletevolume", "ec2:deletesnapshot", "ec2:deletevpc", "elasticfilesystem:deletefilesystem",
		"fsx:deletefilesystem", "fsx:deletevolume", "fsx:deletebackup", "fsx:deletesnapshot",
		"kms:schedulekeydeletion", "kms:deleteimportedkeymaterial", "backup:deletebackupvault",
		"backup:deleterecoverypoint", "backup:deletebackupvaultlockconfiguration",
		"backup:updaterecoverypointlifecycle")
	add("IAM Roles Anywhere: what lets apps run without a sign-in",
		"rolesanywhere:createprofile", "rolesanywhere:createtrustanchor", "rolesanywhere:deleteattributemapping",
		"rolesanywhere:deletecrl", "rolesanywhere:deleteprofile", "rolesanywhere:deletetrustanchor",
		"rolesanywhere:disablecrl", "rolesanywhere:disableprofile", "rolesanywhere:disabletrustanchor",
		"rolesanywhere:enablecrl", "rolesanywhere:enableprofile", "rolesanywhere:enabletrustanchor",
		"rolesanywhere:importcrl", "rolesanywhere:putattributemapping", "rolesanywhere:putnotificationsettings",
		"rolesanywhere:resetnotificationsettings", "rolesanywhere:tagresource", "rolesanywhere:untagresource",
		"rolesanywhere:updatecrl", "rolesanywhere:updateprofile", "rolesanywhere:updatetrustanchor")
	return m
}()

func TestGuardedWithGuardrailKeepsEveryDeny(t *testing.T) {
	catalogActions(t) // load once, before the parallel subtests
	var seen sync.Map // guardrailAdds keys that changed a decision somewhere
	var checked int64
	var mu sync.Mutex
	t.Cleanup(func() {
		t.Logf("%d decisions compared", checked)
		for a, why := range guardrailAdds {
			if _, ok := seen.Load(a); !ok {
				t.Errorf("guardrailAdds lists %s (%s), but no config decides differently on it: stale entry", a, why)
			}
		}
	})
	i := 0
	for _, c := range equivConfigs() {
		if c.el == nil {
			continue
		}
		i++
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			full, err := ElevatedPolicy(c.partition, c.s3Read, *c.el)
			if err != nil {
				t.Fatal(err)
			}
			guarded, err := ElevatedPolicyGuarded(c.partition, c.s3Read, *c.el)
			if err != nil {
				t.Fatal(err)
			}
			rendered := renderTemplate(t, "guardrail", c.partition, testAccount)
			guardrail := forEval(t, rendered)
			_, bySid := renderedStatements(t, rendered)
			ownKept := strs(bySid["CuliBoxAppRolesKept"]["Action"]) // denied on agentbox-* names only
			pol := "arn:" + c.partition + ":iam::" + testAccount + ":policy/"
			grARN, bdARN := pol+"agentbox-write-guardrail", pol+"agentbox-workload-boundary"

			cands := map[string]bool{}
			for _, p := range slices.Concat(denyActionPatterns(t, full), denyActionPatterns(t, guarded), denyActionPatterns(t, guardrail)) {
				for _, a := range expandCatalog(t, p) {
					cands[a] = true
				}
			}
			n := 0
			for a := range cands {
				la := strings.ToLower(a)
				ctxs := []map[string]string{nil}
				res := resourcesFor(c.partition, a)
				switch {
				case strings.HasPrefix(a, "kms:"):
					ctxs = append(ctxs, viaS3)
				case strings.HasPrefix(a, "iam:"):
					res = append(res, grARN, bdARN)
					switch la {
					case "iam:createrole", "iam:createuser", "iam:putrolepermissionsboundary", "iam:putuserpermissionsboundary":
						ctxs = append(ctxs, map[string]string{"iam:PermissionsBoundary": bdARN},
							map[string]string{"iam:PermissionsBoundary": pol + "p"})
					case "iam:detachrolepolicy":
						ctxs = append(ctxs, map[string]string{"iam:PolicyARN": grARN},
							map[string]string{"iam:PolicyARN": "arn:" + c.partition + ":iam::aws:policy/ReadOnlyAccess"})
					}
				}
				for _, r := range res {
					for _, ctx := range ctxs {
						was := evaluate(t, full, evalReq{a, r, ctx})
						now := evaluate(t, guarded, evalReq{a, r, ctx})
						if evaluate(t, guardrail, evalReq{a, r, ctx}) == "deny" {
							now = "deny"
						}
						n++
						if was == now {
							continue
						}
						if _, ok := guardrailAdds[la]; ok && was == "allow" && now == "deny" {
							seen.Store(la, true)
							continue
						}
						if (r == grARN || r == bdARN) && was == "allow" && now == "deny" && anyGlob(ownKept, a, true) {
							continue // an IAM change on CuliBox's own names
						}
						t.Errorf("%s %v %+v: %s on %s (ctx %v): full %s, guarded+guardrail %s", c.partition, c.s3Read, c.el, a, r, ctx, was, now)
					}
				}
			}
			mu.Lock()
			checked += int64(n)
			mu.Unlock()
		})
	}
}

func TestGuardedDropsOnlyTheMovedEntries(t *testing.T) {
	moved := packActions(guardedMoved)
	for _, c := range []equivConfig{
		{"aws", nil, &Elevation{}},
		{"aws", []string{"culishop-tfstate"}, &Elevation{AllowIAM: true, BoxBucketPrefix: "culibox-", PassRolePrefix: "lab-"}},
		{"aws-us-gov", longS3Read, &Elevation{BoxBucketPrefix: longBoxPrefix, PassRolePrefix: longRolePrefix}},
		{"aws-us-gov", nil, &Elevation{AllowIAM: true}},
	} {
		full, err := ElevatedPolicy(c.partition, c.s3Read, *c.el)
		if err != nil {
			t.Fatal(err)
		}
		guarded, err := ElevatedPolicyGuarded(c.partition, c.s3Read, *c.el)
		if err != nil {
			t.Fatal(err)
		}
		var f, g struct {
			Version   string
			Statement []map[string]any
		}
		if err := json.Unmarshal([]byte(full), &f); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(guarded), &g); err != nil {
			t.Fatal(err)
		}
		// st[2] is the Resource "*" Deny holding every unconditional entry.
		if f.Statement[2]["Resource"] != "*" || f.Statement[2]["Effect"] != "Deny" {
			t.Fatalf("statement 2 is not the Resource * Deny: %v", f.Statement[2])
		}
		var want []any
		for _, a := range strs(f.Statement[2]["Action"]) {
			if !slices.Contains(moved, a) {
				want = append(want, a)
			}
		}
		if len(want) == len(strs(f.Statement[2]["Action"])) {
			t.Errorf("%s %+v: guarded drops nothing", c.partition, c.el)
		}
		if len(want) == 0 { // nothing left: the statement goes, IAM refuses one with no actions
			f.Statement = slices.Delete(f.Statement, 2, 3)
		} else {
			f.Statement[2]["Action"] = want
		}
		if !reflect.DeepEqual(f, g) {
			t.Errorf("%s %+v: guarded is not full minus the moved entries:\nwant %v\ngot  %v", c.partition, c.el, f.Statement, g.Statement)
		}
	}
}
