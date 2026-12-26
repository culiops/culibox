package awsscope

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// objectContentReads are the S3 actions, besides s3:GetObject and
// s3:GetObjectVersion, that hand out what is stored with an object (#487): the
// annotation reads, and the two reads replication uses.
var objectContentReads = []string{"s3:GetObjectAnnotation", "s3:GetObjectVersionAnnotation",
	"s3:GetObjectVersionAnnotationForReplication", "s3:GetObjectVersionForReplication"}

// Wherever object reads are denied, the other object content reads are too, and
// s3_read (or a box bucket) lets them through as it lets the object reads. The
// reads that carry no content stay allowed: a refresh by Terraform makes them.
func TestObjectContentReadsAreDeniedLikeObjectReads(t *testing.T) {
	const (
		human = "arn:aws:s3:::human-data/k"
		read  = "arn:aws:s3:::culishop-tfstate/env/k"
		box   = "arn:aws:s3:::culibox-lab/k"
	)
	stay := []string{"s3:ListObjectAnnotations", "s3:ListObjectVersionAnnotations", "s3:GetObjectAcl",
		"s3:GetObjectVersionAcl", "s3:GetObjectTagging", "s3:GetObjectVersionTagging", "s3:GetObjectAttributes",
		"s3:GetObjectVersionAttributes", "s3:GetObjectLegalHold", "s3:GetObjectRetention"}
	type pol struct {
		text      string
		read, box bool // s3_read names culishop-tfstate; box buckets are readable
	}
	all := map[string]pol{}
	allow := slices.Concat(objectContentReads, stay)
	for name, r := range map[string][]string{"empty": nil, "s3_read": {"culishop-tfstate"}} {
		for kind, render := range map[string]func() (string, error){
			"investigate": func() (string, error) { return SessionPolicy("aws", r) },
			"allow-list":  func() (string, error) { return AllowListPolicy("aws", allow, r) },
			"window":      func() (string, error) { return ElevatedPolicy("aws", r, Elevation{}) },
			"guarded":     func() (string, error) { return ElevatedPolicyGuarded("aws", r, Elevation{}) },
			"box window": func() (string, error) {
				return ElevatedPolicy("aws", r, Elevation{BoxBucketPrefix: "culibox-"})
			},
		} {
			p, err := render()
			if err != nil {
				t.Fatalf("%s %s: %v", kind, name, err)
			}
			all[kind+" "+name] = pol{p, r != nil, kind == "box window"}
		}
	}
	want := func(open bool) string {
		if open {
			return "allow"
		}
		return "deny"
	}
	for _, name := range slices.Sorted(maps.Keys(all)) {
		p := all[name]
		for _, a := range objectContentReads {
			for res, open := range map[string]bool{human: false, read: p.read, box: p.box} {
				if got := evaluate(t, p.text, evalReq{a, res, nil}); got != want(open) {
					t.Errorf("%s: %s on %s is %s, want %s", name, a, res, got, want(open))
				}
			}
		}
		for _, a := range stay {
			if got := evaluate(t, p.text, evalReq{a, human, nil}); got != "allow" {
				t.Errorf("%s: %s is %s, want allow", name, a, got)
			}
		}
	}
	for _, a := range objectContentReads {
		if !DeniedByScope(a) || !DeniedByScope(strings.ToLower(a)) {
			t.Errorf("DeniedByScope(%q) = false", a)
		}
	}
	for _, a := range stay {
		if DeniedByScope(a) {
			t.Errorf("DeniedByScope(%q) = true", a)
		}
	}
}

// The list is pinned, and so is that the pattern the policies write for it
// names exactly these four in AWS's catalog.
func TestS3ObjectReadDeniesPinned(t *testing.T) {
	want := []string{"s3:GetObject", "s3:GetObjectVersion", "s3:GetObjectAnnotation", "s3:GetObjectVersionAnnotation",
		"s3:GetObjectVersionAnnotationForReplication", "s3:GetObjectVersionForReplication", "s3express:CreateSession"}
	if !slices.Equal(s3ObjectReadDenies, want) {
		t.Fatalf("s3ObjectReadDenies = %v, want %v", s3ObjectReadDenies, want)
	}
	sorted := slices.Clone(objectContentReads)
	slices.Sort(sorted)
	if got := expandCatalog(t, "s3:GetObject*ation*"); !slices.Equal(got, sorted) {
		t.Fatalf("s3:GetObject*ation* expands to %v, want %v", got, sorted)
	}
}

// Every s3_read list of equal-length names that fitted before the content reads
// were added (#487) still fits, in every policy. The counts are the largest that
// fitted then.
func TestPoliciesStillHoldTheListsTheyHeld(t *testing.T) {
	maxEl := Elevation{BoxBucketPrefix: longBoxPrefix, PassRolePrefix: longRolePrefix}
	for name, c := range map[string]struct {
		render func([]string) (string, error)
		held   map[int]int // name length -> entries
	}{
		"investigate": {func(r []string) (string, error) { return SessionPolicy("aws", r) }, map[int]int{3: 67, 20: 37, 63: 17}},
		"allow-list": {func(r []string) (string, error) {
			return AllowListPolicy("aws", []string{"ce:GetCostAndUsage"}, r)
		}, map[int]int{3: 66, 20: 36, 63: 17}},
		"window": {func(r []string) (string, error) { return ElevatedPolicy("aws", r, Elevation{}) }, map[int]int{3: 24, 20: 13, 63: 6}},
		"window, longest prefixes": {func(r []string) (string, error) { return ElevatedPolicy("aws-us-gov", r, maxEl) },
			map[int]int{3: 9, 20: 5, 63: 2}},
	} {
		for l, n := range c.held {
			if _, err := c.render(slices.Repeat([]string{strings.Repeat("b", l)}, n)); err != nil {
				t.Errorf("%s: %d entries of %d characters: %v", name, n, l, err)
			}
		}
	}
}
