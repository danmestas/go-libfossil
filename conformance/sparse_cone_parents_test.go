package conformance

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/danmestas/go-libfossil/internal/cone"
	"github.com/danmestas/go-libfossil/internal/content"
	"github.com/danmestas/go-libfossil/internal/hash"
	"github.com/danmestas/go-libfossil/internal/manifest"
	"github.com/danmestas/go-libfossil/internal/repo"
	"github.com/danmestas/go-libfossil/internal/sync"
	"github.com/danmestas/go-libfossil/internal/xfer"
)

func scParentsCases() []scCase {
	return []scCase{
		{Case{ID: "sparsecone.3.4.parents-coverage", Req: "SC-3.4-1"}, scParentsCoverage},
		{Case{ID: "sparsecone.3.4.parents-serial-range", Req: "SC-3.4-2"}, scParentsSerialRange},
		{Case{ID: "sparsecone.6.1.cone-parents-wire", Req: "SC-6.1-3"}, scConeParentsWire},
	}
}

func TestSparseConeParents(t *testing.T) {
	for _, c := range scParentsCases() {
		t.Run(c.ID, func(t *testing.T) {
			if err := c.run(t); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func scParentsFixtureFiles() map[string]string {
	return map[string]string{
		"README":               "root readme\n",
		"Makefile":             "root makefile\n",
		"docs/guide.md":        "docs guide\n",
		"src/Makefile":         "src makefile\n",
		"src/bar/b.c":          "sibling bar\n",
		"src/foo/a.c":          "foo a\n",
		"src/foo/sub/s.c":      "foo sub\n",
		"src/foo/gen/g.c":      "foo gen\n",
		"src/foo/gen/keep/k.c": "foo gen keep\n",
		"tools/tool.go":        "tools\n",
	}
}

// scParentsCoverage checks SC-3.4-1: parents covers root and proper ancestor
// directories of inclusions without overriding member decisions, exclusions
// stay excluded even below a re-inclusion, a file member's own directory
// qualifies, a path-less cone cannot carry parents, and a worktree checkout
// materializes the exact covered file set.
func scParentsCoverage(t *testing.T) error {
	c, err := cone.NewWithOptions(
		[]string{"src/foo", "src/foo/gen/keep"}, []string{"src/foo/gen"}, cone.Options{Parents: true},
	)
	if err != nil {
		return err
	}
	wantCovered := []string{
		"Makefile", "README", "src/Makefile",
		"src/foo/a.c", "src/foo/gen/keep/k.c", "src/foo/sub/s.c",
	}
	f := newSCSyncRepo(t, scParentsFixtureFiles())
	co := f.open(t, c, f.c1)
	if err := scSameList("parents checkout", scOnDisk(t, co.Dir()), wantCovered); err != nil {
		return err
	}
	// Exclusion still overrides parents even above a re-inclusion.
	if d := c.Decide("src/foo/gen/g.c"); d.Covered || !d.Excluded() || d.Member != "src/foo/gen" {
		return expectf("excluded ancestor file decision = %+v", d)
	}
	// A file member's own directory qualifies.
	fileC, err := cone.NewWithOptions([]string{"src/foo/a.c"}, nil, cone.Options{Parents: true})
	if err != nil {
		return err
	}
	if !fileC.Covers("src/foo/other.c") || !fileC.Covers("src/Makefile") || !fileC.Covers("README") {
		return expectf("file member parents did not cover ancestor levels")
	}
	if fileC.Covers("src/foo/sub/s.c") || fileC.Covers("docs/guide.md") {
		return expectf("file member parents leaked into sibling/child subtree")
	}
	// A cone with no path members cannot carry parents.
	if _, err := cone.NewWithOptions(nil, nil, cone.Options{Parents: true}); !errors.Is(err, cone.ErrBounds) {
		return expectf("path-less parents cone err = %v, want ErrBounds", err)
	}
	h, err := cone.NewHorizon(horizonHash, cone.RuleDescendants, cone.DepthContent)
	if err != nil {
		return err
	}
	if _, err := cone.NewWithOptions(nil, nil, cone.Options{Horizon: &h, Parents: true}); !errors.Is(err, cone.ErrBounds) {
		return expectf("horizon-only parents cone err = %v, want ErrBounds", err)
	}
	return nil
}

// scParentsSerialRange checks SC-3.4-2: parents cones serialize under distinct
// version bytes (4 without horizon, 5 with horizon), round-trip canonically,
// digest distinctly from non-parents cones, and MayCover treats ranges that
// may hold parent-level paths as intersecting while still pruning sibling trees.
func scParentsSerialRange(t *testing.T) error {
	c, err := cone.NewWithOptions([]string{"src/foo"}, nil, cone.Options{Parents: true})
	if err != nil {
		return err
	}
	plain, err := cone.New([]string{"src/foo"}, nil)
	if err != nil {
		return err
	}
	raw4 := c.Serialize()
	if len(raw4) < 2 || raw4[0] != 0 || raw4[1] != 4 {
		return expectf("v4 prefix = % x, want 00 04", raw4[:min(len(raw4), 2)])
	}
	if bytes.Equal(raw4, plain.Serialize()) || c.Digest() == plain.Digest() {
		return expectf("parents cone did not serialize/digest distinctly")
	}
	back4, err := cone.Parse(raw4)
	if err != nil || !back4.Equal(c) {
		return expectf("Parse(v4) = %v, %v", back4, err)
	}
	h, err := cone.NewHorizon(horizonHash, cone.RuleLeaves, cone.DepthContent)
	if err != nil {
		return err
	}
	ch, err := c.WithHorizon(&h)
	if err != nil {
		return err
	}
	raw5 := ch.Serialize()
	if len(raw5) < 2 || raw5[0] != 0 || raw5[1] != 5 {
		return expectf("v5 prefix = % x, want 00 05", raw5[:min(len(raw5), 2)])
	}
	back5, err := cone.Parse(raw5)
	if err != nil || !back5.Equal(ch) {
		return expectf("Parse(v5) = %v, %v", back5, err)
	}
	// Tree-manifest enumeration using MayCover returns all parent-level files.
	tree := newSCRepo(t, true)
	c2 := tree.commit(t, scParentsFixtureFiles(), tree.c1)
	listed, err := manifest.ListFilesFiltered(tree.r, c2, c)
	if err != nil {
		return err
	}
	gotNames := make([]string, len(listed))
	for i, f := range listed {
		gotNames[i] = f.Name
	}
	want := []string{
		"Makefile", "README", "src/Makefile",
		"src/foo/a.c", "src/foo/gen/g.c", "src/foo/gen/keep/k.c", "src/foo/sub/s.c",
	}
	if err := scSameList("tree filtered files", gotNames, want); err != nil {
		return err
	}
	if c.MayCover("docs/a", "docs/z") || c.MayCover("src/bar/a", "src/bar/z") {
		return expectf("MayCover failed to prune sibling-only slots")
	}
	return nil
}

// scConeParentsWire checks SC-6.1-3: a parents cone sends pragma cone-parents
// on the wire, an aware server applies it and sends pragma cone-served, a
// request carrying both cone and cone-parents is served densely without
// cone-served, and a peer that ignores cone-parents degrades cleanly via local
// filtering to the exact same kept/elided set.
func scConeParentsWire(t *testing.T) error {
	files := scParentsFixtureFiles()
	origin := newSCSyncRepo(t, files)
	c, err := cone.NewWithOptions(
		[]string{"src/foo", "src/foo/gen/keep"}, []string{"src/foo/gen"}, cone.Options{Parents: true},
	)
	if err != nil {
		return err
	}
	// 1. Aware server: sends pragma cone-parents + cone-not, gets cone-served.
	peer := &scSyncPeer{r: origin.r}
	aware, res := scSyncClone(t, peer, sync.CloneOpts{StoreCone: c, PullPhantoms: true})
	if res.ConeServed == 0 || res.ConeServed != res.Rounds {
		return expectf("aware clone cone-served = %d/%d", res.ConeServed, res.Rounds)
	}
	wantPragmas := []string{
		"cone-parents src/foo",
		"cone-parents src/foo/gen/keep",
		"cone-not src/foo/gen",
	}
	for round, req := range peer.requests {
		var got []string
		for _, card := range req.Cards {
			if p, ok := card.(*xfer.PragmaCard); ok &&
				(p.Name == "cone" || p.Name == "cone-parents" || p.Name == "cone-not") {
				got = append(got, p.Name+" "+strings.Join(p.Values, " "))
			}
		}
		if !slices.Equal(got, wantPragmas) {
			return expectf("round %d pragmas = %q, want %q", round, got, wantPragmas)
		}
	}
	if err := scCheckParentsHoldings(aware, c, files); err != nil {
		return fmt.Errorf("aware clone: %w", err)
	}
	// 2. Ignorant server (strips cone-parents): local filtering keeps the exact same set.
	blind := &scParentsBlindPeer{r: origin.r}
	filtered, blindRes, err := sync.Clone(context.Background(),
		filepath.Join(t.TempDir(), "blind.fossil"), blind,
		sync.CloneOpts{StoreCone: c, PullPhantoms: true})
	if err != nil {
		return err
	}
	defer filtered.Close()
	if blindRes.ConeServed != 0 {
		return expectf("blind server sent cone-served=%d", blindRes.ConeServed)
	}
	if err := scCheckParentsHoldings(filtered, c, files); err != nil {
		return fmt.Errorf("blind clone: %w", err)
	}
	// 3. Mixed cone + cone-parents request is served densely without cone-served.
	mixedPeer := &scSyncPeer{r: origin.r}
	mixedResp, err := mixedPeer.Exchange(context.Background(), &xfer.Message{Cards: []xfer.Card{
		&xfer.PragmaCard{Name: "cone", Values: []string{"src"}},
		&xfer.PragmaCard{Name: "cone-parents", Values: []string{"src/foo"}},
		&xfer.CloneCard{Version: 3, SeqNo: 1},
	}})
	if err != nil {
		return err
	}
	if len(smCardsOf[*xfer.ErrorCard](mixedResp)) != 0 {
		return expectf("mixed cone+cone-parents drew error: %v", smCardsOf[*xfer.ErrorCard](mixedResp))
	}
	if err := scConeServedReplies(mixedPeer, false); err != nil {
		return fmt.Errorf("mixed cone+cone-parents: %w", err)
	}
	// Dense clone reply must include an out-of-cone blob (docs/guide.md).
	docsHash := hash.SHA1([]byte(files["docs/guide.md"]))
	if _, ok := scSyncPayloads(mixedResp)[docsHash]; !ok {
		return expectf("mixed cone+cone-parents reply omitted out-of-cone blob docs/guide.md")
	}
	return nil
}

func scCheckParentsHoldings(r *repo.Repo, c *cone.Cone, files map[string]string) error {
	for name, body := range files {
		if err := scSyncHolding(r, body, c.Covers(name)); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

type scParentsBlindPeer struct {
	r *repo.Repo
}

func (p *scParentsBlindPeer) Exchange(ctx context.Context, req *xfer.Message) (*xfer.Message, error) {
	stripped := make([]xfer.Card, 0, len(req.Cards))
	for _, card := range req.Cards {
		if pr, ok := card.(*xfer.PragmaCard); ok && (pr.Name == "cone-parents" || pr.Name == "cone-not") {
			continue
		}
		stripped = append(stripped, card)
	}
	return sync.HandleSync(ctx, p.r, &xfer.Message{Cards: stripped})
}

// TestZitConeParentsInterop verifies §3.4 and §6.1 against live zit 0.14.22:
// zit cloning with --cone=src/foo --cone-parents from a go-libfossil HTTP
// server, and go-libfossil cloning with Parents: true from a zit serve peer.
func TestZitConeParentsInterop(t *testing.T) {
	bin := zitHorizonBinary(t)
	files := scParentsFixtureFiles()
	origin := newSCSyncRepo(t, files)
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	if err := os.Mkdir(home, 0o755); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(sync.XferHandler(origin.r, sync.HandleSync))
	defer srv.Close()

	// Direction 1: zit clones from go-libfossil with --cone=src/foo --cone-parents.
	zclone := filepath.Join(dir, "zclone")
	zitRun(t, bin, home, dir, "clone", "--cone=src/foo", "--cone-parents", srv.URL, zclone)
	c, err := cone.NewWithOptions([]string{"src/foo"}, nil, cone.Options{Parents: true})
	if err != nil {
		t.Fatal(err)
	}
	for name := range files {
		_, statErr := os.Stat(filepath.Join(zclone, name))
		got := statErr == nil
		if got != c.Covers(name) {
			t.Errorf("zit checkout %s exists=%v, want %v", name, got, c.Covers(name))
		}
	}

	// Direction 2: go-libfossil clones with Parents: true from zit serve.
	zorigin := filepath.Join(dir, "zorigin")
	zitRun(t, bin, home, dir, "clone", "--no-open", srv.URL, zorigin)
	zURL := zitServe(t, bin, home, zorigin)

	goClone, res, err := sync.Clone(context.Background(),
		filepath.Join(dir, "go-clone.fossil"), &sync.HTTPTransport{URL: zURL}, sync.CloneOpts{
			StoreCone:    c,
			PullPhantoms: true,
		})
	if err != nil {
		t.Fatalf("go-libfossil clone from zit failed: %v", err)
	}
	defer goClone.Close()
	if res.ConeServed == 0 {
		t.Errorf("go-libfossil clone from zit got ConeServed=0, want >0")
	}
	stored, err := content.StoreCone(goClone.DB())
	if err != nil || stored == nil || !stored.Equal(c) {
		t.Fatalf("stored cone = %v, %v; want %v", stored, err, c)
	}
	if err := scCheckParentsHoldings(goClone, c, files); err != nil {
		t.Fatalf("go-libfossil clone from zit holdings: %v", err)
	}
}
