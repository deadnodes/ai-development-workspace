package application

import (
	"context"
	"slices"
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
		if productByID(*st, productID) == nil {
			return missing("product", productID)
		}
		if err := requireProductRead(ctx, st, productID); err != nil {
			return err
		}
		for index, item := range items {
			result := domain.FillFeatureResult{}
			if item.DecodeError != "" {
				result.Error = item.DecodeError
				results[index] = result
				continue
			}
			keys, err := domain.NormalizeJiraKeys(item.JiraKeys)
			if err != nil {
				result.Error = "jira_keys must contain at least one valid issue key"
				results[index] = result
				continue
			}
			var jiraIssues []domain.JiraIssue
			if len(item.JiraIssues) > 0 {
				keys, jiraIssues, err = mergeJiraIssues(item.JiraIssues, keys, nil, nowUTC())
			}
			if err != nil || len(keys) == 0 {
				result.Error = "jira_keys must contain at least one valid issue key"
				if err != nil {
					result.Error = strings.TrimPrefix(err.Error(), ErrValidation.Error()+": ")
				}
				results[index] = result
				continue
			}
			candidates := map[string]*domain.Feature{}
			for i := range st.Features {
				if hasAnyKey(st.Features[i].JiraKeys, keys) {
					candidates[st.Features[i].ID] = &st.Features[i]
				}
			}
			for i := range st.Integrations {
				if hasAnyKey(st.Integrations[i].JiraKeys, keys) {
					if parent := feature(st, st.Integrations[i].FeatureID); parent != nil {
						candidates[parent.ID] = parent
					}
				}
			}
			orderedCandidates := make([]*domain.Feature, 0, len(candidates))
			for _, candidate := range candidates {
				orderedCandidates = append(orderedCandidates, candidate)
			}
			slices.SortFunc(orderedCandidates, func(a, b *domain.Feature) int { return strings.Compare(a.ID, b.ID) })
			var existing *domain.Feature
			hiddenCandidate := false
			for _, candidate := range orderedCandidates {
				if requireProductRead(ctx, st, candidate.ProductID) == nil && authorize(ctx, "read", candidate.ProductID) == nil {
					existing = candidate
					break
				}
				hiddenCandidate = true
			}
			if existing != nil {
				result.ID, result.ProductID, result.Title, result.Status = existing.ID, existing.ProductID, existing.Title, existing.Status
				results[index] = result
				continue
			}
			if hiddenCandidate {
				result.ExistsElsewhere = true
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
			f := domain.Feature{Meta: meta, Revision: 1, Title: strings.TrimSpace(item.Title), Problem: item.Problem, Goal: strings.TrimSpace(item.Goal), Context: item.Context, Requirements: slices.Clone(item.Requirements), JiraKeys: keys, JiraIssues: jiraIssues, Status: item.Status, CompletedAt: completedAt, FilledFrom: &domain.FeatureFillProvenance{JiraKeys: slices.Clone(keys), Actor: actor, At: meta.CreatedAt, MergeRequests: []domain.FeatureMergeRequestRef{}}}
			st.Features = append(st.Features, f)
			linker := newHistoryLinker(st)
			linked := linkedMergeRequestsForFeatureWithLinker(st, linker, f.ID)
			if item.Status == "completed" {
				if err := completedMergeRequestRequirements(linked); err != nil {
					st.Features = st.Features[:len(st.Features)-1]
					result.Error = strings.TrimPrefix(err.Error(), ErrValidation.Error()+": ")
					results[index] = result
					continue
				}
			}
			usual := map[string]domain.UsualProductRef{}
			for _, mr := range linked {
				ref := domain.FeatureMergeRequestRef{Repository: mr.Repository, Number: mr.Number}
				if len(f.FilledFrom.MergeRequests) < 50 {
					f.FilledFrom.MergeRequests = append(f.FilledFrom.MergeRequests, ref)
				}
				if p := linker.usualProduct(mr.RegisteredRepositoryID); p != "" && p != productID && requireProductRead(ctx, st, p) == nil && authorize(ctx, "read", p) == nil {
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
	return linkedMergeRequestsForFeatureWithLinker(st, newHistoryLinker(st), featureID)
}

func linkedMergeRequestsForFeatureWithLinker(st *domain.State, linker *historyLinker, featureID string) []domain.MergeRequestItem {
	rows := []domain.MergeRequestItem{}
	seen := map[string]bool{}
	f := feature(st, featureID)
	if f == nil {
		return rows
	}
	names := historyRepositoryNames(st, f.ProductID)
	attachments := historyRepositoryAttachments(st, f.ProductID)
	attachmentNames := make(map[string]string, len(attachments))
	for _, repository := range attachments {
		attachmentNames[historyRepositoryID(st, repository.ID)] = names[repository.ID]
	}
	for i := range st.MergeRequestObservations {
		mr := &st.MergeRequestObservations[i]
		if mr.ProductID != "" || mr.IntegrationID != "" || linker.mergeRequest(mr).FeatureID != featureID || seen[mr.ID] {
			continue
		}
		seen[mr.ID] = true
		repo := attachmentNames[mr.RegisteredRepositoryID]
		rows = append(rows, domain.MergeRequestItem{RegisteredRepositoryID: mr.RegisteredRepositoryID, Repository: repo, Number: mr.IID, Title: mr.Title, State: mr.State, UpdatedAt: mr.ProviderUpdatedAt, URL: mr.URL})
	}
	return rows
}

func (s *Service) ReviewFeature(ctx context.Context, featureID, actor string, reviewed bool) (domain.Feature, error) {
	var out domain.Feature
	err := s.store.Update(ctx, func(st *domain.State) error {
		f := feature(st, featureID)
		if f == nil {
			return missing("feature", featureID)
		}
		if err := authorizeScopedMutation(ctx, st, "write", f.ProductID); err != nil {
			return err
		}
		if reviewed {
			if err := requirePersonsWord(ctx); err != nil {
				return err
			}
		}
		if reviewed && f.FilledFrom == nil {
			return invalid("feature was not filled from unlinked work")
		}
		if !reviewed && (f.Status == "ready_for_execution" || featureHasUnfinishedExecution(st, f.ID)) {
			return invalid("cannot mark a Feature not reviewed when it is ready for execution or has an unfinished execution")
		}
		if reviewed && f.ReviewedAt != nil || !reviewed && f.FilledFrom != nil && f.ReviewedAt == nil {
			out = *f
			return nil
		}
		now := nowUTC()
		actor = attributedActor(ctx, actor)
		if reviewed {
			f.ReviewedAt = &now
			f.ReviewedBy = actor
		} else if f.FilledFrom != nil {
			f.ReviewedAt = nil
			f.ReviewedBy = ""
		} else {
			f.ReviewedAt = nil
			f.ReviewedBy = ""
			f.FilledFrom = &domain.FeatureFillProvenance{JiraKeys: slices.Clone(f.JiraKeys), MergeRequests: []domain.FeatureMergeRequestRef{}, Actor: actor, At: now, Marked: true}
			for _, mr := range linkedMergeRequestsForFeature(st, f.ID) {
				if len(f.FilledFrom.MergeRequests) == 50 {
					break
				}
				f.FilledFrom.MergeRequests = append(f.FilledFrom.MergeRequests, domain.FeatureMergeRequestRef{Repository: mr.Repository, Number: mr.Number})
			}
		}
		f.UpdatedAt = now
		st.Events = append(st.Events, domain.Event{ID: id(), Action: "review_feature", Actor: actor, At: now, EntityID: f.ID, ProductID: f.ProductID, FeatureID: f.ID, Data: domain.Command{Action: "review_feature", Actor: actor, FeatureID: f.ID, Data: map[string]any{"reviewed": reviewed}}})
		out = *f
		return nil
	})
	return out, err
}

func featureHasUnfinishedExecution(st *domain.State, featureID string) bool {
	for _, child := range st.Integrations {
		if child.FeatureID != featureID {
			continue
		}
		if execution := executionFor(st, child.ID); execution != nil && execution.State != "completed" && execution.State != "cancelled" && execution.State != "unassigned" && execution.State != "" {
			return true
		}
	}
	return false
}
