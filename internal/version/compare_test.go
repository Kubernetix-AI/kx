package version

import (
	"strings"
	"testing"
)

// Moved from internal/deploy (TestVersionOf) with the function.
func TestParse(t *testing.T) {
	tests := []struct{ tag, want string }{
		{"v1.2.3", "1.2.3"},
		{"1.2.3", "1.2.3"},
		{"v0.0.11", "0.0.11"},
		{"v1.0.0-rc.1", "1.0.0-rc.1"},
		{"2.0.0-beta-2.x", "2.0.0-beta-2.x"},
		{"v10.20.30", "10.20.30"},
		{"V1.2.3", ""},        // only a lowercase v
		{"v1.2", ""},          // three numbers
		{"1.10", ""},          // three numbers
		{"1.2.3.4", ""},       // three numbers
		{"v01.2.3", ""},       // no leading zeros
		{"1.2.3-rc.01", ""},   // nor in a numeric pre-release part
		{"1.2.3+build.5", ""}, // a registry tag can't hold +
		{"1.2.3-", ""},        // an empty pre-release
		{"1.2.3-rc..1", ""},   // an empty pre-release part
		{"release-1.2.3", ""}, // not a version
		{"v1.x.0", ""},        // not a version
		{"v1.2.3\n", ""},      // nothing around it
		{"latest", ""},        // not a version
		{"dev", ""},           // a build without a version
		{"", ""},              // nothing

		// Longer than a registry tag.
		{"1.2.3-" + strings.Repeat("a", 130), ""},
		{strings.Repeat("9", 200) + ".0.0", ""},
	}
	for _, tt := range tests {
		if got := Parse(tt.tag); got != tt.want {
			t.Errorf("Parse(%q) = %q, want %q", tt.tag, got, tt.want)
		}
	}
}

// Versions compare as versions, never as strings (kx import's
// cli_min_version, D22): 1.10.0 is newer than 1.9.0.
func TestCompare(t *testing.T) {
	tests := []struct {
		a, b string
		want int
	}{
		{"1.10.0", "1.9.0", 1},
		{"1.9.0", "1.10.0", -1},
		{"1.3.0", "1.3.0", 0},
		{"1.3.0", "1.3.0-rc.1", 1}, // a release after its pre-releases
		{"1.3.0-rc.1", "1.3.0", -1},
		{"1.0.0-rc.2", "1.0.0-rc.10", -1},        // pre-release numbers by value
		{"1.0.0-alpha.beta", "1.0.0-alpha.1", 1}, // words after numbers
		{"1.0.0-alpha", "1.0.0-alpha.1", -1},     // more parts sort later
		{"1.0.0-alpha", "1.0.0-beta", -1},
		{"2.0.0", "1.99.99", 1},
		{"0.0.10", "0.0.9", 1},
		{"100000000000000000000.0.0", "99999999999999999999.0.0", 1},
	}
	for _, tt := range tests {
		if got := Compare(tt.a, tt.b); got != tt.want {
			t.Errorf("Compare(%q, %q) = %d, want %d", tt.a, tt.b, got, tt.want)
		}
	}
}

// Every pair of the semantic versioning specification's example ordering
// compares as it lists them.
func TestCompare_SpecOrder(t *testing.T) {
	order := []string{"1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0-beta", "1.0.0-beta.2", "1.0.0-beta.11", "1.0.0-rc.1", "1.0.0", "2.0.0", "2.1.0", "2.1.1"}
	for i := range order {
		for j := range order {
			want := 0
			switch {
			case i < j:
				want = -1
			case i > j:
				want = 1
			}
			if got := Compare(order[i], order[j]); got != want {
				t.Errorf("Compare(%q, %q) = %d, want %d", order[i], order[j], got, want)
			}
		}
	}
}
