package library

import (
	"context"
	"encoding/json"
	"strings"
	"unicode"

	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Offers (P5.9): what the Concierge may offer a person from the Library
// before a goal builds something new. An offer is a published connector
// (MCP server) or skill the person may use: their own, their crew's, or
// one shared with everyone after platform review. Drafts, entries in
// review and retired ones are never offered.

// Who may use an offered entry, in the words the Concierge says.
const (
	OfferForYou      = "your own chats"
	OfferForCrew     = "your crew"
	OfferForEveryone = "everyone"
)

// maxOffers bounds one answer; the Concierge reads it whole.
const maxOffers = 30

// OfferTool is one tool of an offered connector.
type OfferTool struct {
	Name        string
	Description string
}

// Offer is one published connector or skill a person may use.
type Offer struct {
	EntryID string
	Kind    Kind
	Name    string
	// Description is the published version's own description, or the
	// entry's when the version has none.
	Description string
	Version     string
	Scope       Scope
	// CrewID is the crew that shares it, for a crew's entry.
	CrewID string
	// WhoMayUse is OfferForYou, OfferForCrew or OfferForEveryone.
	WhoMayUse string
	// Tools are a connector's tools; empty for a skill.
	Tools []OfferTool
}

// offerWords splits a need into the lower-case words worth matching:
// three letters or more, so "a", "to" and "of" match nothing.
func offerWords(need string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(strings.ToLower(need), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len([]rune(w)) >= 3 {
			out = append(out, w)
		}
	}
	return out
}

func (o Offer) matches(words []string) bool {
	if len(words) == 0 {
		return true
	}
	hay := strings.ToLower(o.Name + " " + o.Description)
	for _, t := range o.Tools {
		hay += " " + strings.ToLower(t.Name+" "+t.Description)
	}
	for _, w := range words {
		if strings.Contains(hay, w) {
			return true
		}
	}
	return false
}

// Offers lists the published connectors and skills c may use, connectors
// first. need narrows them to entries whose name, description or tools
// mention one of its words; empty lists them all. c is the person the
// offer is for: what they may not see is never returned.
func (s *Service) Offers(ctx context.Context, c identity.Caller, need string) ([]Offer, error) {
	// Never as a platform engineer: an offer is something the person can
	// use, not everything they could inspect.
	c.Groups = nil
	words := offerWords(need)
	var out []Offer
	for _, kind := range []Kind{KindMCPServer, KindSkill} {
		list, err := s.Store.ListLibraryEntries(ctx, store.LibraryFilter{Kind: string(kind), PublishedOnly: true, ViewerID: c.ID}, store.Page{Size: 200})
		if err != nil {
			return nil, err
		}
		var ids []string
		var entries []store.LibraryEntry
		for _, e := range list {
			if !s.mayUse(ctx, c, e) {
				continue
			}
			entries = append(entries, e)
			ids = append(ids, e.ID)
		}
		latest, err := s.Store.LatestPublishedVersions(ctx, ids)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			v, ok := latest[e.ID]
			if !ok {
				continue
			}
			o := Offer{EntryID: e.ID, Kind: kind, Name: e.Name, Description: e.Description, Version: v.Semver, Scope: Scope(e.Scope)}
			switch o.Scope {
			case ScopePersonal:
				o.WhoMayUse = OfferForYou
			case ScopeCrew:
				o.WhoMayUse, o.CrewID = OfferForCrew, e.ScopeID
			default:
				o.WhoMayUse = OfferForEveryone
			}
			if kind == KindMCPServer {
				var m MCPServerManifest
				if json.Unmarshal(v.Manifest, &m) == nil {
					if strings.TrimSpace(m.Description) != "" {
						o.Description = m.Description
					}
					for _, t := range m.Tools {
						o.Tools = append(o.Tools, OfferTool{Name: t.Name, Description: t.Description})
					}
				}
			}
			if !o.matches(words) {
				continue
			}
			if out = append(out, o); len(out) == maxOffers {
				return out, nil
			}
		}
	}
	return out, nil
}

// mayUse: a person's own entries, their crews', and everyone's.
func (s *Service) mayUse(ctx context.Context, c identity.Caller, e store.LibraryEntry) bool {
	switch Scope(e.Scope) {
	case ScopeOrganisation:
		return true
	case ScopePersonal:
		return e.ScopeID == c.ID
	case ScopeCrew:
		return s.Crews != nil && s.Crews.IsMember(ctx, e.ScopeID, c.ID)
	}
	return false
}
