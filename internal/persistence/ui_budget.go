package persistence

import (
	"encoding/json"
	"releasecontrol/internal/domain"
)

const uiByteLimit = 7 << 20

type uiGroupBudget struct {
	groups     map[string][]json.RawMessage
	sizes      map[string]int
	total      int
	reserved   int
	projection *domain.UIProjection
}

func newUIGroupBudget(groups map[string][]json.RawMessage, p *domain.UIProjection, reserved int) *uiGroupBudget {
	b := &uiGroupBudget{groups: groups, sizes: map[string]int{}, projection: p, reserved: reserved}
	for kind, docs := range groups {
		for _, d := range docs {
			b.sizes[kind] += len(d)
			b.total += len(d)
		}
	}
	return b
}

func (b *uiGroupBudget) add(kind string, doc json.RawMessage) {
	b.groups[kind] = append(b.groups[kind], doc)
	b.sizes[kind] += len(doc)
	b.total += len(doc)
	b.trim()
}

// Bound the assembled response after the separate history windows are loaded.
// Dropping a row here never changes stored records.
func budgetUIGroups(groups map[string][]json.RawMessage, p *domain.UIProjection, reserved int) {
	newUIGroupBudget(groups, p, reserved).trim()
}

func uiDocumentID(doc json.RawMessage) string {
	var v struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(doc, &v)
	return v.ID
}

func uiDocumentFeatureID(doc json.RawMessage) string {
	var v struct {
		FeatureID string `json:"feature_id"`
	}
	_ = json.Unmarshal(doc, &v)
	return v.FeatureID
}

func (b *uiGroupBudget) trim() {
	for b.total+b.reserved > uiByteLimit {
		kind, heaviest := "", -1
		for candidate, docs := range b.groups {
			if candidate == "products" || len(docs) == 0 {
				continue
			}
			if b.sizes[candidate] > heaviest || b.sizes[candidate] == heaviest && candidate < kind {
				kind, heaviest = candidate, b.sizes[candidate]
			}
		}
		if kind == "" {
			return // Only protected records remain.
		}
		docs := b.groups[kind]
		dropped := docs[0]
		b.total -= len(dropped)
		b.sizes[kind] -= len(dropped)
		if kind == "memories" {
			var memory struct {
				Kind string `json:"kind"`
			}
			_ = json.Unmarshal(dropped, &memory)
			markUITruncated(b.projection, "memories:"+memory.Kind)
		} else {
			markUITruncated(b.projection, kind)
		}
		docs[0] = nil
		b.groups[kind] = docs[1:]
	}
}
