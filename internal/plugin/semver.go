package plugin

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Semantic versions (semver.org, without build metadata in comparisons) and
// simple ranges: comparators (>=, >, <=, <, =, ^, ~, none) joined by spaces
// or commas, all of which must hold. "*" matches every version.

var semverRe = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$`)

// Version is a parsed semantic version.
type Version struct {
	Major, Minor, Patch int
	Pre                 string
}

// ParseVersion reads a semantic version such as 1.2.3 or 1.2.3-beta.1.
func ParseVersion(s string) (Version, error) {
	m := semverRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return Version{}, fmt.Errorf("%q is not a semantic version (MAJOR.MINOR.PATCH, for example 1.0.0)", s)
	}
	var v Version
	v.Major, _ = strconv.Atoi(m[1])
	v.Minor, _ = strconv.Atoi(m[2])
	v.Patch, _ = strconv.Atoi(m[3])
	v.Pre = m[4]
	return v, nil
}

func (v Version) String() string {
	s := fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
	if v.Pre != "" {
		s += "-" + v.Pre
	}
	return s
}

// Compare returns -1, 0 or 1.
func (v Version) Compare(o Version) int {
	for _, d := range []int{v.Major - o.Major, v.Minor - o.Minor, v.Patch - o.Patch} {
		if d != 0 {
			return sign(d)
		}
	}
	switch {
	case v.Pre == o.Pre:
		return 0
	case v.Pre == "":
		return 1
	case o.Pre == "":
		return -1
	}
	a, b := strings.Split(v.Pre, "."), strings.Split(o.Pre, ".")
	for i := 0; i < len(a) && i < len(b); i++ {
		ai, aerr := strconv.Atoi(a[i])
		bi, berr := strconv.Atoi(b[i])
		switch {
		case aerr == nil && berr == nil:
			if ai != bi {
				return sign(ai - bi)
			}
		case aerr == nil:
			return -1
		case berr == nil:
			return 1
		case a[i] != b[i]:
			if a[i] < b[i] {
				return -1
			}
			return 1
		}
	}
	return sign(len(a) - len(b))
}

func sign(d int) int {
	switch {
	case d < 0:
		return -1
	case d > 0:
		return 1
	}
	return 0
}

type comparator struct {
	op string
	v  Version
}

// Range is a parsed version range.
type Range struct {
	src  string
	cmps []comparator
}

// ParseRange reads a range such as ">=0.3.0 <1.0.0", "^1.2.0" or "*".
func ParseRange(s string) (Range, error) {
	r := Range{src: strings.TrimSpace(s)}
	if r.src == "" {
		return r, fmt.Errorf("empty version range")
	}
	if r.src == "*" {
		return r, nil
	}
	for _, part := range strings.FieldsFunc(r.src, func(c rune) bool { return c == ' ' || c == ',' }) {
		op := ""
		for _, o := range []string{">=", "<=", ">", "<", "=", "^", "~"} {
			if strings.HasPrefix(part, o) {
				op = o
				break
			}
		}
		v, err := ParseVersion(strings.TrimSpace(strings.TrimPrefix(part, op)))
		if err != nil {
			return r, fmt.Errorf("%q is not a version range (use comparators such as \">=1.0.0 <2.0.0\", \"^1.2.0\" or \"*\")", s)
		}
		if op == "" {
			op = "="
		}
		r.cmps = append(r.cmps, comparator{op, v})
	}
	return r, nil
}

func (r Range) String() string { return r.src }

// Match reports whether v is in the range.
func (r Range) Match(v Version) bool {
	for _, c := range r.cmps {
		d := v.Compare(c.v)
		ok := true
		switch c.op {
		case ">=":
			ok = d >= 0
		case ">":
			ok = d > 0
		case "<=":
			ok = d <= 0
		case "<":
			ok = d < 0
		case "=":
			ok = d == 0
		case "^": // same major (same minor for 0.x)
			ok = d >= 0 && v.Major == c.v.Major && (c.v.Major > 0 || v.Minor == c.v.Minor)
		case "~": // same major and minor
			ok = d >= 0 && v.Major == c.v.Major && v.Minor == c.v.Minor
		}
		if !ok {
			return false
		}
	}
	return true
}
