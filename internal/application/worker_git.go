package application

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"releasecontrol/internal/delivery"
	"slices"
	"strconv"
	"strings"
	"time"

	"releasecontrol/internal/domain"
)

const mergeRequestDescriptionMaxBytes = 8 << 10
const mergeRequestDescriptionMarker = "\n… [truncated]"

func boundedMergeRequestDescription(text string) string {
	if len(text) <= mergeRequestDescriptionMaxBytes {
		return text
	}
	limit := mergeRequestDescriptionMaxBytes - len(mergeRequestDescriptionMarker)
	cut := 0
	for i := range text {
		if i > limit {
			break
		}
		cut = i
	}
	return text[:cut] + mergeRequestDescriptionMarker
}

func (s *Service) observeGit(ctx context.Context, op domain.ExternalOperation, token string) error {
	st, e := s.State(ctx)
	if e != nil {
		return e
	}
	in := integration(&st, op.IntegrationID)
	if in == nil {
		return s.finish(ctx, op, token, "FAILED", "integration missing", nil)
	}
	automatic := op.RequestedBy == autoGitActor
	// Repositories of a switched-off host are left out; the others are read.
	var off error
	onHost := func(repositoryID string) bool {
		binding := repositoryBinding(&st, repositoryID)
		if binding == nil {
			return true
		}
		conn := connection(&st, binding.ConnectionID)
		if conn == nil {
			return true
		}
		err := s.hostOff(&st, conn.Config, in.ProductID)
		if err != nil {
			off = err
		}
		return err == nil
	}
	work := *in
	work.PullRequests = slices.DeleteFunc(slices.Clone(in.PullRequests), func(p domain.PullRequest) bool { return !onHost(p.RepositoryID) })
	work.Branches = slices.DeleteFunc(slices.Clone(in.Branches), func(b domain.Branch) bool { return !onHost(b.RepositoryID) })
	if off != nil && len(work.PullRequests) == 0 && len(work.Branches) == 0 {
		return s.finish(ctx, op, token, "CANCELLED", off.Error(), nil)
	}
	if automatic && !s.autoGitEligible(&st, *in) {
		return s.finish(ctx, op, token, "SUCCEEDED", "Automatic Git scope is no longer active", nil)
	}
	in = &work
	if automatic {
		open := []domain.PullRequest{}
		for _, p := range in.PullRequests {
			if strings.EqualFold(p.Status, "open") || strings.EqualFold(p.Status, "draft") {
				open = append(open, p)
			}
		}
		in.PullRequests = open
	}
	branches := append([]domain.Branch{}, in.Branches...)
	seen := map[string]bool{}
	for _, b := range branches {
		seen[b.RepositoryID+"/"+b.Name] = true
	}
	for _, r := range st.IntegrationRevisions {
		key := r.RepositoryID + "/" + r.Branch
		if !automatic && r.IntegrationID == in.ID && !seen[key] && onHost(r.RepositoryID) {
			branches = append(branches, domain.Branch{RepositoryID: r.RepositoryID, Name: r.Branch})
			seen[key] = true
		}
	}
	if off != nil && len(branches) == 0 && len(in.PullRequests) == 0 {
		return s.finish(ctx, op, token, "CANCELLED", off.Error(), nil)
	}
	if len(branches) == 0 && len(in.PullRequests) == 0 {
		return s.finish(ctx, op, token, "BLOCKED", "link a branch, pull request, or capture an integration revision first", nil)
	}
	for _, b := range branches {
		binding := repositoryBinding(&st, b.RepositoryID)
		if binding == nil || binding.ProductID != in.ProductID {
			continue
		}
		conn, err := scopedConnection(&st, binding.ConnectionID, in.ProductID)
		if err != nil {
			return s.finish(ctx, op, token, "BLOCKED", err.Error(), nil)
		}
		host, err := s.gitHost(conn.Config)
		if err != nil {
			return s.finish(ctx, op, token, "BLOCKED", err.Error(), nil)
		}
		found, err := host.DiscoverBranchPullRequests(ctx, conn.Config, repositoryLocator(&st, *binding), b.Name)
		if err != nil {
			return s.refreshFailed(ctx, op, token, "branch PR discovery failed: ", err)
		}
		for _, p := range found {
			if automatic {
				closedKnown := false
				for _, old := range integration(&st, in.ID).PullRequests {
					if old.RepositoryID == b.RepositoryID && old.ID == strconv.Itoa(p.Number) && (strings.EqualFold(old.Status, "merged") || strings.EqualFold(old.Status, "closed")) {
						closedKnown = true
					}
				}
				if closedKnown {
					continue
				}
			}
			known := false
			for _, old := range in.PullRequests {
				if old.RepositoryID == b.RepositoryID && old.ID == strconv.Itoa(p.Number) {
					known = true
				}
			}
			if !known {
				in.PullRequests = append(in.PullRequests, domain.PullRequest{RepositoryID: b.RepositoryID, ID: strconv.Itoa(p.Number), URL: p.URL, Status: strings.ToLower(p.State)})
			}
		}
	}
	prs := []GraphPullRequest{}
	mergeRequestRows := []domain.MergeRequestObservation{}
	statusRows := []domain.CommitStatusObservation{}
	// A pull request head is usually a branch head too: read each commit once.
	statusRead := map[string]bool{}
	readStatus := func(conn *domain.GitHubConnection, binding *domain.RepositoryBinding, host delivery.GitHost, sha string) error {
		observer, ok := host.(delivery.CommitStatusObserver)
		key := binding.RepositoryID + "/" + sha
		if !ok || statusRead[key] {
			return nil
		}
		statusRead[key] = true
		summary, err := observer.CommitStatus(ctx, conn.Config, repositoryLocator(&st, *binding), sha)
		if errors.Is(err, delivery.ErrStatusUnavailable) {
			return nil
		}
		if err != nil {
			return err
		}
		statusRows = append(statusRows, commitStatusSnapshot(st, *in, *binding, conn, summary, time.Now().UTC()))
		return nil
	}
	if len(in.PullRequests) > 0 {
		for _, pr := range in.PullRequests {
			binding := repositoryBinding(&st, pr.RepositoryID)
			if binding == nil || binding.ProductID != in.ProductID {
				return s.finish(ctx, op, token, "BLOCKED", "pull request repository has no imported provider binding", nil)
			}
			conn, err := scopedConnection(&st, binding.ConnectionID, in.ProductID)
			if err != nil {
				return s.finish(ctx, op, token, "BLOCKED", err.Error(), nil)
			}
			number, err := strconv.Atoi(pr.ID)
			if err != nil || number <= 0 {
				return s.finish(ctx, op, token, "BLOCKED", "linked pull request requires a positive numeric ID", nil)
			}
			provider, err := s.gitHost(conn.Config)
			if err != nil {
				return s.finish(ctx, op, token, "BLOCKED", err.Error(), nil)
			}
			v, err := provider.ObservePullRequest(ctx, conn.Config, repositoryLocator(&st, *binding), number)
			if err != nil {
				return s.refreshFailed(ctx, op, token, "pull request "+pr.ID+" observation failed: ", err)
			}
			if v.Number != number || v.Head == "" || v.Base == "" || v.HeadSHA == "" {
				return s.finish(ctx, op, token, "FAILED", "incomplete or mismatched pull request observation", nil)
			}
			prs = append(prs, GraphPullRequest{ID: pr.ID, URL: pr.URL, RepositoryID: pr.RepositoryID, Title: v.Title, Status: v.State, SourceBranch: v.Head, TargetBranch: v.Base, HeadSHA: v.HeadSHA, MergeSHA: v.MergeSHA, CreatedAt: gitTime(v.CreatedAt), MergedAt: gitTime(v.MergedAt), ObservedAt: gitTime(time.Now().UTC()), Evidence: "provider"})
			mergeRequestRows = append(mergeRequestRows, mergeRequestSnapshot(st, *in, *binding, conn, v, time.Now().UTC()))
			if err := readStatus(conn, binding, provider, v.HeadSHA); err != nil {
				return s.refreshFailed(ctx, op, token, "merge request status observation failed: ", err)
			}
		}
	}
	observations := []domain.GitObservation{}
	deletedBranches := 0
	for _, b := range branches {
		binding := repositoryBinding(&st, b.RepositoryID)
		if binding == nil || binding.ProductID != in.ProductID {
			return s.finish(ctx, op, token, "BLOCKED", "branch repository has no imported provider binding", nil)
		}
		conn, e := scopedConnection(&st, binding.ConnectionID, in.ProductID)
		if e != nil {
			return s.finish(ctx, op, token, "BLOCKED", e.Error(), nil)
		}
		var head, main string
		provider, e := s.gitHost(conn.Config)
		if e != nil {
			return s.finish(ctx, op, token, "BLOCKED", e.Error(), nil)
		}
		v, err := provider.ObserveBranch(ctx, conn.Config, repositoryLocator(&st, *binding), b.Name)
		if err != nil {
			if b.Name != configuredBase(*binding) && errors.Is(err, delivery.ErrNotFound) {
				deletedBranches++
				continue
			}
			closed := false
			for _, p := range prs {
				if p.RepositoryID == b.RepositoryID && p.SourceBranch == b.Name && (p.Status == "MERGED" || p.Status == "CLOSED") {
					closed = true
				}
			}
			if closed {
				continue
			}
			return s.refreshFailed(ctx, op, token, "branch observation failed: ", err)
		}
		head = v.SHA
		if b.Name == configuredBase(*binding) {
			main = head
		} else {
			base, err := provider.ObserveBranch(ctx, conn.Config, repositoryLocator(&st, *binding), configuredBase(*binding))
			if err != nil {
				return s.refreshFailed(ctx, op, token, "base observation failed: ", err)
			}
			main = base.SHA
		}
		if head == "" && b.Name != configuredBase(*binding) {
			deletedBranches++
			continue
		}
		if head == "" || main == "" {
			return s.finish(ctx, op, token, "BLOCKED", "source or default branch missing", nil)
		}
		comparison, e := provider.Compare(ctx, conn.Config, repositoryLocator(&st, *binding), main, head)
		if e != nil {
			return s.refreshFailed(ctx, op, token, "compare failed: ", e)
		}
		now := time.Now().UTC()
		observations = append(observations, domain.GitObservation{Commits: comparison.Commits, Meta: domain.Meta{ID: id(), ProductID: in.ProductID, FeatureID: in.FeatureID, Actor: "worker", CreatedAt: now, UpdatedAt: now}, IntegrationID: in.ID, RepositoryID: b.RepositoryID, Branch: b.Name, HeadCommit: head, MainCommit: main, Ahead: comparison.Ahead, Behind: comparison.Behind, BehindTruncated: comparison.BehindTruncated, Status: comparison.Status, ObservedAt: now})
		if err := readStatus(conn, binding, provider, head); err != nil {
			return s.refreshFailed(ctx, op, token, "branch status observation failed: ", err)
		}
	}
	e = s.updateWorkerScoped(ctx, domain.StateMutationScope{MutableCollections: []string{"integrations", "merge_request_observations", "commit_status_observations"}, AppendCollections: []string{"integration_revisions", "memories", "git_observations"}}, func(st *domain.State) error {
		current := operationByID(st, op.ID)
		if current == nil || current.LeaseOwner != token {
			return invalid("operation lease lost")
		}
		for _, observation := range observations {
			exists := false
			for _, r := range st.IntegrationRevisions {
				if r.IntegrationID == op.IntegrationID && r.RepositoryID == observation.RepositoryID && r.HeadCommit == observation.HeadCommit && r.Branch == observation.Branch {
					exists = true
				}
			}
			if !exists {
				rm := observation.Meta
				rm.ID = id()
				commits := []string{}
				for _, commit := range observation.Commits {
					commits = append(commits, commit.SHA)
				}
				if len(commits) == 0 {
					commits = []string{observation.HeadCommit}
				}
				st.IntegrationRevisions = append(st.IntegrationRevisions, domain.IntegrationRevision{Meta: rm, IntegrationID: op.IntegrationID, RepositoryID: observation.RepositoryID, Branch: observation.Branch, BaseCommit: observation.MainCommit, HeadCommit: observation.HeadCommit, Commits: commits})
			}
		}
		if len(prs) > 0 {
			now := time.Now().UTC()
			body, err := json.Marshal(prs)
			if err != nil {
				return err
			}
			st.Memories = append(st.Memories, domain.Memory{Meta: domain.Meta{ID: id(), ProductID: in.ProductID, FeatureID: in.FeatureID, Actor: "worker", CreatedAt: now, UpdatedAt: now}, IntegrationID: in.ID, Kind: "progress", Title: "GitHub pull requests synchronized", Body: string(body), Session: op.ID})
			live := integration(st, in.ID)
			if live == nil {
				return invalid("integration removed during observation")
			}
			if live.Status != "released" {
				for _, p := range prs {
					known := false
					for _, old := range live.PullRequests {
						if old.RepositoryID == p.RepositoryID && old.ID == p.ID {
							known = true
						}
					}
					if !known {
						live.PullRequests = append(live.PullRequests, domain.PullRequest{RepositoryID: p.RepositoryID, ID: p.ID, URL: p.URL, Status: strings.ToLower(p.Status)})
					}
				}

				for n := range live.PullRequests {
					for _, p := range prs {
						if live.PullRequests[n].RepositoryID == p.RepositoryID && live.PullRequests[n].ID == p.ID && live.PullRequests[n].URL == p.URL {
							live.PullRequests[n].Status = strings.ToLower(p.Status)
						}
					}
				}
			}
		}
		st.GitObservations = append(st.GitObservations, observations...)
		for _, row := range mergeRequestRows {
			found := -1
			for n := range st.MergeRequestObservations {
				old := st.MergeRequestObservations[n]
				if old.IntegrationID == row.IntegrationID && old.RegisteredRepositoryID == row.RegisteredRepositoryID && old.ProviderBaseURL == row.ProviderBaseURL && old.IID == row.IID && (found < 0 || !old.ObservedAt.Before(st.MergeRequestObservations[found].ObservedAt)) {
					found = n
				}
			}
			if found < 0 || st.MergeRequestObservations[found].ContentHash != row.ContentHash {
				st.MergeRequestObservations = append(st.MergeRequestObservations, row)
			} else if row.LastSeenAt.After(st.MergeRequestObservations[found].LastSeenAt) {
				st.MergeRequestObservations[found].LastSeenAt = row.LastSeenAt
			}
		}
		for _, row := range statusRows {
			found := -1
			for n := range st.CommitStatusObservations {
				old := st.CommitStatusObservations[n]
				if old.IntegrationID == row.IntegrationID && old.RegisteredRepositoryID == row.RegisteredRepositoryID && old.ProviderBaseURL == row.ProviderBaseURL && old.SHA == row.SHA && (found < 0 || !old.ObservedAt.Before(st.CommitStatusObservations[found].ObservedAt)) {
					found = n
				}
			}
			if found < 0 || st.CommitStatusObservations[found].ContentHash != row.ContentHash {
				st.CommitStatusObservations = append(st.CommitStatusObservations, row)
			} else if row.LastSeenAt.After(st.CommitStatusObservations[found].LastSeenAt) {
				st.CommitStatusObservations[found].LastSeenAt = row.LastSeenAt
			}
		}
		return nil
	})
	if e != nil {
		return e
	}
	detail := fmt.Sprintf("Observed %d branches and %d pull requests without modifying source history", len(observations), len(prs))
	if deletedBranches > 0 {
		detail += fmt.Sprintf("; skipped %d deleted branch(es)", deletedBranches)
	}
	return s.finish(ctx, op, token, "SUCCEEDED", detail, map[string]string{"branches": strconv.Itoa(len(observations)), "pull_requests": strconv.Itoa(len(prs)), "deleted_branches": strconv.Itoa(deletedBranches)})
}

// refreshFailed ends a refresh. At a rate limit it waits as long as the host
// asked instead, and the waiting operation keeps new ones from being queued.
func (s *Service) refreshFailed(ctx context.Context, op domain.ExternalOperation, token, what string, err error) error {
	var limited *delivery.RateLimitError
	if !errors.As(err, &limited) || time.Since(op.CreatedAt) > 45*time.Minute {
		return s.finish(ctx, op, token, "FAILED", what+err.Error(), nil)
	}
	return s.updateWorkerScoped(ctx, domain.StateMutationScope{MutableCollections: []string{"operations"}}, func(st *domain.State) error {
		current := operationByID(st, op.ID)
		if current == nil || current.LeaseOwner != token {
			return invalid("operation lease lost")
		}
		now := time.Now().UTC()
		current.Detail = what + "rate limit, waiting " + limited.RetryAfter.Round(time.Second).String()
		current.UpdatedAt, current.NextAttemptAt = now, now.Add(limited.RetryAfter)
		current.LeaseOwner, current.LeaseUntil = "", time.Time{}
		return nil
	})
}

func snapshotHash(v any) string {
	b, _ := json.Marshal(v)
	h := sha256.Sum256(b)
	return fmt.Sprintf("%x", h[:])
}
func mergeRequestSnapshot(st domain.State, in domain.Integration, b domain.RepositoryBinding, c *domain.GitHubConnection, v delivery.PullRequestObservation, now time.Time) domain.MergeRequestObservation {
	meta := domain.Meta{ID: id(), ProductID: in.ProductID, FeatureID: in.FeatureID, Actor: "worker", CreatedAt: now, UpdatedAt: now}
	return mergeRequestRow(meta, in.ID, historyRepositoryID(&st, b.RepositoryID), b, c, v, now)
}

func mergeRequestRow(meta domain.Meta, integrationID, registryID string, b domain.RepositoryBinding, c *domain.GitHubConnection, v delivery.PullRequestObservation, now time.Time) domain.MergeRequestObservation {
	mergeSHA := v.MergeSHA
	if !strings.EqualFold(v.State, "merged") {
		mergeSHA = ""
	}
	row := domain.MergeRequestObservation{Meta: meta, IntegrationID: integrationID, RepositoryID: b.RepositoryID, RegisteredRepositoryID: registryID, ConnectionRef: c.ID, ProviderBaseURL: c.Config.APIURL, IID: v.Number, URL: v.URL, Title: v.Title, State: v.State, Draft: v.Draft, SourceBranch: v.Head, TargetBranch: v.Base, HeadSHA: v.HeadSHA, MergeSHA: mergeSHA, Author: v.Author, MergedBy: v.MergedBy, ProviderCreatedAt: v.CreatedAt, ProviderUpdatedAt: v.UpdatedAt, ProviderMergedAt: v.MergedAt, ApprovalState: v.ApprovalState, ApprovalsCount: v.ApprovalsCount, Approvers: append([]string(nil), v.Approvers...), ObservedAt: now, LastSeenAt: now}
	row.ContentHash = snapshotHash(struct {
		IID                                           int
		URL, Title, State                             string
		Draft                                         bool
		Source, Target, Head, Merge, Author, MergedBy string
		Created, Updated, Merged                      time.Time
		Approval                                      string
		Count                                         int
		Approvers                                     []string
	}{row.IID, row.URL, row.Title, row.State, row.Draft, row.SourceBranch, row.TargetBranch, row.HeadSHA, row.MergeSHA, row.Author, row.MergedBy, row.ProviderCreatedAt, row.ProviderUpdatedAt, row.ProviderMergedAt, row.ApprovalState, row.ApprovalsCount, row.Approvers})
	return row
}
func commitStatusSnapshot(st domain.State, in domain.Integration, b domain.RepositoryBinding, c *domain.GitHubConnection, v delivery.CommitStatusSummary, now time.Time) domain.CommitStatusObservation {
	registryID := historyRepositoryID(&st, b.RepositoryID)
	return domain.CommitStatusObservation{Meta: domain.Meta{ID: id(), ProductID: in.ProductID, FeatureID: in.FeatureID, Actor: "worker", CreatedAt: now, UpdatedAt: now}, IntegrationID: in.ID, RepositoryID: b.RepositoryID, RegisteredRepositoryID: registryID, ConnectionRef: c.ID, ProviderBaseURL: c.Config.APIURL, CommitStatusSummary: v, ContentHash: snapshotHash(v), ObservedAt: now, LastSeenAt: now}
}

func gitTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func isDeletedBranchObservation(detail string) bool {
	detail = strings.ToLower(detail)
	return strings.Contains(detail, "branch observation failed:") &&
		(strings.Contains(detail, "http 404") || strings.Contains(detail, "not found"))
}
