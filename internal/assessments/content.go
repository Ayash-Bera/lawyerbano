package assessments

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

// ContentPackage is private input for the existing staff draft/publication routes.
type ContentPackage struct {
	Version      int           `json:"version"`
	Drafts       []Draft       `json:"drafts"`
	Publications []Publication `json:"publications"`
}

func DecodeContent(r io.Reader) (ContentPackage, error) {
	var p ContentPackage
	raw, err := io.ReadAll(io.LimitReader(r, (4<<20)+1))
	if err != nil || len(raw) > 4<<20 {
		return p, fmt.Errorf("content size/read: %w", ErrValidation)
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&p) != nil {
		return ContentPackage{}, fmt.Errorf("content JSON: %w", ErrValidation)
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return ContentPackage{}, fmt.Errorf("content trailing JSON: %w", ErrValidation)
	}
	if err = p.Validate(); err != nil {
		return ContentPackage{}, err
	}
	return p, nil
}

func (d Draft) Validate() error {
	count := 0
	for _, present := range []bool{d.Bank != nil, d.Offer != nil, d.Choice != nil} {
		if present {
			count++
		}
	}
	if count != 1 || d.Bank != nil && d.Bank.Validate() != nil || d.Offer != nil && d.Offer.Validate() != nil || d.Choice != nil && d.Choice.Validate() != nil {
		return ErrValidation
	}
	return nil
}

func (p Publication) Validate() error {
	if !ID(p.ID) || (p.Kind != "offer" && p.Kind != "choice") || !bounded(p.ApprovalRef, 500) {
		return ErrValidation
	}
	return nil
}

func (p ContentPackage) Validate() error {
	if p.Version != 1 || len(p.Drafts) == 0 || len(p.Drafts) > 300 || len(p.Publications) > 200 {
		return ErrValidation
	}
	banks, offers, choices := map[string]Bank{}, map[string]Offer{}, map[string]Choice{}
	ids, versions := map[string]bool{}, map[string]bool{}
	for n, d := range p.Drafts {
		invalid := func() error { return fmt.Errorf("draft %d: %w", n+1, ErrValidation) }
		raw, err := json.Marshal(d)
		if err != nil || len(raw) > 96<<10 || d.Validate() != nil {
			return invalid()
		}
		var id, version string
		switch {
		case d.Bank != nil:
			b := *d.Bank
			id, version = b.ID, fmt.Sprintf("bank/%s/%d", b.SubjectID, b.Version)
			banks[id] = b
		case d.Offer != nil:
			o := *d.Offer
			b, ok := banks[o.BankID]
			if !ok || b.ValidateOffer(o) != nil {
				return invalid()
			}
			id, version = o.ID, fmt.Sprintf("offer/%s/%d", o.SubjectID, o.Version)
			offers[id] = o
		case d.Choice != nil:
			c := *d.Choice
			for _, item := range c.Items {
				o, ok := offers[item.OfferID]
				if !ok || item.Title != o.Title || c.Nonproduction != o.Nonproduction {
					return invalid()
				}
			}
			id = c.ID
			choices[id] = c
		}
		if ids[id] || version != "" && versions[version] {
			return invalid()
		}
		ids[id] = true
		versions[version] = true
	}
	seen, published := map[string]bool{}, map[string]bool{}
	for n, v := range p.Publications {
		invalid := func() error { return fmt.Errorf("publication %d: %w", n+1, ErrValidation) }
		key := v.Kind + "/" + v.ID
		if v.Validate() != nil || seen[key] {
			return invalid()
		}
		seen[key] = true
		if v.Kind == "offer" {
			o, ok := offers[v.ID]
			if !ok || v.Published && !banks[o.BankID].Reviewed() {
				return invalid()
			}
			published[v.ID] = v.Published
		} else {
			c, ok := choices[v.ID]
			if !ok {
				return invalid()
			}
			for _, item := range c.Items {
				if v.Published && !published[item.OfferID] {
					return invalid()
				}
			}
		}
	}
	return nil
}
