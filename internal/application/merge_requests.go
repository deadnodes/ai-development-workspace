package application

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"releasecontrol/internal/domain"
)

type mergeRequestCursor struct {
	Filters   domain.ListMergeRequestsRequest
	UpdatedAt time.Time
	ID        string
}

// ListMergeRequests reads what SyncRepositoryHistoryOnce recorded.
func (s *Service) ListMergeRequests(ctx context.Context, in domain.ListMergeRequestsRequest) (domain.MergeRequestPage, error) {
	out := domain.MergeRequestPage{Items: []domain.MergeRequestItem{}, Sync: []domain.RepositorySyncState{}}
	in.Query = strings.TrimSpace(in.Query)
	if in.ProductID == "" || in.Limit < 0 || in.Limit > 100 || utf8.RuneCountInString(in.Query) > 256 || len(in.Cursor) > 4096 || !slices.Contains([]string{"", "open", "merged", "closed"}, in.State) {
		return out, invalid("invalid merge request list scope or bounds")
	}
	if err := authorize(ctx, "read", in.ProductID); err != nil {
		return out, err
	}
	var from, to time.Time
	for value, target := range map[*string]*time.Time{&in.UpdatedFrom: &from, &in.UpdatedTo: &to} {
		if *value == "" {
			continue
		}
		at, err := domain.ParseTimeOrDate(*value)
		if err != nil {
			return out, invalid("updated_from and updated_to must be a date or an RFC 3339 time")
		}
		*target = at
	}
	filters := in
	filters.Limit, filters.Cursor = 0, ""
	var after mergeRequestCursor
	if in.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(in.Cursor)
		if err != nil || json.Unmarshal(raw, &after) != nil || after.Filters != filters || after.ID == "" {
			return out, invalid("invalid merge request cursor")
		}
	}
	if in.Limit == 0 {
		in.Limit = 25
	}
	err := s.view(ctx, func(st *domain.State) error {
		if err := requireProductRead(ctx, st, in.ProductID); err != nil {
			return err
		}
		names := map[string]string{}
		for _, b := range st.RepositoryBindings {
			if b.ProductID == in.ProductID {
				names[b.RepositoryID] = b.FullName
			}
		}
		for _, v := range st.RepositoryHistorySyncs {
			if v.ProductID == in.ProductID && v.Kind == mergeRequestHistory && (in.RepositoryID == "" || v.RepositoryID == in.RepositoryID) {
				out.Sync = append(out.Sync, domain.RepositorySyncState{RepositoryID: v.RepositoryID, Repository: names[v.RepositoryID], Since: v.Since, Cursor: v.Cursor, BackfillDone: v.BackfillDone, LastSuccessAt: optionalTime(v.LastSuccessAt), LastError: v.LastError, LastErrorAt: optionalTime(v.LastErrorAt)})
			}
		}
		sort.Slice(out.Sync, func(i, j int) bool { return out.Sync[i].RepositoryID < out.Sync[j].RepositoryID })
		q := strings.ToLower(in.Query)
		for _, r := range st.MergeRequestObservations {
			if r.ProductID != in.ProductID || r.IntegrationID != "" ||
				in.RepositoryID != "" && r.RepositoryID != in.RepositoryID ||
				in.State != "" && r.State != in.State ||
				in.Author != "" && !strings.EqualFold(r.Author, in.Author) ||
				!from.IsZero() && r.ProviderUpdatedAt.Before(from) ||
				!to.IsZero() && !r.ProviderUpdatedAt.Before(to) {
				continue
			}
			name := names[r.RepositoryID]
			if q != "" && !strings.Contains(strings.ToLower(r.Title), q) && !strings.Contains(strings.ToLower(r.SourceBranch), q) && strings.ToLower(name)+"!"+strconv.Itoa(r.IID) != q {
				continue
			}
			if in.Cursor != "" && !mergeRequestBefore(r.ProviderUpdatedAt, r.ID, after.UpdatedAt, after.ID) {
				continue
			}
			out.Items = append(out.Items, domain.MergeRequestItem{ID: r.ID, RepositoryID: r.RepositoryID, Repository: name, Number: r.IID, URL: r.URL, Title: r.Title, State: r.State, Draft: r.Draft, Author: r.Author, MergedBy: r.MergedBy, SourceBranch: r.SourceBranch, TargetBranch: r.TargetBranch, HeadSHA: r.HeadSHA, MergeSHA: r.MergeSHA, CreatedAt: r.ProviderCreatedAt, UpdatedAt: r.ProviderUpdatedAt, MergedAt: optionalTime(r.ProviderMergedAt), CommitCount: len(r.Commits), FeatureRefs: slices.Clone(r.FeatureRefs)})
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	sort.Slice(out.Items, func(i, j int) bool {
		a, b := out.Items[i], out.Items[j]
		return mergeRequestBefore(b.UpdatedAt, b.ID, a.UpdatedAt, a.ID)
	})
	if len(out.Items) > in.Limit {
		out.Items = out.Items[:in.Limit]
		last := out.Items[in.Limit-1]
		raw, _ := json.Marshal(mergeRequestCursor{filters, last.UpdatedAt, last.ID})
		out.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
	}
	return out, nil
}

func mergeRequestBefore(at time.Time, id string, otherAt time.Time, otherID string) bool {
	if at.Equal(otherAt) {
		return id < otherID
	}
	return at.Before(otherAt)
}

func optionalTime(at time.Time) *time.Time {
	if at.IsZero() {
		return nil
	}
	return &at
}
