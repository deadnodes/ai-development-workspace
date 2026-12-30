package application

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"releasecontrol/internal/domain"
)

var wholeIssueKey = regexp.MustCompile(`(?i)(?:^|[^A-Z0-9])([A-Z][A-Z0-9_]*-[0-9]+)`)

type unlinkedWorkCursor struct {
	Filters   domain.ListUnlinkedWorkRequest
	Key       string
	UpdatedAt time.Time
}

func (s *Service) ListUnlinkedWork(ctx context.Context, in domain.ListUnlinkedWorkRequest) (domain.UnlinkedWorkPage, error) {
	out := domain.UnlinkedWorkPage{Items: []domain.UnlinkedWorkGroup{}}
	if in.ProductID == "" || in.Limit < 0 || in.Limit > 100 || len(in.Cursor) > 4096 || len(in.KeyPrefixes) > 100 {
		return out, invalid("invalid unlinked work scope or bounds")
	}
	if err := authorize(ctx, "read", in.ProductID); err != nil {
		return out, err
	}
	from, to, err := historyPeriod(in.UpdatedFrom, in.UpdatedTo)
	if err != nil {
		return out, err
	}
	filters := in
	filters.Limit, filters.Cursor = 0, ""
	after := ""
	if in.Cursor != "" {
		raw, e := base64.RawURLEncoding.DecodeString(in.Cursor)
		var c unlinkedWorkCursor
		if e != nil || json.Unmarshal(raw, &c) != nil || !reflect.DeepEqual(c.Filters, filters) {
			return out, invalid("invalid unlinked work cursor")
		}
		after = c.Key
	}
	if in.Limit == 0 {
		in.Limit = 25
	}
	err = s.view(ctx, func(st *domain.State) error {
		if err := requireProductRead(ctx, st, in.ProductID); err != nil {
			return err
		}
		linker := newHistoryLinker(st)
		known := map[string]bool{}
		prefixes := map[string]bool{}
		for _, p := range in.KeyPrefixes {
			p = strings.ToUpper(strings.TrimSpace(p))
			if p != "" {
				prefixes[p] = true
			}
		}
		allow := func(prefix string) bool { return len(prefixes) == 0 || prefixes[prefix] }
		attachments := historyRepositoryAttachments(st, in.ProductID)
		featureProducts := map[string]string{}
		featureRefs := map[string]domain.UnlinkedFeatureRef{}
		for _, f := range st.Features {
			featureProducts[f.ID] = f.ProductID
		}
		existingByKey, mentionedByKey := map[string][]domain.UnlinkedFeatureRef{}, map[string][]domain.UnlinkedFeatureRef{}
		readable := map[string]bool{}
		for i := range st.Products {
			p := &st.Products[i]
			readable[p.ID] = productVisibleTo(ctx, p) && authorize(ctx, "read", p.ID) == nil
		}
		integrationKeys := map[string]map[string]bool{}
		for _, in := range st.Integrations {
			if integrationKeys[in.FeatureID] == nil {
				integrationKeys[in.FeatureID] = map[string]bool{}
			}
			for _, key := range in.JiraKeys {
				integrationKeys[in.FeatureID][strings.ToUpper(key)] = true
			}
		}
		for _, f := range st.Features {
			if !readable[f.ProductID] {
				continue
			}
			ref := domain.UnlinkedFeatureRef{ID: f.ID, ProductID: f.ProductID, Title: f.Title, Status: f.Status}
			featureRefs[f.ID] = ref
			keys := map[string]bool{}
			for _, key := range f.JiraKeys {
				key = strings.ToUpper(key)
				keys[key] = true
			}
			for key := range integrationKeys[f.ID] {
				keys[key] = true
			}
			for key := range keys {
				prefix, _, _ := strings.Cut(key, "-")
				known[prefix] = true
				existingByKey[key] = append(existingByKey[key], ref)
			}
			text := strings.Join([]string{f.Title, f.Problem, f.Goal, f.Context, strings.Join(f.Requirements, " ")}, " ")
			mentioned := map[string]bool{}
			for _, key := range issueKeysInText(text) {
				key = strings.ToUpper(key)
				mentioned[key] = true
			}
			for key := range mentioned {
				mentionedByKey[key] = append(mentionedByKey[key], ref)
			}
		}
		names := historyRepositoryNames(st, in.ProductID)
		visibleRepositories := map[string]bool{}
		attached := map[string]map[string]bool{}
		for _, repo := range st.Repositories {
			if repo.DetachedAt == nil {
				registered := repo.RegisteredRepositoryID
				if registered == "" {
					registered = repo.ID
				}
				if attached[registered] == nil {
					attached[registered] = map[string]bool{}
				}
				attached[registered][repo.ProductID] = true
			}
		}
		defaults := map[string]string{}
		for _, repo := range st.RegisteredRepositories {
			defaults[repo.ID] = repo.DefaultProductID
		}
		for registered, products := range attached {
			usual := defaults[registered]
			if !products[usual] {
				usual = ""
				if len(products) == 1 {
					for p := range products {
						usual = p
					}
				}
			}
			visibleRepositories[registered] = usual == in.ProductID || usual == "" && products[in.ProductID]
		}
		groups := map[string]*domain.UnlinkedWorkGroup{}
		for i := range st.MergeRequestObservations {
			r := &st.MergeRequestObservations[i]
			if r.ProductID != "" || r.IntegrationID != "" || !from.IsZero() && r.ProviderUpdatedAt.Before(from) || !to.IsZero() && !r.ProviderUpdatedAt.Before(to) {
				continue
			}
			attachment := attachments[r.RegisteredRepositoryID]
			if attachment == nil {
				continue
			}
			link := indexedVisibleHistoryLink(linker.mergeRequest(r), in.ProductID, featureProducts, readable)
			if link.FeatureID != "" || link.LinkedElsewhere || !visibleRepositories[r.RegisteredRepositoryID] {
				continue
			}
			places := [][]string{{r.Title}, {r.SourceBranch}}
			messages := []string{}
			for _, commit := range r.Commits {
				messages = append(messages, commit.Message)
			}
			places = append(places, messages)
			var keys []string
			for _, place := range places {
				found := map[string]bool{}
				for _, text := range place {
					for _, rawKey := range issueKeysInText(text) {
						key := strings.ToUpper(rawKey)
						prefix, _, _ := strings.Cut(key, "-")
						lower := rawKey != strings.ToUpper(rawKey)
						if allow(prefix) && (!lower || known[prefix] || prefixes[prefix]) {
							found[key] = true
						}
					}
				}
				if len(found) > 0 {
					for k := range found {
						keys = append(keys, k)
					}
					slices.Sort(keys)
					break
				}
			}
			if len(keys) == 0 {
				keys = []string{""}
			}
			item := domain.UnlinkedMergeRequest{ID: r.ID, Repository: names[attachment.ID], Number: r.IID, Title: r.Title, State: r.State, CreatedAt: r.ProviderCreatedAt, UpdatedAt: r.ProviderUpdatedAt, MergedAt: optionalTime(r.ProviderMergedAt), CommitCount: len(r.Commits), URL: r.URL}
			for _, key := range keys {
				g := groups[key]
				if g == nil {
					g = &domain.UnlinkedWorkGroup{Key: key, MergeRequests: []domain.UnlinkedMergeRequest{}}
					groups[key] = g
				}
				if key != "" {
					prefix, _, _ := strings.Cut(key, "-")
					g.KnownPrefix = known[prefix]
				}
				g.MergeRequests = append(g.MergeRequests, item)
				for _, candidate := range link.Candidates {
					if ref, ok := featureRefs[candidate]; ok {
						g.ExistingFeatures = append(g.ExistingFeatures, ref)
					}
				}
			}
		}
		for key, g := range groups {
			if key != "" {
				g.ExistingFeatures = append(g.ExistingFeatures, existingByKey[key]...)
				g.MentionedIn = mentionedByKey[key]
			}
			unique := map[string]domain.UnlinkedFeatureRef{}
			for _, ref := range g.ExistingFeatures {
				unique[ref.ID] = ref
			}
			g.ExistingFeatures = g.ExistingFeatures[:0]
			for _, ref := range unique {
				g.ExistingFeatures = append(g.ExistingFeatures, ref)
			}
			sort.Slice(g.ExistingFeatures, func(i, j int) bool { return g.ExistingFeatures[i].ID < g.ExistingFeatures[j].ID })
			sort.Slice(g.MentionedIn, func(i, j int) bool { return g.MentionedIn[i].ID < g.MentionedIn[j].ID })
		}
		ordered := make([]domain.UnlinkedWorkGroup, 0, len(groups))
		for _, g := range groups {
			sort.Slice(g.MergeRequests, func(i, j int) bool {
				a, b := g.MergeRequests[i], g.MergeRequests[j]
				if !a.UpdatedAt.Equal(b.UpdatedAt) {
					return a.UpdatedAt.After(b.UpdatedAt)
				}
				return a.ID < b.ID
			})
			if len(g.MergeRequests) > 20 {
				g.MergeRequests = g.MergeRequests[:20]
			}
			ordered = append(ordered, *g)
		}
		sort.Slice(ordered, func(i, j int) bool {
			a, b := ordered[i], ordered[j]
			if !a.MergeRequests[0].UpdatedAt.Equal(b.MergeRequests[0].UpdatedAt) {
				return a.MergeRequests[0].UpdatedAt.After(b.MergeRequests[0].UpdatedAt)
			}
			return a.Key < b.Key
		})
		var afterTime time.Time
		if in.Cursor != "" {
			raw, _ := base64.RawURLEncoding.DecodeString(in.Cursor)
			var c unlinkedWorkCursor
			_ = json.Unmarshal(raw, &c)
			afterTime = c.UpdatedAt
		}
		for _, g := range ordered {
			at := g.MergeRequests[0].UpdatedAt
			if in.Cursor != "" && (at.After(afterTime) || at.Equal(afterTime) && g.Key <= after) {
				continue
			}
			out.Items = append(out.Items, g)
			if len(out.Items) == in.Limit {
				break
			}
		}
		if len(out.Items) == in.Limit && len(ordered) > 0 {
			last := out.Items[len(out.Items)-1]
			lastAt := last.MergeRequests[0].UpdatedAt
			more := false
			for _, g := range ordered {
				at := g.MergeRequests[0].UpdatedAt
				if at.Before(lastAt) || at.Equal(lastAt) && g.Key > last.Key {
					more = true
					break
				}
			}
			if more {
				raw, _ := json.Marshal(unlinkedWorkCursor{filters, last.Key, lastAt})
				out.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
			}
		}
		return nil
	})
	return out, err
}

func indexedVisibleHistoryLink(link domain.HistoryLinkResult, productID string, featureProducts map[string]string, readable map[string]bool) domain.HistoryLinkResult {
	if link.ProductID != "" && link.ProductID != productID && !readable[link.ProductID] {
		return domain.HistoryLinkResult{LinkedElsewhere: true}
	}
	out := link.Candidates[:0]
	for _, id := range link.Candidates {
		p := featureProducts[id]
		if p == productID || readable[p] {
			out = append(out, id)
		} else {
			link.HiddenCandidates = true
		}
	}
	link.Candidates = out
	return link
}

func issueKeysInText(text string) []string {
	keys := []string{}
	for _, match := range wholeIssueKey.FindAllStringSubmatchIndex(text, -1) {
		start, end := match[2], match[3]
		if end < len(text) && (text[end] >= 'A' && text[end] <= 'Z' || text[end] >= 'a' && text[end] <= 'z' || text[end] >= '0' && text[end] <= '9' || text[end] == '-' && end+1 < len(text) && text[end+1] >= '0' && text[end+1] <= '9') {
			continue
		}
		keys = append(keys, text[start:end])
	}
	return keys
}
