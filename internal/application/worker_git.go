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
	st, eligible, e := s.gitRefreshView(ctx, op)
	if e != nil {
		return e
	}
	in := integration(&st, op.IntegrationID)
	if in == nil {
		return s.finish(ctx, op, token, "FAILED", "integration missing", nil)
	}
	automatic := op.RequestedBy == autoGitActor
	if !eligible {
		return s.finish(ctx, op, token, "SUCCEEDED", "Automatic Git scope is no longer active", nil)
	}
	work := *in
	work.PullRequests = append([]domain.PullRequest{}, in.PullRequests...)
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
		if !automatic && r.IntegrationID == in.ID && !seen[key] {
			branches = append(branches, domain.Branch{RepositoryID: r.RepositoryID, Name: r.Branch})
			seen[key] = true
		}
	}
	if len(branches) == 0 && len(in.PullRequests) == 0 {
		return s.finish(ctx, op, token, "BLOCKED", "link a branch, pull request, or capture an integration revision first", nil)
	}
	var offError error
	readCount := 0
	for _, b := range branches {
		binding := repositoryBinding(&st, b.RepositoryID)
		if binding == nil || binding.ProductID != in.ProductID {
			continue
		}
		conn, err := scopedConnection(&st, binding.ConnectionID, in.ProductID)
		if err != nil {
			if errors.Is(err, ErrPluginOff) {
				offError = err
				continue
			}
			return s.finish(ctx, op, token, "BLOCKED", err.Error(), nil)
		}
		scoped, err := s.gitHost(conn.Config)
		if err != nil {
			return s.finish(ctx, op, token, "BLOCKED", err.Error(), nil)
		}
		found, err := scoped.DiscoverBranchPullRequests(ctx, conn.Config, repositoryLocator(&st, *binding), b.Name)
		if err != nil {
			return s.finish(ctx, op, token, "FAILED", "branch PR discovery failed: "+err.Error(), nil)
		}
		readCount++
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
	noDataRows := map[string]bool{}
	statusSeen := map[string]bool{}
	observeStatus := func(provider delivery.GitHost, binding *domain.RepositoryBinding, conn *domain.GitHubConnection, sha string) error {
		observer, ok := provider.(delivery.CommitStatusObserver)
		if !ok || sha == "" {
			return nil
		}
		key := conn.ID + "/" + binding.RepositoryID + "/" + sha
		if statusSeen[key] {
			return nil
		}
		rowKey := domain.CommitStatusObservation{IntegrationID: in.ID, RegisteredRepositoryID: historyRepositoryID(&st, binding.RepositoryID), ConnectionRef: conn.ID, ProviderBaseURL: conn.Config.APIURL, CommitStatusSummary: delivery.CommitStatusSummary{SHA: sha}}
		found := latestCommitStatus(st.CommitStatusObservations, rowKey)
		if automatic && found >= 0 {
			old := st.CommitStatusObservations[found]
			if finalCommitStatus(old) || old.State == "unknown" && time.Since(old.ObservedAt) >= time.Hour {
				statusSeen[key] = true
				return nil
			}
		}
		summary, err := observer.CommitStatus(ctx, conn.Config, repositoryLocator(&st, *binding), sha)
		if errors.Is(err, delivery.ErrNoStatusData) {
			statusSeen[key] = true
			if found < 0 {
				row := commitStatusSnapshot(st, *in, *binding, conn, delivery.CommitStatusSummary{SHA: sha, State: "unknown", Pipelines: []delivery.PipelineSummary{}, Statuses: []delivery.CommitStatusItem{}}, time.Now().UTC())
				statusRows = append(statusRows, row)
				noDataRows[row.ID] = true
			}
			return nil
		}
		if err != nil {
			return err
		}
		statusSeen[key] = true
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
				if errors.Is(err, ErrPluginOff) {
					offError = err
					continue
				}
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
				return s.finish(ctx, op, token, "FAILED", fmt.Sprintf("pull request %s observation failed: %v", pr.ID, err), nil)
			}
			readCount++
			if v.Number != number || v.Head == "" || v.Base == "" || v.HeadSHA == "" {
				return s.finish(ctx, op, token, "FAILED", "incomplete or mismatched pull request observation", nil)
			}
			prs = append(prs, GraphPullRequest{ID: pr.ID, URL: pr.URL, RepositoryID: pr.RepositoryID, Title: v.Title, Status: v.State, SourceBranch: v.Head, TargetBranch: v.Base, HeadSHA: v.HeadSHA, MergeSHA: v.MergeSHA, CreatedAt: gitTime(v.CreatedAt), MergedAt: gitTime(v.MergedAt), ObservedAt: gitTime(time.Now().UTC()), Evidence: "provider"})
			mergeRequestRows = append(mergeRequestRows, mergeRequestSnapshot(st, *in, *binding, conn, v, time.Now().UTC()))
			if err := observeStatus(provider, binding, conn, v.HeadSHA); err != nil {
				return s.finish(ctx, op, token, "FAILED", "merge request status observation failed: "+err.Error(), nil)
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
			if errors.Is(e, ErrPluginOff) {
				offError = e
				continue
			}
			return s.finish(ctx, op, token, "BLOCKED", e.Error(), nil)
		}
		var head, main string
		provider, err := s.gitHost(conn.Config)
		if err != nil {
			return s.finish(ctx, op, token, "BLOCKED", err.Error(), nil)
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
			return s.finish(ctx, op, token, "FAILED", "branch observation failed: "+err.Error(), nil)
		}
		readCount++
		head = v.SHA
		if b.Name == configuredBase(*binding) {
			main = head
		} else {
			base, err := provider.ObserveBranch(ctx, conn.Config, repositoryLocator(&st, *binding), configuredBase(*binding))
			if err != nil {
				return s.finish(ctx, op, token, "FAILED", "base observation failed: "+err.Error(), nil)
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
			return s.finish(ctx, op, token, "FAILED", "compare failed: "+e.Error(), nil)
		}
		now := time.Now().UTC()
		observations = append(observations, domain.GitObservation{Commits: comparison.Commits, Meta: domain.Meta{ID: id(), ProductID: in.ProductID, FeatureID: in.FeatureID, Actor: "worker", CreatedAt: now, UpdatedAt: now}, IntegrationID: in.ID, RepositoryID: b.RepositoryID, Branch: b.Name, HeadCommit: head, MainCommit: main, Ahead: comparison.Ahead, Behind: comparison.Behind, BehindTruncated: comparison.BehindTruncated, Status: comparison.Status, ObservedAt: now})
		if err := observeStatus(provider, binding, conn, head); err != nil {
			return s.finish(ctx, op, token, "FAILED", "branch status observation failed: "+err.Error(), nil)
		}
	}
	if readCount == 0 && offError != nil {
		return s.finish(ctx, op, token, "BLOCKED", offError.Error(), nil)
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
			st.Memories = append(st.Memories, domain.Memory{Meta: domain.Meta{ID: id(), ProductID: in.ProductID, FeatureID: in.FeatureID, Actor: "worker", CreatedAt: now, UpdatedAt: now}, IntegrationID: in.ID, Kind: "progress", Title: "Pull requests synchronized", Body: string(body), Session: op.ID})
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
				if old.IntegrationID == row.IntegrationID && old.RegisteredRepositoryID == row.RegisteredRepositoryID && old.ConnectionRef == row.ConnectionRef && old.ProviderBaseURL == row.ProviderBaseURL && old.IID == row.IID && (found < 0 || !old.ObservedAt.Before(st.MergeRequestObservations[found].ObservedAt)) {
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
			found := latestCommitStatus(st.CommitStatusObservations, row)
			// "unknown" must not hide what another connection read for this commit.
			anyConnection := row
			anyConnection.ConnectionRef = ""
			if noDataRows[row.ID] && latestCommitStatus(st.CommitStatusObservations, anyConnection) >= 0 {
				continue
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

// gitRefreshView copies only the rows that the refresh reads after the store
// lock is released. A helper that starts reading another collection of this
// state needs it added here.
func (s *Service) gitRefreshView(ctx context.Context, op domain.ExternalOperation) (out domain.State, eligible bool, err error) {
	err = s.view(ctx, func(st *domain.State) error {
		in := integration(st, op.IntegrationID)
		if in == nil {
			return nil
		}
		automatic := op.RequestedBy == autoGitActor
		eligible = !automatic || autoGitEligible(st, *in)
		out.Integrations = []domain.Integration{{Meta: in.Meta, Branches: slices.Clone(in.Branches), PullRequests: slices.Clone(in.PullRequests)}}
		if !eligible {
			return nil
		}
		repositories, registered, connections := map[string]bool{}, map[string]bool{}, map[string]bool{}
		for _, b := range in.Branches {
			repositories[b.RepositoryID] = true
		}
		for _, p := range in.PullRequests {
			repositories[p.RepositoryID] = true
		}
		for _, r := range st.IntegrationRevisions {
			if !automatic && r.IntegrationID == in.ID {
				r.Commits = nil
				out.IntegrationRevisions = append(out.IntegrationRevisions, r)
				repositories[r.RepositoryID] = true
			}
		}
		for _, r := range st.Repositories {
			if repositories[r.ID] {
				r.DetachedAt = copyTime(r.DetachedAt)
				out.Repositories = append(out.Repositories, r)
				registered[r.RegisteredRepositoryID] = true
			}
		}
		for _, r := range st.RegisteredRepositories {
			if registered[r.ID] {
				out.RegisteredRepositories = append(out.RegisteredRepositories, domain.RegisteredRepository{Meta: r.Meta, ProviderRepositoryID: r.ProviderRepositoryID})
			}
		}
		for _, b := range st.RepositoryBindings {
			if repositories[b.RepositoryID] {
				out.RepositoryBindings = append(out.RepositoryBindings, b)
				connections[b.ConnectionID] = true
			}
		}
		for _, c := range st.GitHubConnections {
			if connections[c.ID] {
				c.LastTestedAt = copyTime(c.LastTestedAt)
				out.GitHubConnections = append(out.GitHubConnections, c)
			}
		}
		for _, g := range st.ConnectionGrants {
			if connections[g.ConnectionID] {
				out.ConnectionGrants = append(out.ConnectionGrants, g)
			}
		}
		out.PluginChoices = slices.Clone(st.PluginChoices)
		type statusKey struct{ repository, connection, base, sha string }
		latest := map[statusKey]int{}
		for _, row := range st.CommitStatusObservations {
			if row.IntegrationID != in.ID {
				continue
			}
			key := statusKey{row.RegisteredRepositoryID, row.ConnectionRef, row.ProviderBaseURL, row.SHA}
			if n, ok := latest[key]; !ok {
				latest[key] = len(out.CommitStatusObservations)
				out.CommitStatusObservations = append(out.CommitStatusObservations, row)
			} else if !row.ObservedAt.Before(out.CommitStatusObservations[n].ObservedAt) {
				out.CommitStatusObservations[n] = row
			}
		}
		for n := range out.CommitStatusObservations {
			row := &out.CommitStatusObservations[n]
			row.Pipelines, row.Statuses = slices.Clone(row.Pipelines), slices.Clone(row.Statuses)
		}
		return nil
	})
	return out, eligible, err
}

// latestCommitStatus looks at the rows of every connection when key has none.
func latestCommitStatus(rows []domain.CommitStatusObservation, key domain.CommitStatusObservation) int {
	found := -1
	for n, row := range rows {
		if row.IntegrationID == key.IntegrationID && row.RegisteredRepositoryID == key.RegisteredRepositoryID && (key.ConnectionRef == "" || row.ConnectionRef == key.ConnectionRef) && row.ProviderBaseURL == key.ProviderBaseURL && row.SHA == key.SHA && (found < 0 || !row.ObservedAt.Before(rows[found].ObservedAt)) {
			found = n
		}
	}
	return found
}

func finalCommitStatus(row domain.CommitStatusObservation) bool {
	switch row.State {
	case "passed", "failed", "canceled", "skipped":
	default:
		return false
	}
	if !row.LastSeenAt.After(row.ObservedAt) {
		return false
	}
	for _, status := range row.Statuses {
		if status.Status == "pending" || status.Status == "running" {
			return false
		}
	}
	return len(row.Pipelines) == 0 || row.Pipelines[0].Status != "pending" && row.Pipelines[0].Status != "running"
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
	state := strings.ToLower(v.State)
	draft := v.Draft || state == "draft"
	if state == "draft" {
		state = "open"
	}
	row := domain.MergeRequestObservation{Meta: meta, IntegrationID: integrationID, RepositoryID: b.RepositoryID, RegisteredRepositoryID: registryID, ConnectionRef: c.ID, ProviderBaseURL: c.Config.APIURL, IID: v.Number, URL: v.URL, Title: v.Title, State: state, Draft: draft, SourceBranch: v.Head, TargetBranch: v.Base, HeadSHA: v.HeadSHA, MergeSHA: mergeSHA, Author: v.Author, MergedBy: v.MergedBy, ProviderCreatedAt: v.CreatedAt, ProviderUpdatedAt: v.UpdatedAt, ProviderMergedAt: v.MergedAt, ApprovalState: v.ApprovalState, ApprovalsCount: v.ApprovalsCount, Approvers: append([]string(nil), v.Approvers...), ObservedAt: now, LastSeenAt: now}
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
