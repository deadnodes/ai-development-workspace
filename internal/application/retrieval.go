package application

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/searchwords"
	"strings"
	"unicode"
	"unicode/utf8"
)

type contextRetrievalReader interface {
	SearchContext(context.Context, domain.ContextSearchRequest) (domain.ContextSearchResult, error)
	ContextExcerpt(context.Context, domain.ContextExcerptRequest) (domain.ContextExcerpt, error)
	GraphNeighbors(context.Context, domain.GraphNeighborsRequest) (domain.GraphNeighborsResult, error)
}

const ContextRetrievalMaxBytes = 64 << 10

var searchCommit = regexp.MustCompile(`(?i)^[0-9a-f]{7,40}$`)

func retrievalBudget(v any) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	if len(b) > ContextRetrievalMaxBytes {
		return invalid("context result exceeds byte budget; use a smaller limit or text window")
	}
	return nil
}
func (s *Service) retrievalReader(ctx context.Context, product string) (contextRetrievalReader, error) {
	if !stateID(product) {
		return nil, invalid("exact product_id required")
	}
	if e := authorize(ctx, "read", product); e != nil {
		return nil, e
	}
	r, ok := s.store.(contextRetrievalReader)
	if !ok {
		return nil, invalid("context retrieval requires the indexed store reader")
	}
	return r, nil
}
func (s *Service) SearchContext(ctx context.Context, q domain.ContextSearchRequest) (domain.ContextSearchResult, error) {
	var out domain.ContextSearchResult
	r, e := s.retrievalReader(ctx, q.ProductID)
	if e != nil {
		return out, e
	}
	if !utf8.ValidString(q.Query) {
		return out, invalid("query must contain 1..256 UTF-8 characters")
	}
	q.Query = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, q.Query))
	if utf8.RuneCountInString(q.Query) > 256 {
		return out, invalid("query must contain 1..256 UTF-8 characters")
	}
	if (q.FeatureID != "" || q.Path != "" || q.Commit != "" || q.MergeRequest != "") && len(searchwords.Parse(q.Query)) == 0 {
		q.Query = ""
	}
	refs := 0
	if q.Path != "" {
		refs++
		clean, ok := cleanDecisionPath(q.Path)
		if !ok {
			return out, invalid("path: repository path must be nonempty, at most 512 characters, without '..', controls or backslashes")
		}
		q.Path = clean
	}
	if q.Commit != "" {
		refs++
		if !searchCommit.MatchString(q.Commit) {
			return out, invalid("commit must be 7..40 hex characters")
		}
	}
	if q.MergeRequest != "" {
		refs++
		if len(q.MergeRequest) > 512 || !validDecisionMR(q.MergeRequest) {
			return out, invalid("invalid merge_request")
		}
	}
	if refs > 1 {
		return out, invalid("at most one of path, commit and merge_request")
	}
	if q.Query == "" && q.FeatureID == "" && refs == 0 {
		return out, invalid("query must contain 1..256 UTF-8 characters")
	}
	if q.FeatureID != "" && !stateID(q.FeatureID) {
		return out, invalid("invalid feature_id")
	}
	if q.Limit == 0 {
		q.Limit = 10
	}
	if q.Limit < 1 || q.Limit > 20 {
		return out, invalid("search limit must be 1..20")
	}
	if q.Query != "" {
		out, e = r.SearchContext(ctx, q)
	} else {
		out = domain.ContextSearchResult{Items: []domain.ContextCard{}, Guidance: "Read decisions and feature context before changing a solution."}
	}
	if errors.Is(e, domain.ErrReadScopeNotFound) {
		return domain.ContextSearchResult{}, missing("product", q.ProductID)
	}
	if e != nil {
		return out, e
	}
	if len(out.Items) > q.Limit {
		return domain.ContextSearchResult{}, invalid("search reader exceeded item budget")
	}
	for _, c := range out.Items {
		if c.ProductID != q.ProductID || (q.FeatureID != "" && c.FeatureID != q.FeatureID && c.ID != q.FeatureID) {
			return domain.ContextSearchResult{}, invalid("search reader returned a different scope")
		}
	}
	if e = retrievalBudget(out); e != nil {
		return domain.ContextSearchResult{}, e
	}
	facts, decisionErr := s.searchDecisions(ctx, q, &out)
	if decisionErr != nil {
		return domain.ContextSearchResult{}, decisionErr
	}
	for retrievalBudget(out) != nil && len(out.Decisions) > 1 {
		out.Decisions = out.Decisions[:len(out.Decisions)-1]
		out.DecisionsTruncated = true
		setDecisionNote(&out, facts)
	}
	if out.DecisionsTruncated {
		allowed := map[string]bool{}
		if facts.knownFeature != "" {
			allowed[facts.knownFeature] = true
		}
		for _, d := range out.Decisions {
			allowed[d.FeatureID] = true
		}
		kept := out.Features[:0]
		for _, f := range out.Features {
			if allowed[f.ID] {
				kept = append(kept, f)
			}
		}
		out.Features = kept
	}
	for retrievalBudget(out) != nil && len(out.Items) > 0 {
		out.Items = out.Items[:len(out.Items)-1]
		out.HasMore = true
	}
	for _, limit := range []int{200, 100} {
		if retrievalBudget(out) == nil {
			break
		}
		for i := range out.Features {
			f := &out.Features[i]
			var cut bool
			f.Title, cut = cutRunes(f.Title, limit)
			f.TextTruncated = f.TextTruncated || cut
			f.Status, cut = cutRunes(f.Status, limit)
			f.TextTruncated = f.TextTruncated || cut
			f.Problem, cut = cutRunes(f.Problem, limit)
			f.TextTruncated = f.TextTruncated || cut
			f.Goal, cut = cutRunes(f.Goal, limit)
			f.TextTruncated = f.TextTruncated || cut
		}
	}
	if retrievalBudget(out) != nil {
		return domain.ContextSearchResult{}, invalid("context result exceeds byte budget; use a smaller limit or text window")
	}
	if q.Query == "" {
		return out, nil
	}
	history, e := s.ListMergeRequests(ctx, domain.ListMergeRequestsRequest{ProductID: q.ProductID, FeatureID: q.FeatureID, Query: q.Query, Limit: 5})
	if e != nil {
		return domain.ContextSearchResult{}, e
	}
	out.MergeRequestsTruncated = history.NextCursor != ""
	for _, item := range history.Items {
		out.MergeRequests = append(out.MergeRequests, item)
		if retrievalBudget(out) != nil {
			out.MergeRequests, out.MergeRequestsTruncated = out.MergeRequests[:len(out.MergeRequests)-1], true
			break
		}
	}
	if q.IncludeCode {
		code, err := s.SearchCode(ctx, domain.CodeSearchRequest{ProductID: q.ProductID, Query: q.Query, Limit: 5})
		if err != nil {
			out.CodeWarning = "Code search could not finish; authored results are unaffected. Try search_code with a narrower repository or kind."
			if retrievalBudget(out) != nil {
				out.CodeWarning = "Code search unavailable."
			}
			return out, nil
		}
		out.CodeTruncated = true
		for _, card := range code.Items {
			out.CodeItems = append(out.CodeItems, card)
			if retrievalBudget(out) != nil {
				out.CodeItems = out.CodeItems[:len(out.CodeItems)-1]
				break
			}
		}
		out.CodeTruncated = code.Truncated || len(out.CodeItems) != len(code.Items)
		if retrievalBudget(out) != nil {
			out.CodeItems, out.CodeTruncated = nil, false
		}
	}
	return out, nil
}
func (s *Service) ContextExcerpt(ctx context.Context, q domain.ContextExcerptRequest) (domain.ContextExcerpt, error) {
	var out domain.ContextExcerpt
	r, e := s.retrievalReader(ctx, q.ProductID)
	if e != nil {
		return out, e
	}
	if !stateID(q.ID) {
		return out, invalid("exact source id required")
	}
	if q.MaxChars == 0 {
		q.MaxChars = 2000
	}
	if q.MaxChars < 1 || q.MaxChars > 8000 || q.Offset < 0 || q.Offset > 10000000 {
		return out, invalid("excerpt offset must be 0..10000000 and max_chars 1..8000")
	}
	out, e = r.ContextExcerpt(ctx, q)
	if e != nil {
		return out, e
	}
	if out.ID == "" {
		return out, missing("context source", q.ID)
	}
	if out.ProductID != q.ProductID || out.ID != q.ID || utf8.RuneCountInString(out.Text) > q.MaxChars {
		return domain.ContextExcerpt{}, invalid("excerpt reader exceeded scope or window")
	}
	if e = retrievalBudget(out); e != nil {
		return domain.ContextExcerpt{}, e
	}
	return out, nil
}
func (s *Service) GraphNeighbors(ctx context.Context, q domain.GraphNeighborsRequest) (domain.GraphNeighborsResult, error) {
	var out domain.GraphNeighborsResult
	r, e := s.retrievalReader(ctx, q.ProductID)
	if e != nil {
		return out, e
	}
	if !stateID(q.ID) {
		return out, invalid("exact source id required")
	}
	if q.Depth == 0 {
		q.Depth = 1
	}
	if q.Limit == 0 {
		q.Limit = 15
	}
	if q.Depth < 1 || q.Depth > 2 || q.Limit < 1 || q.Limit > 30 {
		return out, invalid("graph depth must be 1..2 and limit 1..30")
	}
	out, e = r.GraphNeighbors(ctx, q)
	if e != nil {
		return out, e
	}
	if out.Seed.ID == "" {
		return out, missing("graph source", q.ID)
	}
	if out.Seed.ProductID != q.ProductID || out.Seed.ID != q.ID || len(out.Nodes) > q.Limit || len(out.Edges) > q.Limit {
		return domain.GraphNeighborsResult{}, invalid("graph reader exceeded scope or node/edge budget")
	}
	ids := map[string]bool{q.ID: true}
	for _, c := range out.Nodes {
		if c.ProductID != q.ProductID || ids[c.ID] {
			return domain.GraphNeighborsResult{}, invalid("graph reader returned foreign or duplicate node")
		}
		ids[c.ID] = true
	}
	for _, edge := range out.Edges {
		if !ids[edge.Source] || !ids[edge.Target] {
			return domain.GraphNeighborsResult{}, invalid("graph reader returned an unrequested endpoint")
		}
	}
	if e = retrievalBudget(out); e != nil {
		return domain.GraphNeighborsResult{}, e
	}
	return out, nil
}
