package sync

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"

	"github.com/danmestas/go-libfossil/db"
	"github.com/danmestas/go-libfossil/internal/cone"
	"github.com/danmestas/go-libfossil/internal/content"
	"github.com/danmestas/go-libfossil/internal/deck"
	"github.com/danmestas/go-libfossil/internal/hash"
	"github.com/danmestas/go-libfossil/internal/horizon/seed"
	"github.com/danmestas/go-libfossil/internal/repo"
	"github.com/danmestas/go-libfossil/internal/xfer"
)

// The draft defines request pragmas, but no capability advertisement spelling.
// Unknown pragmas remain ignored by peers that predate sparse transfer.
// coneServedPragma acknowledges a reply that applied the request's whole cone
// (draft-fossil-sparse-cone-00 §6.3). It travels only from server to client.
// coneParentsPragma spells an inclusion for a cone carrying the §3.4 parents
// property (§6.1).
const (
	coneServedPragma  = "cone-served"
	coneParentsPragma = "cone-parents"
)

// horizonPragma carries a request's horizon, `pragma horizon HASH RULE`, and
// horizonServedPragma the level an origin serves it at, `pragma
// horizon-served LEVEL` (draft-fossil-horizon-00 §6.1, §6.2.5). A structural
// request adds horizonStructuralPragma and offers its held seed with
// horizonSeedPragma, `pragma horizon-seed HASH|-`; a reply names a seed it
// sends with the same pragma, and each boundary hash with horizonBelowPragma,
// `pragma horizon-below HASH` (§6.2.2, §6.2.3).
const (
	horizonPragma           = "horizon"
	horizonServedPragma     = "horizon-served"
	horizonStructuralPragma = "horizon-structural"
	horizonSeedPragma       = "horizon-seed"
	horizonBelowPragma      = "horizon-below"
)

// noSeed is the horizon-seed value of a client holding no seed.
const noSeed = "-"

// conePragmas spells c for a request: its path members, then its horizon,
// and for a structural horizon horizon-structural and the offered seed.
func conePragmas(c *cone.Cone, offer string) []xfer.Card {
	if c == nil {
		return nil
	}
	cards := make([]xfer.Card, 0, len(c.Include())+len(c.Exclude())+3)
	incPragma := "cone"
	if c.Parents() {
		incPragma = coneParentsPragma
	}
	for _, m := range c.Include() {
		cards = append(cards, &xfer.PragmaCard{Name: incPragma, Values: []string{deck.FossilEncode(m)}})
	}
	for _, m := range c.Exclude() {
		cards = append(cards, &xfer.PragmaCard{Name: "cone-not", Values: []string{deck.FossilEncode(m)}})
	}
	if h, ok := c.Horizon(); ok {
		cards = append(cards, &xfer.PragmaCard{Name: horizonPragma, Values: []string{h.Hash(), h.Rule().String()}})
		if h.Depth() == cone.DepthStructural {
			if offer == "" {
				panic("sync.conePragmas: a structural horizon needs a seed offer")
			}
			cards = append(cards, &xfer.PragmaCard{Name: horizonStructuralPragma})
			for _, entry := range h.Held() {
				cards = append(cards, &xfer.PragmaCard{Name: horizonHeldPragma, Values: []string{entry}})
			}
			cards = append(cards, &xfer.PragmaCard{Name: horizonSeedPragma, Values: []string{offer}})
		}
	}
	return cards
}

// seedOffer is the horizon-seed value naming the seed q holds (§6.2.3): the
// SHA3-256 name of its bytes, or noSeed.
func seedOffer(q db.Querier) (string, error) {
	held, err := seed.Held(q)
	if err != nil || held == nil {
		return noSeed, err
	}
	return hash.SHA3(held), nil
}

type coneScan struct {
	include, exclude, held []string
	horizon                *cone.Horizon
	structural             bool
	sawPlain, sawParents   bool
	pathMalformed          bool
}

func (s *coneScan) addPath(p *xfer.PragmaCard) error {
	if s.pathMalformed {
		return nil
	}
	if len(p.Values) != 1 || len(p.Values[0]) > 2*cone.MaxMemberLen {
		return fmt.Errorf("sparse cone: invalid member")
	}
	if p.Name == "cone" {
		s.sawPlain = true
	} else if p.Name == coneParentsPragma {
		s.sawParents = true
	}
	if s.sawPlain && s.sawParents {
		s.pathMalformed = true
		s.include, s.exclude = nil, nil
		return nil
	}
	if len(s.include)+len(s.exclude) >= cone.MaxMembers {
		return fmt.Errorf("sparse cone: too many members")
	}
	m := deck.FossilDecode(p.Values[0])
	if p.Name == "cone-not" {
		s.exclude = append(s.exclude, m)
	} else {
		s.include = append(s.include, m)
	}
	return nil
}

// requestCone reads a request's cone: its path members and its horizon, at
// the structural depth when the request carries horizon-structural, in
// either order. A malformed horizon pragma is ignored, as zit ignores one,
// and the last well-formed one stands. A request carrying both pragma cone
// and pragma cone-parents is malformed and served densely for paths (§6.1).
func requestCone(cards []xfer.Card) (*cone.Cone, error) {
	var s coneScan
	for _, card := range cards {
		p, ok := card.(*xfer.PragmaCard)
		if !ok {
			continue
		}
		switch p.Name {
		case horizonStructuralPragma:
			s.structural = true
		case horizonHeldPragma:
			if len(p.Values) == 1 && hash.IsValidHash(p.Values[0]) && len(s.held) < cone.MaxHeldEntries {
				s.held = append(s.held, p.Values[0])
			}
		case horizonPragma:
			if h, ok := requestHorizon(p); ok {
				s.horizon = &h
			}
		case "cone", coneParentsPragma, "cone-not":
			if err := s.addPath(p); err != nil {
				return nil, err
			}
		}
	}
	if len(s.include)+len(s.exclude) == 0 && s.horizon == nil {
		return nil, nil
	}
	if s.horizon != nil && s.structural {
		h, herr := cone.NewHorizon(s.horizon.Hash(), s.horizon.Rule(), cone.DepthStructural)
		if herr != nil {
			panic("sync.requestCone: a valid horizon failed to rebuild: " + herr.Error())
		}
		if len(s.held) > 0 {
			h = h.WithHeld(s.held)
		}
		s.horizon = &h
	}
	c, err := cone.NewWithOptions(s.include, s.exclude, cone.Options{
		Horizon: s.horizon,
		Parents: s.sawParents && !s.pathMalformed,
	})
	if err != nil {
		return nil, fmt.Errorf("sparse cone: %w", err)
	}
	return c, nil
}

func requestHorizon(p *xfer.PragmaCard) (cone.Horizon, bool) {
	if len(p.Values) != 2 {
		return cone.Horizon{}, false
	}
	rule, err := cone.ParseHorizonRule(p.Values[1])
	if err != nil {
		return cone.Horizon{}, false
	}
	h, err := cone.NewHorizon(p.Values[0], rule, cone.DepthContent)
	return h, err == nil
}

// servedLevel reads a horizon-served pragma's level (§6.2.5); ok is false
// for a level this implementation does not know.
func servedLevel(p *xfer.PragmaCard) (cone.HorizonDepth, bool) {
	if len(p.Values) < 1 {
		return 0, false
	}
	d, err := cone.ParseHorizonDepth(p.Values[0])
	return d, err == nil
}

// servedHistoryURL is the history interface a horizon-served pragma names
// (§6.2.5), "" when it names none or one CheckHistoryURL refuses.
func servedHistoryURL(p *xfer.PragmaCard) string {
	if len(p.Values) != 2 || repo.CheckHistoryURL(p.Values[1]) != nil {
		return ""
	}
	return p.Values[1]
}

// historyURL is the history interface this origin names in horizon-served
// (§6.2.5): its horizon-history-url setting, or "" when that is unset or
// was stored invalid past SetConfig's check, since a reply must not carry
// a token its client cannot read.
func historyURL(q db.Querier) (string, error) {
	var value string
	err := q.QueryRow("SELECT value FROM config WHERE name=?", repo.SettingHorizonHistoryURL).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) || err == nil && repo.CheckHistoryURL(value) != nil {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("handler: read %s: %w", repo.SettingHorizonHistoryURL, err)
	}
	return value, nil
}

// fallbackPrefix begins the diagnostic fallbackRemedy writes, so a caller
// can pick it out of a sync's Errors or a clone's Messages.
const fallbackPrefix = "horizon-fallback:"

// fallbackRemedy is what a store that fell back to the content horizon
// reports (§6.3): the manifests below C are now wanted, and a peer that is
// itself at a horizon does not hold them (§6.2.3, §6.4), so the remedy is a
// dense origin, named by the history interface url when a reply named one.
// It is "" when the store did not fall back.
func fallbackRemedy(q db.Querier, fell bool, url string) (string, error) {
	if q == nil {
		panic("sync.fallbackRemedy: nil querier")
	}
	if !fell {
		return "", nil
	}
	c, err := content.StoreCone(q)
	if err != nil {
		return "", err
	}
	h, ok := horizonOf(c)
	if !ok {
		return "", nil
	}
	where := "a dense origin"
	if url != "" {
		where = "the dense origin whose history is at " + url
	}
	return fmt.Sprintf(fallbackPrefix+" the structural horizon at %s was not served, so this store keeps the content horizon "+
		"and wants the manifests below it; a peer at a horizon does not hold them: pull them from %s",
		h.Hash(), where), nil
}

// requestSeedOffer is the seed a structural request says its client holds
// (§6.2.3), "" when it names none: the last well-formed horizon-seed wins.
func requestSeedOffer(cards []xfer.Card) string {
	offer := ""
	for _, card := range cards {
		p, ok := card.(*xfer.PragmaCard)
		if ok && p.Name == horizonSeedPragma && len(p.Values) == 1 && hash.IsValidHash(p.Values[0]) {
			offer = p.Values[0]
		}
	}
	return offer
}

// withDepth is c with its horizon cut at depth d.
func withDepth(c *cone.Cone, d cone.HorizonDepth) *cone.Cone {
	h, ok := c.Horizon()
	if !ok {
		panic("sync.withDepth: the cone has no horizon")
	}
	nh, err := cone.NewHorizon(h.Hash(), h.Rule(), d)
	if err != nil {
		panic("sync.withDepth: " + err.Error())
	}
	out, err := c.WithHorizon(&nh)
	if err != nil {
		panic("sync.withDepth: " + err.Error())
	}
	return out
}

// servedCluster reports a cluster artifact sent to a horizon store by an
// origin that serves its horizon (draft-fossil-horizon-00 §4.5). The store
// holds no cluster, and against such an origin it wants no name a cluster
// alone gives, so the card is dropped unstored. Only a full-form card is
// tested: a cluster's first card is an M card.
func servedCluster(served bool, deltaSrc string, payload []byte) bool {
	return served && deltaSrc == "" && isCluster(payload)
}

// isCluster reports a full artifact that parses as a cluster.
func isCluster(payload []byte) bool {
	if !bytes.HasPrefix(payload, []byte("M ")) {
		return false
	}
	d, err := deck.Parse(payload)
	return err == nil && d.Type == deck.Cluster
}
