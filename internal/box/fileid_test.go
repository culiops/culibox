package box

import "testing"

// Same is the one equality: dev:ino, and the birth time unless either side does
// not know it. Never weaker than dev:ino.
func TestFileIDSameNeedsEqualBirthWhenBothKnowIt(t *testing.T) {
	const b1, b2 = 1796176689574270431, 1796176690195278937
	for _, c := range []struct {
		name string
		a, b FileID
		want bool
	}{
		{"equal, births equal", FileID{Dev: 1, Ino: 2, Birth: b1}, FileID{Dev: 1, Ino: 2, Birth: b1}, true},
		{"inode came back, births differ", FileID{Dev: 1, Ino: 2, Birth: b1}, FileID{Dev: 1, Ino: 2, Birth: b2}, false},
		{"first birth unknown", FileID{Dev: 1, Ino: 2}, FileID{Dev: 1, Ino: 2, Birth: b2}, true},
		{"second birth unknown", FileID{Dev: 1, Ino: 2, Birth: b1}, FileID{Dev: 1, Ino: 2}, true},
		{"both unknown", FileID{Dev: 1, Ino: 2}, FileID{Dev: 1, Ino: 2}, true},
		{"inode differs, births equal", FileID{Dev: 1, Ino: 2, Birth: b1}, FileID{Dev: 1, Ino: 3, Birth: b1}, false},
		{"device differs, birth unknown", FileID{Dev: 1, Ino: 2}, FileID{Dev: 9, Ino: 2}, false},
	} {
		if got := c.a.Same(c.b); got != c.want {
			t.Errorf("%s: %+v.Same(%+v) = %v, want %v", c.name, c.a, c.b, got, c.want)
		}
		if got := c.b.Same(c.a); got != c.want {
			t.Errorf("%s: not symmetric", c.name)
		}
	}
}

// One line of the in-box stat (inBoxStatFormat) is "<dev>:<ino>:<sec>.<nsec>",
// with 0.000000000 (or 0) for a birth time stat does not know. Anything else is
// not an identity.
func TestIdentityLineParsing(t *testing.T) {
	for line, want := range map[string]FileID{
		"2049:6033056:1796176689.574270431":           {Dev: 2049, Ino: 6033056, Birth: 1796176689574270431},
		"137:564960452:0.000000000":                   {Dev: 137, Ino: 564960452},
		"137:564960452:0":                             {Dev: 137, Ino: 564960452},
		"1:2:0.000000001":                             {Dev: 1, Ino: 2, Birth: 1},
		"18446744073709551615:1:9223372035.999999999": {Dev: 18446744073709551615, Ino: 1, Birth: 9223372035999999999},
	} {
		got, ok := parseIDLine(line)
		if !ok || got.Dev != want.Dev || got.Ino != want.Ino || got.Birth != want.Birth {
			t.Errorf("parseIDLine(%q) = %+v, %v; want %+v", line, got, ok, want)
		}
	}
	for _, line := range []string{
		"", "1:2", "1:2:", ":2:0", "1::0", "1:2:3:4", "a:2:0", "-1:2:0", "+1:2:0",
		"1:2:1796176689",            // seconds alone
		"1:2:1796176689.5742",       // not nine digits
		"1:2:1796176689.5742704310", // ten digits
		"1:2:-1.000000000",          // signed
		"1:2:+1.000000000",          // signed
		"1:2: 1.000000000",          // a space
		"1:2:1.000000000 ",          // a space (lines are trimmed before)
		"1:2:0.000000000x",          // trailing text
		"1:2:1e9.000000000",         // not decimal
		"1:2:9223372036.000000000",  // past maxBirthSec
		"1:2:9223372036.999999999",  // would overflow int64 nanoseconds
		"1:18446744073709551616:0",  // overflows uint64
		"1:2:.000000000",            // no seconds
	} {
		if got, ok := parseIDLine(line); ok {
			t.Errorf("parseIDLine(%q) = %+v, want not an identity", line, got)
		}
	}
}
