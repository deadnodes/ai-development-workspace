package application

import (
	"context"
	"net/url"
	"releasecontrol/internal/domain"
	"strconv"
	"strings"
)

func sameCommit(a, b string) bool {
	a, b = strings.ToLower(a), strings.ToLower(b)
	return len(a) >= 7 && len(b) >= 7 && (strings.HasPrefix(a, b) || strings.HasPrefix(b, a))
}

func normalizedDecisionMR(s string) (string, string) {
	if u, err := url.Parse(s); err == nil && u.Host != "" {
		u.RawQuery, u.Fragment = "", ""
		urlText := strings.TrimRight(strings.ToLower(u.String()), "/")
		parts := strings.Split(strings.Trim(strings.ToLower(u.Path), "/"), "/")
		if len(parts) >= 4 {
			last := len(parts) - 1
			if n, err := strconv.Atoi(parts[last]); err == nil && n > 0 {
				if parts[last-1] == "pull" || parts[last-1] == "pulls" || parts[last-1] == "merge_requests" {
					end := last - 1
					if end > 0 && parts[end-1] == "-" {
						end--
					}
					if end >= 2 {
						return strings.ToLower(strings.Join(parts[:end], "/")) + "#" + strconv.Itoa(n), urlText
					}
				}
			}
		}
		return "", urlText
	}
	i := strings.LastIndexAny(s, "!#")
	if i < 0 {
		return "", ""
	}
	n, err := strconv.Atoi(s[i+1:])
	if err != nil || n < 1 {
		return "", ""
	}
	return strings.ToLower(s[:i]) + "#" + strconv.Itoa(n), ""
}
func sameDecisionMR(a, b string) bool {
	nameA, urlA := normalizedDecisionMR(a)
	nameB, urlB := normalizedDecisionMR(b)
	if urlA != "" && urlB != "" {
		hostA, _ := url.Parse(urlA)
		hostB, _ := url.Parse(urlB)
		if !strings.EqualFold(hostA.Host, hostB.Host) {
			return false
		}
	}
	return nameA != "" && nameA == nameB || urlA != "" && urlA == urlB
}
func decisionPathMatch(query, recorded string) (bool, bool) {
	if query == recorded {
		return true, true
	}
	return strings.HasPrefix(query, recorded+"/") || strings.HasPrefix(recorded, query+"/"), false
}

// Resolve a reference with the same history linker and visibility rules as the
// commit and merge request list endpoints.
// commitLinkState distinguishes one shared SHA from different matching SHAs.
func commitLinkState(matches map[string]map[string]bool) (ambiguous, multiple bool) {
	all := map[string]bool{}
	for _, ids := range matches {
		for id := range ids {
			all[id] = true
		}
	}
	if len(all) < 2 {
		return false, false
	}
	for a, idsA := range matches {
		for b, idsB := range matches {
			if a == b || strings.HasPrefix(a, b) || strings.HasPrefix(b, a) {
				continue
			}
			for idA := range idsA {
				for idB := range idsB {
					if idA != idB {
						return true, false
					}
				}
			}
		}
	}
	return false, true
}

type decisionHistory struct {
	featureID, title   string
	ambiguous, several bool
	commits            map[string]map[string]bool
	mergeRequests      []string
	changeCommits      []string
}

func historyFeatureForDecision(ctx context.Context, st *domain.State, q domain.ContextSearchRequest) decisionHistory {
	linker := newHistoryLinker(st)
	attachments := historyRepositoryAttachments(st, q.ProductID)
	byCommit := mergeRequestsByCommit(st)
	features := map[string]bool{}
	result := decisionHistory{commits: map[string]map[string]bool{}}
	commits := result.commits
	acceptedMRs := map[string]string{}
	commitTitles := map[string]string{} // by Feature
	addCommitTitle := func(id, message string) {
		if commitTitles[id] == "" {
			commitTitles[id] = strings.SplitN(strings.TrimSpace(message), "\n", 2)[0]
		}
	}
	acceptMR := func(row *domain.MergeRequestObservation, id string) {
		if row != nil && id != "" && (q.FeatureID == "" || id == q.FeatureID) {
			link := visibleMergeRequestHistoryLink(ctx, st, q.ProductID, linker, row)
			if link.FeatureID == id && link.ProductID == q.ProductID {
				acceptedMRs[row.ID] = id
			}
		}
	}
	addCommit := func(sha, id string) {
		if id == "" || q.FeatureID != "" && id != q.FeatureID {
			return
		}
		features[id] = true
		sha = strings.ToLower(sha)
		if commits[sha] == nil {
			commits[sha] = map[string]bool{}
		}
		commits[sha][id] = true
	}
	add := func(link domain.HistoryLinkResult, sha string) {
		if link.FeatureID == "" || link.ProductID != q.ProductID || q.FeatureID != "" && link.FeatureID != q.FeatureID {
			return
		}
		if q.Commit != "" {
			addCommit(sha, link.FeatureID)
		} else {
			features[link.FeatureID] = true
		}
	}
	if q.Commit != "" {
		for i := range st.BaseCommits {
			row := &st.BaseCommits[i]
			if row.ProductID != "" || !sameCommit(q.Commit, row.SHA) {
				continue
			}
			attachment := attachments[row.RegisteredRepositoryID]
			if attachment == nil {
				continue
			}
			binding := linker.bindings[attachment.ID]
			if binding == nil || configuredBase(*binding) != row.Branch {
				continue
			}
			mr := byCommit[baseCommitKey(row.RegisteredRepositoryID, row.Branch, row.SHA)]
			link := visibleCommitHistoryLink(ctx, st, q.ProductID, linker, row, mr)
			add(link, row.SHA)
			if link.FeatureID != "" && link.ProductID == q.ProductID && (q.FeatureID == "" || link.FeatureID == q.FeatureID) {
				addCommitTitle(link.FeatureID, row.Message)
				acceptMR(mr, link.FeatureID)
			}
		}
		for i := range st.MergeRequestObservations {
			row := &st.MergeRequestObservations[i]
			if row.ProductID != "" || row.IntegrationID != "" || attachments[row.RegisteredRepositoryID] == nil {
				continue
			}
			for _, sha := range []string{row.HeadSHA, row.MergeSHA, row.SquashSHA} {
				if sameCommit(q.Commit, sha) {
					link := visibleHistoryLink(ctx, st, q.ProductID, linker.commit(row.RegisteredRepositoryID, sha, "", row.FeatureRefs, row), linker.products)
					add(link, sha)
					if link.ProductID == q.ProductID && (q.FeatureID == "" || link.FeatureID == q.FeatureID) {
						acceptMR(row, link.FeatureID)
					}
				}
			}
			for _, commit := range row.Commits {
				if sameCommit(q.Commit, commit.SHA) {
					link := visibleHistoryLink(ctx, st, q.ProductID, linker.commit(row.RegisteredRepositoryID, commit.SHA, commit.Message, row.FeatureRefs, row), linker.products)
					add(link, commit.SHA)
					if link.ProductID == q.ProductID && (q.FeatureID == "" || link.FeatureID == q.FeatureID) {
						addCommitTitle(link.FeatureID, commit.Message)
						acceptMR(row, link.FeatureID)
					}
				}
			}
		}
		// The history rules above win over commits written down in an Integration.
		resolved := make(map[string]bool, len(commits))
		for sha := range commits {
			resolved[sha] = true
		}
		// newHistoryLinker excludes revision bases and empty revisions by design.
		for target, ids := range linker.existing {
			parts := strings.SplitN(target, "\x00", 2)
			if len(parts) != 2 || attachments[parts[0]] == nil || !sameCommit(q.Commit, parts[1]) || resolved[strings.ToLower(parts[1])] {
				continue
			}
			if manual, ok := linker.manual[target]; ok {
				if linker.products[manual] == q.ProductID {
					addCommit(parts[1], manual)
				}
				continue
			}
			for id := range ids {
				if linker.products[id] == q.ProductID {
					addCommit(parts[1], id)
				}
			}
		}
		for target, id := range linker.manual {
			parts := strings.SplitN(target, "\x00", 2)
			if len(parts) == 2 && attachments[parts[0]] != nil && sameCommit(q.Commit, parts[1]) && linker.products[id] == q.ProductID {
				addCommit(parts[1], id)
			}
		}
		if ambiguous, multiple := commitLinkState(commits); ambiguous || multiple {
			result.ambiguous, result.several = ambiguous, multiple
			return result
		}
	} else if q.MergeRequest != "" {
		names := historyRepositoryNames(st, q.ProductID)
		for i := range st.MergeRequestObservations {
			row := &st.MergeRequestObservations[i]
			if row.ProductID != "" || row.IntegrationID != "" {
				continue
			}
			attachment := attachments[row.RegisteredRepositoryID]
			if attachment == nil {
				continue
			}
			_, queryURL := normalizedDecisionMR(q.MergeRequest)
			matched := sameDecisionMR(q.MergeRequest, row.URL)
			if queryURL != "" && row.URL != "" {
				_, rowURL := normalizedDecisionMR(row.URL)
				matched = rowURL != "" && queryURL == rowURL
			}
			if row.URL == "" || queryURL == "" {
				matched = matched || sameDecisionMR(q.MergeRequest, names[attachment.ID]+"!"+strconv.Itoa(row.IID))
			}
			if matched {
				link := visibleMergeRequestHistoryLink(ctx, st, q.ProductID, linker, row)
				add(link, "")
				if link.ProductID == q.ProductID && (q.FeatureID == "" || link.FeatureID == q.FeatureID) {
					acceptMR(row, link.FeatureID)
				}
			}
		}
	}
	if len(features) != 1 {
		return result
	}
	for id := range features {
		result.featureID = id
	}
	names := historyRepositoryNames(st, q.ProductID)
	addChangeCommit := func(row *domain.MergeRequestObservation, sha, message string) {
		if sha == "" {
			return
		}
		link := visibleHistoryLink(ctx, st, q.ProductID, linker.commit(row.RegisteredRepositoryID, sha, message, row.FeatureRefs, row), linker.products)
		if link.FeatureID == result.featureID && link.ProductID == q.ProductID {
			result.changeCommits = append(result.changeCommits, sha)
		}
	}
	for _, row := range st.MergeRequestObservations {
		if acceptedMRs[row.ID] != result.featureID {
			continue
		}
		if row.URL != "" {
			result.mergeRequests = append(result.mergeRequests, row.URL)
		} else if attachment := attachments[row.RegisteredRepositoryID]; attachment != nil {
			result.mergeRequests = append(result.mergeRequests, names[attachment.ID]+"!"+strconv.Itoa(row.IID))
		}
		if result.title == "" {
			result.title = row.Title
		}
		for _, sha := range []string{row.HeadSHA, row.MergeSHA, row.SquashSHA} {
			addChangeCommit(&row, sha, "")
		}
		for _, commit := range row.Commits {
			addChangeCommit(&row, commit.SHA, commit.Message)
		}
	}
	if result.title == "" {
		result.title = commitTitles[result.featureID]
	}
	return result
}
