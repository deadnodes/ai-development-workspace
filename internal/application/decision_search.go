package application

import (
	"context"
	"fmt"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/searchwords"
	"sort"
	"strings"
	"time"
)

const noDecisionNote = "No decision is recorded for this question. Do not derive the reason from code, merge requests or Jira: ask the person and record the answer with record_decision."

func cutRunes(s string, limit int) (string, bool) {
	r := []rune(s)
	if len(r) <= limit {
		return s, false
	}
	return string(r[:limit]), true
}

type matchedDecision struct {
	card       domain.ContextDecision
	count      int
	titleCount int
}

type decisionSource struct {
	ID, FeatureID, IntegrationID, Title, Body, Reason, Status, Commit, Actor string
	CreatedAt                                                                time.Time
}

func (s *Service) searchDecisions(ctx context.Context, q domain.ContextSearchRequest, out *domain.ContextSearchResult) error {
	out.Decisions = []domain.ContextDecision{}
	words := searchwords.Parse(q.Query)
	if len(words) == 0 {
		out.DecisionsNote = noDecisionNote
		return nil
	}
	matched := []matchedDecision{}
	found := make([]bool, len(words))
	sources := []decisionSource{}
	features := map[string]string{}
	err := s.view(ctx, func(st *domain.State) error {
		if err := requireProductRead(ctx, st, q.ProductID); err != nil {
			return err
		}
		needed := map[string]bool{}
		for _, m := range st.Memories {
			if m.Kind != "decision" || m.ProductID != q.ProductID || q.FeatureID != "" && m.FeatureID != q.FeatureID {
				continue
			}
			sources = append(sources, decisionSource{m.ID, m.FeatureID, m.IntegrationID, m.Title, m.Body, m.Reason, m.Status, m.Commit, m.Actor, m.CreatedAt})
			needed[m.FeatureID] = true
		}
		for _, f := range st.Features {
			if f.ProductID == q.ProductID && needed[f.ID] {
				features[f.ID] = f.Title
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, m := range sources {
		hits := searchwords.Match(words, m.Title+" "+m.Body+" "+m.Reason)
		titleHits := searchwords.Match(words, m.Title)
		matchedWords := []string{}
		titleCount := 0
		for i, hit := range hits {
			if hit {
				matchedWords = append(matchedWords, words[i].Text)
				found[i] = true
			}
			if titleHits[i] {
				titleCount++
			}
		}
		if len(matchedWords) == 0 {
			continue
		}
		body, bt := cutRunes(m.Body, 1000)
		reason, rt := cutRunes(m.Reason, 600)
		title, tt := cutRunes(m.Title, 256)
		featureTitle, ft := cutRunes(features[m.FeatureID], 128)
		matched = append(matched, matchedDecision{card: domain.ContextDecision{
			ID: m.ID, FeatureID: m.FeatureID, FeatureTitle: featureTitle, IntegrationID: m.IntegrationID,
			Title: title, Body: body, Reason: reason, RecordedStatus: m.Status, Commit: m.Commit,
			RecordedBy: m.Actor, CreatedAt: m.CreatedAt, MatchedBy: "words", MatchedWords: matchedWords, TextTruncated: bt || rt || tt || ft,
		}, count: len(matchedWords), titleCount: titleCount})
	}
	if len(matched) == 0 {
		out.DecisionsNote = noDecisionNote
		return nil
	}
	sort.Slice(matched, func(i, j int) bool {
		a, b := matched[i], matched[j]
		if a.count != b.count {
			return a.count > b.count
		}
		if a.titleCount != b.titleCount {
			return a.titleCount > b.titleCount
		}
		if !a.card.CreatedAt.Equal(b.card.CreatedAt) {
			return a.card.CreatedAt.After(b.card.CreatedAt)
		}
		return a.card.ID < b.card.ID
	})
	out.DecisionsTotal = len(matched)
	for i, ok := range found {
		if !ok {
			out.DecisionsMissingWords = append(out.DecisionsMissingWords, words[i].Text)
		}
	}
	limit := min(len(matched), 10)
	for i := 0; i < limit; i++ {
		out.Decisions = append(out.Decisions, matched[i].card)
	}
	out.DecisionsTruncated = len(matched) > limit
	setDecisionNote(out)
	return nil
}

func setDecisionNote(out *domain.ContextSearchResult) {
	if out.DecisionsTotal == 0 {
		out.DecisionsNote = noDecisionNote
		return
	}
	notes := []string{}
	if len(out.DecisionsMissingWords) > 0 {
		notes = append(notes, "Missing words: "+strings.Join(out.DecisionsMissingWords, ", ")+". These decisions may be about something else.")
	}
	if out.DecisionsTruncated {
		notes = append(notes, fmt.Sprintf("Showing %d of %d matching decisions; use narrower words or feature_id.", len(out.Decisions), out.DecisionsTotal))
	}
	cut := false
	for _, d := range out.Decisions {
		cut = cut || d.TextTruncated
	}
	if cut {
		notes = append(notes, "Some text is cut; read the full text with get_context_excerpt and the decision id.")
	}
	if len(notes) == 0 {
		out.DecisionsNote = "Recorded decisions matched this question."
	} else {
		out.DecisionsNote = strings.Join(notes, " ")
	}
}
