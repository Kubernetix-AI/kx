package version

import (
	"regexp"
	"strings"
)

// versionRe matches a version: v1.2.3 or 1.2.3, with an optional
// pre-release such as -rc.1 (semantic versioning, without build metadata,
// which a registry tag can't hold).
var versionRe = regexp.MustCompile(`^v?((?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)` +
	`(?:-(?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)(?:\.(?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*))*)?)$`)

// maxLen is the longest version Parse takes: the longest image tag a
// registry takes.
const maxLen = 128

// Parse returns the version s names, without its v, or "" when s isn't one
// (a git tag such as release-1.2.3, "latest", "dev", or anything longer
// than 128 characters).
func Parse(s string) string {
	m := versionRe.FindStringSubmatch(s)
	if m == nil || len(m[1]) > maxLen {
		return ""
	}
	return m[1]
}

// Compare orders two versions Parse returned: by major, minor and patch
// number (as numbers, so 1.10.0 is after 1.9.0), then a release after its
// pre-releases, and pre-releases part by part (numbers by value, before
// words, which sort as text; more parts sort later when the rest is
// equal). It returns -1, 0 or 1.
func Compare(a, b string) int {
	aCore, aPre, _ := strings.Cut(a, "-")
	bCore, bPre, _ := strings.Cut(b, "-")
	an, bn := strings.Split(aCore, "."), strings.Split(bCore, ".")
	for i := range an {
		if c := compareNumbers(an[i], bn[i]); c != 0 {
			return c
		}
	}
	switch {
	case aPre == bPre:
		return 0
	case aPre == "":
		return 1
	case bPre == "":
		return -1
	}
	ap, bp := strings.Split(aPre, "."), strings.Split(bPre, ".")
	for i := 0; i < len(ap) && i < len(bp); i++ {
		aNum, bNum := isNumber(ap[i]), isNumber(bp[i])
		var c int
		switch {
		case aNum && bNum:
			c = compareNumbers(ap[i], bp[i])
		case aNum:
			c = -1
		case bNum:
			c = 1
		default:
			c = strings.Compare(ap[i], bp[i])
		}
		if c != 0 {
			return c
		}
	}
	return compareInts(len(ap), len(bp))
}

// compareNumbers compares two numbers written without leading zeros, of
// any length.
func compareNumbers(a, b string) int {
	if c := compareInts(len(a), len(b)); c != 0 {
		return c
	}
	return strings.Compare(a, b)
}

func compareInts(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func isNumber(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}
