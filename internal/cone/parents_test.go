package cone

import (
	"bytes"
	"errors"
	"testing"
)

func TestParentsCoverageAndDecision(t *testing.T) {
	c, err := NewWithOptions([]string{"src/foo"}, nil, Options{Parents: true})
	if err != nil {
		t.Fatal(err)
	}
	if !c.Parents() {
		t.Fatal("Parents() = false, want true")
	}
	cases := []struct {
		path    string
		covered bool
		member  string
		parents bool
	}{
		{"README", true, "", true},
		{"Makefile", true, "", true},
		{"src/Makefile", true, "", true},
		{"src/foo", true, "src/foo", false},
		{"src/foo/a.c", true, "src/foo", false},
		{"src/foo/sub/b.c", true, "src/foo", false},
		{"docs/d.txt", false, "", false},
		{"src/bar/b.c", false, "", false},
		{"src/bar/sub/c.c", false, "", false},
		{"src-x/a.c", false, "", false},
	}
	for _, tc := range cases {
		d := c.Decide(tc.path)
		if d.Covered != tc.covered || d.Member != tc.member || d.Parents != tc.parents {
			t.Errorf("Decide(%q) = %+v, want {Covered:%v Member:%q Parents:%v}",
				tc.path, d, tc.covered, tc.member, tc.parents)
		}
		if c.Covers(tc.path) != tc.covered {
			t.Errorf("Covers(%q) = %v, want %v", tc.path, c.Covers(tc.path), tc.covered)
		}
	}
	// File member's own directory qualifies (§3.4).
	fileCone, err := NewWithOptions([]string{"src/foo/a.c"}, nil, Options{Parents: true})
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{
		"README": true, "src/build": true, "src/foo/b.c": true,
		"src/foo/a.c": true, "src/foo/sub/c.c": false, "src/bar/x.c": false,
	} {
		if got := fileCone.Covers(path); got != want {
			t.Errorf("fileCone.Covers(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestParentsExclusionAndSubtree(t *testing.T) {
	// An exclusion still decides over parents, even below a re-inclusion (§3.4).
	c, err := NewWithOptions(
		[]string{"src", "src/vendor/keep"}, []string{"src/vendor"}, Options{Parents: true},
	)
	if err != nil {
		t.Fatal(err)
	}
	d := c.Decide("src/vendor/x.c")
	if d.Covered || d.Member != "src/vendor" || !d.Excluded() || d.Parents {
		t.Fatalf("excluded ancestor file: got %+v, want excluded by src/vendor", d)
	}
	if !c.Covers("src/vendor/keep/k.c") || !c.Covers("README") {
		t.Fatal("re-inclusion or root file not covered")
	}

	// CoversSubtree ignores parents; IntersectsSubtree prunes sibling dirs.
	narrow, err := NewWithOptions([]string{"src/foo"}, nil, Options{Parents: true})
	if err != nil {
		t.Fatal(err)
	}
	if narrow.CoversSubtree("docs") || narrow.IntersectsSubtree("docs") {
		t.Fatal("sibling top-level dir should not intersect subtree")
	}
	if narrow.CoversSubtree("src/bar") || narrow.IntersectsSubtree("src/bar") {
		t.Fatal("sibling dir src/bar should not intersect subtree")
	}
	if !narrow.IntersectsSubtree("src") || !narrow.IntersectsSubtree("src/foo") {
		t.Fatal("ancestor/included dir should intersect subtree")
	}
}

func TestParentsMayCover(t *testing.T) {
	c, err := NewWithOptions([]string{"src/foo"}, nil, Options{Parents: true})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		first, limit string
		want         bool
	}{
		{"a/b.txt", "a/z.txt", false},         // wholly inside subdir a/
		{"a/b.txt", "b.txt", true},            // may hold root file a0..b
		{"README", "a/b.txt", true},           // root file at first
		{"docs/a.txt", "docs/z.txt", false},   // wholly inside docs/
		{"src/bar/a.c", "src/bar/z.c", false}, // wholly inside src/bar/
		{"src/bar/a.c", "src/foo/a.c", true},  // may hold src/baz.c
		{"src/a.c", "src/bar/a.c", true},      // file directly in src/
		{"src0/a.c", "src0/z.c", false},       // inside src0/
		{"src-x/a.c", "src-x/z.c", false},     // inside src-x/
		{"src-x/a.c", "src/a.c", true},        // spans src/
		{"tools/a.c", "", true},               // unbounded above may hold z.txt at root
		{"zzz/a.c", "zzz/z.c", false},         // wholly inside zzz/
		{"src/foo/a.c", "src/foo/z.c", true},  // inside inclusion
	}
	for _, tc := range cases {
		if got := c.MayCover(tc.first, tc.limit); got != tc.want {
			t.Errorf("MayCover(%q, %q) = %v, want %v", tc.first, tc.limit, got, tc.want)
		}
	}
}

func TestParentsSerializationAndBounds(t *testing.T) {
	// Path-less cone with parents=true is refused with ErrBounds (with or without horizon).
	if _, err := NewWithOptions(nil, nil, Options{Parents: true}); !errors.Is(err, ErrBounds) {
		t.Fatalf("empty+parents: got %v, want ErrBounds", err)
	}
	h, err := NewHorizon("0123456789abcdef0123456789abcdef01234567", RuleDescendants, DepthContent)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewWithOptions(nil, nil, Options{Horizon: &h, Parents: true}); !errors.Is(err, ErrBounds) {
		t.Fatalf("horizon-only+parents: got %v, want ErrBounds", err)
	}

	// Version 4: path cone with parents (matches zit serial_version_exclusions_parents = 4).
	c4, err := NewWithOptions([]string{"src/foo"}, nil, Options{Parents: true})
	if err != nil {
		t.Fatal(err)
	}
	want4 := []byte{0, 4, 1, 0, 7, 0, 's', 'r', 'c', '/', 'f', 'o', 'o'}
	if got := c4.Serialize(); !bytes.Equal(got, want4) {
		t.Fatalf("v4 bytes = % x, want % x", got, want4)
	}
	back4, err := Parse(want4)
	if err != nil || !back4.Equal(c4) || !back4.Parents() {
		t.Fatalf("Parse(v4) = %v, %v", back4, err)
	}
	plain, _ := New([]string{"src/foo"}, nil)
	if plain.Equal(c4) || plain.Digest() == c4.Digest() {
		t.Fatal("parents=true must differ from parents=false in Equal and Digest")
	}

	// Version 5: horizon + path cone with parents (matches zit serial_version_horizon_parents = 5).
	c5, err := c4.WithHorizon(&h)
	if err != nil {
		t.Fatal(err)
	}
	want5 := append([]byte{0, 5, 1, 0, 0, 40}, h.Hash()...)
	want5 = append(want5, 0, 7, 0, 's', 'r', 'c', '/', 'f', 'o', 'o')
	if got := c5.Serialize(); !bytes.Equal(got, want5) {
		t.Fatalf("v5 bytes = % x, want % x", got, want5)
	}
	back5, err := Parse(want5)
	if err != nil || !back5.Equal(c5) || !back5.Parents() {
		t.Fatalf("Parse(v5) = %v, %v", back5, err)
	}

	// With, Without, WithHorizon, WithParents preserve/toggle parents.
	widened, err := c5.With([]string{"lib"}, nil)
	if err != nil || !widened.Parents() {
		t.Fatalf("With lost parents: %v, %v", widened, err)
	}
	narrowed, err := widened.Without([]string{"lib"})
	if err != nil || !narrowed.Parents() {
		t.Fatalf("Without lost parents: %v, %v", narrowed, err)
	}
	droppedH, err := c5.WithHorizon(nil)
	if err != nil || !droppedH.Parents() || !droppedH.Equal(c4) {
		t.Fatalf("WithHorizon(nil) = %v, %v", droppedH, err)
	}
	noParents, err := c4.WithParents(false)
	if err != nil || noParents.Parents() || !noParents.Equal(plain) {
		t.Fatalf("WithParents(false) = %v, %v", noParents, err)
	}
}
