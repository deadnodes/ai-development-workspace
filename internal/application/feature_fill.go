package application

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"releasecontrol/internal/domain"
)

func (s *Service) FillFeatures(ctx context.Context, productID, actor string, items []domain.FillFeatureItem) ([]domain.FillFeatureResult, error) {
	if len(items) < 1 || len(items) > 20 {
		return nil, invalid("items must contain 1..20 Features")
	}
	if err := s.authorizeProductMutation(ctx, "write", productID); err != nil {
		return nil, err
	}
	actor = attributedActor(ctx, actor)
	results := make([]domain.FillFeatureResult, len(items))
	err := s.store.Update(ctx, func(st *domain.State) error {
		if err := requireProductRead(ctx, st, productID); err != nil {
			return err
		}
		for index, item := range items {
			result := domain.FillFeatureResult{}
			keys, err := domain.NormalizeJiraKeys(item.JiraKeys)
			if err != nil || len(keys) == 0 {
				result.Error = "jira_keys must contain at least one valid issue key"
				results[index] = result
				continue
			}
			var existing *domain.Feature
			for i := range st.Features {
				if hasAnyKey(st.Features[i].JiraKeys, keys) {
					existing = &st.Features[i]
					break
				}
			}
			if existing == nil {
				for i := range st.Integrations {
					if !hasAnyKey(st.Integrations[i].JiraKeys, keys) {
						continue
					}
					existing = feature(st, st.Integrations[i].FeatureID)
					if existing != nil {
						break
					}
				}
			}
			if existing != nil {
				if requireProductRead(ctx, st, existing.ProductID) != nil || authorize(ctx, "read", existing.ProductID) != nil {
					result.ExistsElsewhere = true
				} else {
					result.ID, result.ProductID, result.Title, result.Status = existing.ID, existing.ProductID, existing.Title, existing.Status
				}
				results[index] = result
				continue
			}
			if strings.TrimSpace(item.Title) == "" || strings.TrimSpace(item.Goal) == "" {
				result.Error = "title and goal required"
				results[index] = result
				continue
			}
			if item.Status != "active" && item.Status != "planned" && item.Status != "completed" {
				result.Error = "status must be active, planned or completed"
				results[index] = result
				continue
			}
			var completedAt *time.Time
			if item.Status == "completed" {
				at, e := domain.ParseTimeOrDate(item.CompletedAt)
				if e != nil || item.CompletedAt == "" || at.After(nowUTC()) {
					result.Error = "completed_at is required and cannot be in the future"
					results[index] = result
					continue
				}
				completedAt = &at
			} else if item.CompletedAt != "" {
				result.Error = "completed_at is only valid for completed Features"
				results[index] = result
				continue
			}
			meta := domain.Meta{ID: id(), ProductID: productID, Actor: actor, CreatedAt: nowUTC(), UpdatedAt: nowUTC()}
			f := domain.Feature{Meta: meta, Revision: 1, Title: strings.TrimSpace(item.Title), Problem: item.Problem, Goal: strings.TrimSpace(item.Goal), Context: item.Context, Requirements: slices.Clone(item.Requirements), JiraKeys: keys, Status: item.Status, CompletedAt: completedAt, NotReviewed: true, FilledFrom: &domain.FeatureFillProvenance{JiraKeys: slices.Clone(keys), Actor: actor, At: meta.CreatedAt, MergeRequests: []domain.FeatureMergeRequestRef{}}}
			st.Features = append(st.Features, f)
			linked := linkedMergeRequestsForFeature(st, f.ID)
			if item.Status == "completed" {
				open := []string{}
				merged := false
				for _, mr := range linked {
					if mr.State == "open" {
						open = append(open, mr.Repository+"!"+strconv.Itoa(mr.Number))
					}
					if mr.State == "merged" {
						merged = true
					}
				}
				if len(open) > 0 || !merged {
					st.Features = st.Features[:len(st.Features)-1]
					if len(open) > 0 {
						result.Error = "open merge requests: " + strings.Join(open, ", ")
					} else {
						result.Error = "completion requires at least one merged merge request"
					}
					results[index] = result
					continue
				}
			}
			usual := map[string]domain.UsualProductRef{}
			for _, mr := range linked {
				attachment := repositoryAttachmentForRegistered(st, productID, mr.RegisteredRepositoryID)
				if attachment == nil {
					continue
				}
				registered := historyRepositoryID(st, attachment.ID)
				ref := domain.FeatureMergeRequestRef{Repository: mr.Repository, Number: mr.Number}
				if len(f.FilledFrom.MergeRequests) < 50 {
					f.FilledFrom.MergeRequests = append(f.FilledFrom.MergeRequests, ref)
				}
				if p := usualProduct(st, registered); p != "" && p != productID && requireProductRead(ctx, st, p) == nil && authorize(ctx, "read", p) == nil {
					if product := productByID(*st, p); product != nil {
						usual[p] = domain.UsualProductRef{ID: p, Name: product.Name}
					}
				}
			}
			st.Features[len(st.Features)-1] = f
			us := make([]domain.UsualProductRef, 0, len(usual))
			for _, v := range usual {
				us = append(us, v)
			}
			slices.SortFunc(us, func(a, b domain.UsualProductRef) int { return strings.Compare(a.ID, b.ID) })
			st.Events = append(st.Events, domain.Event{ID: id(), Action: "fill_features", Actor: actor, At: meta.CreatedAt, EntityID: f.ID, ProductID: productID, FeatureID: f.ID, Data: domain.Command{Action: "fill_features", Actor: actor, ProductID: productID, FeatureID: f.ID, Data: map[string]any{"jira_keys": keys}}})
			results[index] = domain.FillFeatureResult{Created: true, ID: f.ID, ProductID: productID, Title: f.Title, Status: f.Status, LinkedMergeRequests: len(linked), UsualProducts: us}
		}
		return nil
	})
	return results, err
}

func hasAnyKey(have, want []string) bool {
	for _, a := range have {
		for _, b := range want {
			if strings.EqualFold(a, b) {
				return true
			}
		}
	}
	return false
}

func linkedMergeRequestsForFeature(st *domain.State, featureID string) []domain.MergeRequestItem {
	linker := newHistoryLinker(st)
	rows := []domain.MergeRequestItem{}
	seen := map[string]bool{}
	f := feature(st, featureID)
	if f == nil {
		return rows
	}
	names := historyRepositoryNames(st, f.ProductID)
	for i := range st.MergeRequestObservations {
		mr := &st.MergeRequestObservations[i]
		if mr.ProductID != "" || mr.IntegrationID != "" || linker.mergeRequest(mr).FeatureID != featureID || seen[mr.ID] {
			continue
		}
		seen[mr.ID] = true
		repo := ""
		for _, r := range historyRepositoryAttachments(st, f.ProductID) {
			if historyRepositoryID(st, r.ID) == mr.RegisteredRepositoryID {
				repo = names[r.ID]
				break
			}
		}
		rows = append(rows, domain.MergeRequestItem{RegisteredRepositoryID: mr.RegisteredRepositoryID, Repository: repo, Number: mr.IID, Title: mr.Title, State: mr.State, UpdatedAt: mr.ProviderUpdatedAt, URL: mr.URL})
	}
	return rows
}

func repositoryAttachmentForRegistered(st *domain.State, productID, registeredID string) *domain.Repository {
	for i := range st.Repositories {
		if st.Repositories[i].ProductID == productID && historyRepositoryID(st, st.Repositories[i].ID) == registeredID && st.Repositories[i].DetachedAt == nil {
			return &st.Repositories[i]
		}
	}
	return nil
}

func (s *Service) ReviewFeature(ctx context.Context, featureID, actor string) (domain.Feature, error) {
	var out domain.Feature
	err := s.store.Update(ctx, func(st *domain.State) error {
		f := feature(st, featureID)
		if f == nil {
			return missing("feature", featureID)
		}
		if err := authorizeScopedMutation(ctx, st, "write", f.ProductID); err != nil {
			return err
		}
		if f.FilledFrom == nil {
			return invalid("feature was not filled from unlinked work")
		}
		if f.ReviewedAt != nil {
			out = *f
			return nil
		}
		now := nowUTC()
		actor = attributedActor(ctx, actor)
		f.ReviewedAt = &now
		f.ReviewedBy = actor
		f.NotReviewed = false
		f.UpdatedAt = now
		st.Events = append(st.Events, domain.Event{ID: id(), Action: "review_feature", Actor: actor, At: now, EntityID: f.ID, ProductID: f.ProductID, FeatureID: f.ID, Data: domain.Command{Action: "review_feature", Actor: actor, FeatureID: f.ID}})
		out = *f
		return nil
	})
	return out, err
}
