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
	if in.ProductID == "" || in.Limit < 0 || in.Limit > 100 || utf8.RuneCountInString(in.Query) > 256 || len(in.Cursor) > 4096 || !slices.Contains([]string{"", "open", "merged", "closed"}, in.State) || !validLinkFilter(in.Link, in.FeatureID) {
		return out, invalid("invalid merge request list scope or bounds")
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
	err = s.view(ctx, func(st *domain.State) error {
		if err := requireProductRead(ctx, st, in.ProductID); err != nil {
			return err
		}
		names := historyRepositoryNames(st, in.ProductID)
		out.Sync = historySyncStates(st, in.ProductID, in.RepositoryID, mergeRequestHistory, names)
		linker := newHistoryLinker(st, in.ProductID)
		q := strings.ToLower(in.Query)
		for i := range st.MergeRequestObservations {
			r := &st.MergeRequestObservations[i]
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
			link := linker.mergeRequest(r)
			if !linkMatches(link, in.Link, in.FeatureID) {
				continue
			}
			out.Items = append(out.Items, mergeRequestItem(r, name, link))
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

func mergeRequestItem(r *domain.MergeRequestObservation, name string, link domain.HistoryLinkResult) domain.MergeRequestItem {
	return domain.MergeRequestItem{ID: r.ID, RepositoryID: r.RepositoryID, Repository: name, Number: r.IID, URL: r.URL, Title: r.Title, State: r.State, Draft: r.Draft, Author: r.Author, MergedBy: r.MergedBy, SourceBranch: r.SourceBranch, TargetBranch: r.TargetBranch, HeadSHA: r.HeadSHA, MergeSHA: r.MergeSHA, CreatedAt: r.ProviderCreatedAt, UpdatedAt: r.ProviderUpdatedAt, MergedAt: optionalTime(r.ProviderMergedAt), CommitCount: len(r.Commits), FeatureRefs: slices.Clone(r.FeatureRefs), HistoryLinkResult: link}
}

func commitItem(r *domain.BaseCommit, name string, mr *domain.MergeRequestObservation, link domain.HistoryLinkResult) domain.CommitItem {
	item := domain.CommitItem{ID: r.ID, RepositoryID: r.RepositoryID, Repository: name, Branch: r.Branch, SHA: r.SHA, Message: r.Message, Author: r.Author, URL: r.URL, CommittedAt: r.CommittedAt, LandedAt: r.CommittedAt, FeatureRefs: slices.Clone(r.FeatureRefs), HistoryLinkResult: link}
	if mr != nil {
		item.MergeRequestNumber, item.MergeRequestURL = mr.IID, mr.URL
		if !mr.ProviderMergedAt.IsZero() {
			item.LandedAt = mr.ProviderMergedAt
		}
	}
	return item
}

func validLinkFilter(link, featureID string) bool {
	return link == "" || link == "linked" || link == "unlinked" && featureID == ""
}

func linkMatches(link domain.HistoryLinkResult, filter, featureID string) bool {
	return (featureID == "" || link.FeatureID == featureID) && (filter == "" || (filter == "linked") == (link.FeatureID != ""))
}

type commitCursor struct {
	Filters  domain.ListCommitsRequest
	LandedAt time.Time
	ID       string
}

// ListCommits reads the recorded commits of the base branches. A commit that
// came with a merge request names it.
func (s *Service) ListCommits(ctx context.Context, in domain.ListCommitsRequest) (domain.CommitPage, error) {
	out := domain.CommitPage{Items: []domain.CommitItem{}, Sync: []domain.RepositorySyncState{}}
	in.Query = strings.TrimSpace(in.Query)
	if in.ProductID == "" || in.Limit < 0 || in.Limit > 100 || utf8.RuneCountInString(in.Query) > 256 || len(in.Cursor) > 4096 || !slices.Contains([]string{"", "with", "without"}, in.MergeRequest) || !validLinkFilter(in.Link, in.FeatureID) {
		return out, invalid("invalid commit list scope or bounds")
	}
	if err := authorize(ctx, "read", in.ProductID); err != nil {
		return out, err
	}
	from, to, err := historyPeriod(in.LandedFrom, in.LandedTo)
	if err != nil {
		return out, err
	}
	filters := in
	filters.Limit, filters.Cursor = 0, ""
	var after commitCursor
	if in.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(in.Cursor)
		if err != nil || json.Unmarshal(raw, &after) != nil || after.Filters != filters || after.ID == "" {
			return out, invalid("invalid commit cursor")
		}
	}
	if in.Limit == 0 {
		in.Limit = 25
	}
	err = s.view(ctx, func(st *domain.State) error {
		if err := requireProductRead(ctx, st, in.ProductID); err != nil {
			return err
		}
		names := historyRepositoryNames(st, in.ProductID)
		out.Sync = historySyncStates(st, in.ProductID, in.RepositoryID, baseCommitHistory, names)
		mergeRequests := mergeRequestsByCommit(st, in.ProductID)
		linker := newHistoryLinker(st, in.ProductID)
		q := strings.ToLower(in.Query)
		for i := range st.BaseCommits {
			r := &st.BaseCommits[i]
			if r.ProductID != in.ProductID || in.RepositoryID != "" && r.RepositoryID != in.RepositoryID || in.Author != "" && !strings.EqualFold(r.Author, in.Author) {
				continue
			}
			mr := mergeRequests[baseCommitKey(r.RegisteredRepositoryID, r.Branch, r.SHA)]
			item := commitItem(r, names[r.RepositoryID], mr, domain.HistoryLinkResult{})
			if in.MergeRequest == "with" && mr == nil || in.MergeRequest == "without" && mr != nil ||
				!from.IsZero() && item.LandedAt.Before(from) || !to.IsZero() && !item.LandedAt.Before(to) ||
				q != "" && !strings.Contains(strings.ToLower(r.Message), q) && !strings.HasPrefix(r.SHA, q) ||
				in.Cursor != "" && !mergeRequestBefore(item.LandedAt, item.ID, after.LandedAt, after.ID) {
				continue
			}
			item.HistoryLinkResult = linker.commit(r.RepositoryID, r.SHA, r.Message, r.FeatureRefs, mr)
			if !linkMatches(item.HistoryLinkResult, in.Link, in.FeatureID) {
				continue
			}
			out.Items = append(out.Items, item)
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	sort.Slice(out.Items, func(i, j int) bool {
		a, b := out.Items[i], out.Items[j]
		return mergeRequestBefore(b.LandedAt, b.ID, a.LandedAt, a.ID)
	})
	if len(out.Items) > in.Limit {
		out.Items = out.Items[:in.Limit]
		last := out.Items[in.Limit-1]
		raw, _ := json.Marshal(commitCursor{filters, last.LandedAt, last.ID})
		out.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
	}
	return out, nil
}

func baseCommitKey(registeredID, branch, sha string) string {
	return registeredID + "\x00" + branch + "\x00" + sha
}

// mergeRequestsByCommit finds, by baseCommitKey, the merge request that brought a
// commit to a branch: its own commits, the squash and the merge commit.
func mergeRequestsByCommit(st *domain.State, productID string) map[string]*domain.MergeRequestObservation {
	out := map[string]*domain.MergeRequestObservation{}
	for i := range st.MergeRequestObservations {
		mr := &st.MergeRequestObservations[i]
		if mr.ProductID != productID || mr.IntegrationID != "" || mr.State != "merged" {
			continue
		}
		shas := []string{mr.MergeSHA, mr.SquashSHA, mr.HeadSHA}
		for _, commit := range mr.Commits {
			shas = append(shas, commit.SHA)
		}
		for _, sha := range shas {
			key := baseCommitKey(mr.RegisteredRepositoryID, mr.TargetBranch, sha)
			// A commit may be in several merge requests: the first merged brought it.
			if old := out[key]; sha != "" && (old == nil || mr.ProviderMergedAt.Before(old.ProviderMergedAt)) {
				out[key] = mr
			}
		}
	}
	return out
}

func historyPeriod(from, to string) (start, end time.Time, err error) {
	if from != "" {
		start, err = domain.ParseTimeOrDate(from)
	}
	if to != "" && err == nil {
		end, err = domain.ParseTimeOrDate(to)
	}
	if err != nil {
		err = invalid("a period must be given as dates or RFC 3339 times")
	}
	return start, end, err
}

func historyRepositoryNames(st *domain.State, productID string) map[string]string {
	names := map[string]string{}
	for _, b := range st.RepositoryBindings {
		if b.ProductID == productID {
			names[b.RepositoryID] = b.FullName
		}
	}
	return names
}

func historySyncStates(st *domain.State, productID, repositoryID, kind string, names map[string]string) []domain.RepositorySyncState {
	out := []domain.RepositorySyncState{}
	for _, v := range st.RepositoryHistorySyncs {
		if v.ProductID == productID && v.Kind == kind && (repositoryID == "" || v.RepositoryID == repositoryID) {
			out = append(out, domain.RepositorySyncState{RepositoryID: v.RepositoryID, Repository: names[v.RepositoryID], Since: v.Since, Cursor: v.Cursor, BackfillDone: v.BackfillDone, LastSuccessAt: optionalTime(v.LastSuccessAt), LastError: v.LastError, LastErrorAt: optionalTime(v.LastErrorAt)})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RepositoryID < out[j].RepositoryID })
	return out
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
