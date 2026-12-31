package application

import (
	"context"
	"fmt"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/searchwords"
	"slices"
	"sort"
	"strings"
	"time"
)

const noDecisionNote = "No decision is recorded for this question. Do not derive the reason from code, merge requests or Jira: ask the person and record the answer with record_decision."
const askDecisionReason = " Do not guess the reason: ask the person and record the answer."

func cutRunes(s string, limit int) (string, bool) {
	r := []rune(s)
	if len(r) <= limit {
		return s, false
	}
	return string(r[:limit]), true
}

type matchedDecision struct {
	card        domain.ContextDecision
	step        int
	exact       bool
	count       int
	strongCount int
	titleCount  int
}

type decisionSource struct {
	ID, FeatureID, IntegrationID, Title, Body, Reason, Status, Commit, Actor string
	Rejected                                                                 []domain.RejectedOption
	ForcedBy, DecidedBy, Replaces, ReplacedBy, MergeRequest                  string
	Paths                                                                    []string
	CreatedAt                                                                time.Time
}

type decisionSearchFacts struct {
	knownFeature, noMatch                 string
	pathMissing, ambiguous, linkedSeveral bool
}

func decisionCard(m decisionSource, featureTitle, matchedBy string, matchedWords, matchedIn []string) domain.ContextDecision {
	if matchedWords == nil {
		matchedWords = []string{}
	}
	if matchedIn == nil {
		matchedIn = []string{}
	}
	body, bt := cutRunes(m.Body, 1000)
	reason, rt := cutRunes(m.Reason, 600)
	title, tt := cutRunes(m.Title, 256)
	if title == "" {
		fallback := m.Reason
		if fallback == "" {
			fallback = m.Body
		}
		title, tt = cutRunes(strings.SplitN(strings.TrimSpace(fallback), "\n", 2)[0], 120)
	}
	featureTitle, ft := cutRunes(featureTitle, 128)
	return domain.ContextDecision{ID: m.ID, FeatureID: m.FeatureID, FeatureTitle: featureTitle, IntegrationID: m.IntegrationID,
		Title: title, Body: body, Reason: reason, RecordedStatus: m.Status, Commit: m.Commit,
		Rejected: m.Rejected, ForcedBy: m.ForcedBy, DecidedBy: m.DecidedBy, Replaces: m.Replaces, ReplacedBy: m.ReplacedBy, Paths: m.Paths, MergeRequest: m.MergeRequest,
		RecordedBy: m.Actor, CreatedAt: m.CreatedAt, MatchedBy: matchedBy, MatchedWords: matchedWords, MatchedIn: matchedIn, TextTruncated: bt || rt || tt || ft}
}

type decisionSearchData struct {
	sources                        []decisionSource
	allSources                     map[string]decisionSource
	features                       map[string]struct{ Title, Status, Problem, Goal string }
	knownFeature, referenceFeature string
	ambiguous, linkedSeveral       bool
	otherDecisions                 int
	historyCommits                 map[string]map[string]bool
}

func (s *Service) collectDecisions(ctx context.Context, q domain.ContextSearchRequest) (decisionSearchData, error) {
	sources := []decisionSource{}
	allSources := map[string]decisionSource{}
	features := map[string]struct{ Title, Status, Problem, Goal string }{}
	knownFeature, referenceFeature, ambiguous, linkedSeveral, otherDecisions := "", "", false, false, 0
	var historyCommits map[string]map[string]bool
	err := s.view(ctx, func(st *domain.State) error {
		if err := requireProductRead(ctx, st, q.ProductID); err != nil {
			return err
		}
		if f := feature(st, q.FeatureID); f != nil && f.ProductID == q.ProductID {
			knownFeature = f.ID
		}
		if q.Commit != "" || q.MergeRequest != "" {
			resolved, ambiguousSHA, several, candidates := historyFeatureForDecision(ctx, st, q)
			historyCommits = candidates
			referenceFeature = resolved
			ambiguous = ambiguousSHA
			linkedSeveral = several
			if q.FeatureID == "" {
				knownFeature = resolved
			}
		}
		byID := make(map[string]*domain.Memory, len(st.Memories))
		for i := range st.Memories {
			byID[st.Memories[i].ID] = &st.Memories[i]
		}
		for _, m := range st.Memories {
			if m.Kind != "decision" || m.ProductID != q.ProductID {
				continue
			}
			source := decisionSource{ID: m.ID, FeatureID: m.FeatureID, IntegrationID: m.IntegrationID, Title: m.Title, Body: m.Body, Reason: m.Reason, Status: m.Status, Commit: m.Commit, Actor: m.Actor, CreatedAt: m.CreatedAt, Rejected: slices.Clone(m.Rejected), ForcedBy: m.ForcedBy, DecidedBy: m.DecidedBy, Paths: slices.Clone(m.Paths), MergeRequest: m.MergeRequest}
			if prior := byID[m.Replaces]; prior != nil && prior.ProductID == q.ProductID {
				source.Replaces = m.Replaces
			}
			if next := byID[m.ReplacedBy]; next != nil && next.ProductID == q.ProductID {
				source.ReplacedBy = m.ReplacedBy
			}
			allSources[source.ID] = source
			if q.FeatureID != "" && m.FeatureID != q.FeatureID {
				continue
			}
			if m.FeatureID == knownFeature {
				otherDecisions++
			}
			sources = append(sources, source)
		}
		for _, f := range st.Features {
			if f.ProductID == q.ProductID {
				features[f.ID] = struct{ Title, Status, Problem, Goal string }{f.Title, f.Status, f.Problem, f.Goal}
			}
		}
		return nil
	})
	if err != nil {
		return decisionSearchData{}, err
	}
	return decisionSearchData{sources, allSources, features, knownFeature, referenceFeature, ambiguous, linkedSeveral, otherDecisions, historyCommits}, nil
}

func rejectedText(options []domain.RejectedOption) string {
	parts := make([]string, 0, len(options)*2)
	for _, option := range options {
		parts = append(parts, option.Option, option.Reason)
	}
	return strings.Join(parts, " ")
}

func matchDecisions(q domain.ContextSearchRequest, data decisionSearchData, words []searchwords.Word) ([]matchedDecision, []bool, bool) {
	sources, features := data.sources, data.features
	knownFeature, referenceFeature, ambiguous := data.knownFeature, data.referenceFeature, data.ambiguous
	matched := []matchedDecision{}
	found := make([]bool, len(words))
	if q.Commit != "" {
		matches := map[string]map[string]bool{}
		for sha, ids := range data.historyCommits {
			matches[sha] = map[string]bool{}
			for id := range ids {
				matches[sha][id] = true
			}
		}
		for _, m := range sources {
			if sameCommit(q.Commit, m.Commit) {
				sha := strings.ToLower(m.Commit)
				if matches[sha] == nil {
					matches[sha] = map[string]bool{}
				}
				matches[sha][m.FeatureID] = true
			}
		}
		different, _ := commitLinkState(matches)
		ambiguous = ambiguous || different
	}
	for _, m := range sources {
		fields := []struct{ name, text string }{
			{"title", m.Title}, {"reason", m.Reason}, {"rejected", rejectedText(m.Rejected)},
			{"forced_by", m.ForcedBy}, {"paths", strings.Join(m.Paths, " ")}, {"body", m.Body},
		}
		matchedIn := []string{}
		matchedWords := []string{}
		strong, all, title := make([]bool, len(words)), make([]bool, len(words)), make([]bool, len(words))
		for fieldIndex, field := range fields {
			hits := searchwords.Match(words, field.text)
			any := false
			for i, hit := range hits {
				if !hit {
					continue
				}
				any, all[i] = true, true
				if fieldIndex < 4 {
					strong[i] = true
				}
				if fieldIndex == 0 {
					title[i] = true
				}
			}
			if any {
				matchedIn = append(matchedIn, field.name)
			}
		}
		strongCount, titleCount := 0, 0
		for i := range words {
			if all[i] {
				matchedWords = append(matchedWords, words[i].Text)
				found[i] = true
			}
			if strong[i] {
				strongCount++
			}
			if title[i] {
				titleCount++
			}
		}
		step, exact := 0, false
		for _, p := range m.Paths {
			if yes, ex := decisionPathMatch(q.Path, p); q.Path != "" && yes {
				step, exact = 5, exact || ex
			}
		}
		if step == 0 && q.Commit != "" && !ambiguous && sameCommit(q.Commit, m.Commit) {
			step = 4
		}
		if step == 0 && q.MergeRequest != "" && sameDecisionMR(q.MergeRequest, m.MergeRequest) {
			step = 3
		}
		if step == 0 && knownFeature != "" && !ambiguous && m.FeatureID == knownFeature && (q.Query == "" && q.Commit == "" && q.MergeRequest == "" || referenceFeature == knownFeature) {
			step = 2
		}
		if step == 0 && len(matchedWords) > 0 {
			step = 1
		}
		if step == 0 {
			continue
		}
		matchedBy := map[int]string{1: "words", 2: "feature", 3: "merge_request", 4: "commit", 5: "path"}[step]
		matched = append(matched, matchedDecision{card: decisionCard(m, features[m.FeatureID].Title, matchedBy, matchedWords, matchedIn), step: step, exact: exact, count: len(matchedWords), strongCount: strongCount, titleCount: titleCount})
	}
	return matched, found, ambiguous
}

func orderDecisions(matched []matchedDecision, allSources map[string]decisionSource, features map[string]struct{ Title, Status, Problem, Goal string }) []matchedDecision {
	sort.Slice(matched, func(i, j int) bool {
		a, b := matched[i], matched[j]
		if a.step != b.step {
			return a.step > b.step
		}
		if (a.card.RecordedStatus == "replaced") != (b.card.RecordedStatus == "replaced") {
			return a.card.RecordedStatus != "replaced"
		}
		if a.exact != b.exact {
			return a.exact
		}
		if a.strongCount != b.strongCount {
			return a.strongCount > b.strongCount
		}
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
	direct := map[string]matchedDecision{}
	for _, m := range matched {
		direct[m.card.ID] = m
	}
	ordered := make([]matchedDecision, 0, len(matched))
	added := map[string]bool{}
	for _, m := range matched {
		if m.card.RecordedStatus == "replaced" {
			current := allSources[m.card.ID]
			for n := 0; n < len(allSources) && current.ReplacedBy != ""; n++ {
				next, ok := allSources[current.ReplacedBy]
				if !ok {
					current = decisionSource{}
					break
				}
				current = next
			}
			if current.ID != "" && current.ID != m.card.ID && current.ReplacedBy == "" && !added[current.ID] {
				if candidate, ok := direct[current.ID]; ok {
					ordered = append(ordered, candidate)
				} else {
					ordered = append(ordered, matchedDecision{card: decisionCard(current, features[current.FeatureID].Title, "replaces", nil, nil)})
				}
				added[current.ID] = true
			}
		}
		if !added[m.card.ID] {
			ordered = append(ordered, m)
			added[m.card.ID] = true
		}
	}
	return ordered
}

func (s *Service) searchDecisions(ctx context.Context, q domain.ContextSearchRequest, out *domain.ContextSearchResult) (decisionSearchFacts, error) {
	facts := decisionSearchFacts{}
	out.Decisions = []domain.ContextDecision{}
	out.Features = []domain.ContextFeature{}
	words := searchwords.Parse(q.Query)
	data, err := s.collectDecisions(ctx, q)
	if err != nil {
		return facts, err
	}
	allSources, features := data.allSources, data.features
	knownFeature, linkedSeveral, otherDecisions := data.knownFeature, data.linkedSeveral, data.otherDecisions
	matched, found, ambiguous := matchDecisions(q, data, words)
	seen := map[string]bool{}
	addFeature := func(id string) {
		if seen[id] || len(out.Features) == 5 {
			return
		}
		f, ok := features[id]
		if !ok {
			return
		}
		seen[id] = true
		title, tt := cutRunes(f.Title, 600)
		status, stt := cutRunes(f.Status, 600)
		problem, pt := cutRunes(f.Problem, 600)
		goal, gt := cutRunes(f.Goal, 600)
		out.Features = append(out.Features, domain.ContextFeature{ID: id, Title: title, Status: status, Problem: problem, Goal: goal, TextTruncated: tt || stt || pt || gt})
	}
	if knownFeature != "" {
		addFeature(knownFeature)
	}
	if len(matched) == 0 {
		facts.noMatch = noDecisionNote
		if q.Path != "" {
			facts.noMatch = "No decision names this path; ask again with the commit from git blame." + askDecisionReason
		} else if knownFeature != "" {
			facts.noMatch = "No decision is recorded for this Feature; its goal and problem are in features." + askDecisionReason
			if q.FeatureID != "" && q.Query != "" && otherDecisions > 0 {
				facts.noMatch = fmt.Sprintf("No decision matched this query; this Feature has %d other decisions. Ask again without query; its goal and problem are in features.", otherDecisions)
			}
		}
		facts.knownFeature, facts.ambiguous, facts.linkedSeveral = knownFeature, ambiguous, linkedSeveral
		setDecisionNote(out, facts)
		return facts, nil
	}
	ordered := orderDecisions(matched, allSources, features)
	out.DecisionsTotal = len(ordered)
	for i, ok := range found {
		if !ok {
			out.DecisionsMissingWords = append(out.DecisionsMissingWords, words[i].Text)
		}
	}
	for _, m := range ordered[:min(len(ordered), q.Limit, 10)] {
		out.Decisions = append(out.Decisions, m.card)
		addFeature(m.card.FeatureID)
	}
	out.DecisionsTruncated = len(ordered) > len(out.Decisions)
	facts.knownFeature, facts.ambiguous, facts.linkedSeveral = knownFeature, ambiguous, linkedSeveral
	if q.Path != "" {
		named := false
		for _, m := range matched {
			if m.step == 5 {
				named = true
				break
			}
		}
		facts.pathMissing = !named
	}
	setDecisionNote(out, facts)
	return facts, nil
}

func setDecisionNote(out *domain.ContextSearchResult, facts decisionSearchFacts) {
	if out.DecisionsTotal == 0 {
		out.DecisionsNote = facts.noMatch
	} else {
		notes := []string{}
		if len(out.DecisionsMissingWords) > 0 {
			notes = append(notes, "Missing words: "+strings.Join(out.DecisionsMissingWords, ", ")+". These decisions may be about something else.")
		}
		if out.DecisionsTruncated {
			notes = append(notes, fmt.Sprintf("Showing %d of %d matching decisions; use narrower words or feature_id.", len(out.Decisions), out.DecisionsTotal))
		}
		for _, d := range out.Decisions {
			if d.TextTruncated {
				notes = append(notes, "Some text is cut; read the full text with get_context_excerpt and the decision id.")
				break
			}
		}
		wordOnly, strongShown := len(out.Decisions) > 0, false
		for _, d := range out.Decisions {
			wordOnly = wordOnly && d.MatchedBy == "words"
			for _, field := range d.MatchedIn {
				if field == "title" || field == "reason" || field == "rejected" || field == "forced_by" {
					strongShown = true
				}
			}
		}
		if wordOnly && !strongShown {
			notes = append(notes, "The words appear only in the text or paths of these decisions; they may be about something else.")
		}
		if len(notes) == 0 {
			out.DecisionsNote = "Recorded decisions matched this question."
		} else {
			out.DecisionsNote = strings.Join(notes, " ")
		}
	}
	if facts.pathMissing {
		out.DecisionsNote += " No decision names this path; ask again with the commit from git blame." + askDecisionReason
	}
	if facts.ambiguous {
		out.DecisionsNote += " Several Features match this short SHA; give the full SHA."
	}
	if facts.linkedSeveral {
		out.DecisionsNote += " This commit is linked to several Features; ask with feature_id."
	}
}
