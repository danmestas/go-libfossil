package sync

import (
	"slices"
	"strings"
	"testing"

	"github.com/danmestas/go-libfossil/internal/cone"
	"github.com/danmestas/go-libfossil/internal/xfer"
)

func TestConeParentsPragmasRoundTrip(t *testing.T) {
	c, err := cone.NewWithOptions(
		[]string{"src/foo", "lib space"}, []string{"src/foo/gen"}, cone.Options{Parents: true},
	)
	if err != nil {
		t.Fatal(err)
	}
	cards := conePragmas(c, "")
	var got []string
	for _, card := range cards {
		p := card.(*xfer.PragmaCard)
		got = append(got, p.Name+" "+strings.Join(p.Values, " "))
	}
	want := []string{
		`cone-parents lib\sspace`,
		`cone-parents src/foo`,
		`cone-not src/foo/gen`,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("conePragmas = %q, want %q", got, want)
	}
	parsed, err := requestCone(cards)
	if err != nil || !parsed.Equal(c) || !parsed.Parents() {
		t.Fatalf("requestCone = %v, %v; want %v", parsed, err, c)
	}
}

func TestConeParentsMixedSpellingsDense(t *testing.T) {
	cases := [][]xfer.Card{
		{
			&xfer.PragmaCard{Name: "cone", Values: []string{"src"}},
			&xfer.PragmaCard{Name: "cone-parents", Values: []string{"lib"}},
		},
		{
			&xfer.PragmaCard{Name: "cone-parents", Values: []string{"src/foo"}},
			&xfer.PragmaCard{Name: "cone", Values: []string{"lib"}},
			&xfer.PragmaCard{Name: "cone-not", Values: []string{"src/foo/gen"}},
		},
	}
	for i, cards := range cases {
		c, err := requestCone(cards)
		if err != nil || c != nil {
			t.Fatalf("case %d: requestCone = (%v, %v), want (nil, nil)", i, c, err)
		}
	}
	// Mixed path spellings alongside a horizon drop only the path members.
	cards := []xfer.Card{
		&xfer.PragmaCard{Name: "cone-parents", Values: []string{"src/foo"}},
		&xfer.PragmaCard{Name: "cone", Values: []string{"lib"}},
		&xfer.PragmaCard{Name: "horizon", Values: []string{testHorizonHash, "descendants"}},
	}
	c, err := requestCone(cards)
	if err != nil || c == nil || len(c.Include()) != 0 || c.Parents() {
		t.Fatalf("mixed+horizon: got (%v, %v), want horizon-only without parents", c, err)
	}
}

func TestConeContainsParents(t *testing.T) {
	plain, _ := cone.New([]string{"src/foo"}, nil)
	withParents, _ := cone.NewWithOptions([]string{"src/foo"}, nil, cone.Options{Parents: true})
	deeperParents, _ := cone.NewWithOptions([]string{"src/foo/bar"}, nil, cone.Options{Parents: true})
	broaderParents, _ := cone.NewWithOptions([]string{"src"}, nil, cone.Options{Parents: true})

	if coneContains(plain, withParents) {
		t.Fatal("plain cone should not contain parents cone")
	}
	if !coneContains(withParents, plain) {
		t.Fatal("parents cone should contain plain cone with same member")
	}
	if !coneContains(withParents, withParents) {
		t.Fatal("parents cone should contain itself")
	}
	if !coneContains(broaderParents, withParents) {
		t.Fatal("src+parents should contain src/foo+parents")
	}
	if coneContains(deeperParents, plain) {
		t.Fatal("src/foo/bar+parents must not contain subtree src/foo")
	}
}
