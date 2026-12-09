package selfupgrade

import "testing"

func TestValidTag(t *testing.T) {
	for _, s := range []string{"v0.61.0", "v1.0.0"} {
		if !ValidTag(s) {
			t.Errorf("ValidTag(%q) = false, want true", s)
		}
	}
	for _, s := range []string{"v0.61", "v0.61.0-rc1", "0.61.0", "v01.2.3", "v0.61.0-3-gabc123-dirty", "", "v0.61.0\n"} {
		if ValidTag(s) {
			t.Errorf("ValidTag(%q) = true, want false", s)
		}
	}
}

func TestNewer(t *testing.T) {
	cases := []struct {
		current, latest string
		want            bool
	}{
		{"v0.61.0", "v0.62.0", true},
		{"v0.61.0", "v0.61.0", false},
		{"v0.62.0", "v0.61.9", false},
		{"v0.9.0", "v0.10.0", true},
		{"v1.0.0", "v0.99.99", false},
		{"", "v0.62.0", false},
		{"v0.61.0", "main", false},
		{"v0.61.0", "", false},
	}
	for _, c := range cases {
		if got := Newer(c.current, c.latest); got != c.want {
			t.Errorf("Newer(%q, %q) = %v, want %v", c.current, c.latest, got, c.want)
		}
	}
}
