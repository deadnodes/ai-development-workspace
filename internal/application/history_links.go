package application

import (
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"releasecontrol/internal/domain"
)

// historyLinker decides which Feature a merge request or commit belongs to. The
// decision is made when it is read, so it follows later changes of Jira keys and
// Integrations by itself; only manual links are stored. Provider text is matched
// against known Feature IDs and issue keys and is never interpreted.
type historyLinker struct {
	features     map[string]bool
	products     map[string]string
	repoIDs      map[string]string
	repoProducts map[string]map[string]bool
	attachments  map[string][]string
	usual        map[string]string
	bindings     map[string]*domain.RepositoryBinding
	manual       map[string]string
	existing     map[string]map[string]string        // target -> feature ID -> integration ID
	jira         map[string]map[string]string        // issue key -> feature ID -> integration ID
	resolved     map[string]domain.HistoryLinkResult // by merge request record ID
}

func mergeRequestTarget(repositoryID string, number int) string {
	return repositoryID + "\x00!" + strconv.Itoa(number)
}
func commitTarget(repositoryID, sha string) string {
	return repositoryID + "\x00" + strings.ToLower(sha)
}
func branchTarget(repositoryID, branch string) string { return repositoryID + "\x00/" + branch }

func newHistoryLinker(st *domain.State) *historyLinker {
	l := &historyLinker{features: map[string]bool{}, products: map[string]string{}, repoProducts: map[string]map[string]bool{}, bindings: map[string]*domain.RepositoryBinding{}, manual: map[string]string{}, existing: map[string]map[string]string{}, jira: map[string]map[string]string{}, resolved: map[string]domain.HistoryLinkResult{}}
	add := func(index map[string]map[string]string, key, featureID, integrationID string) {
		if index[key] == nil {
			index[key] = map[string]string{}
		}
		if old, ok := index[key][featureID]; ok && old != integrationID {
			integrationID = "" // several Integrations of one Feature
		}
		index[key][featureID] = integrationID
	}
	for _, f := range st.Features {
		l.products[f.ID] = f.ProductID
		if f.Status == "archived" {
			continue
		}
		l.features[f.ID] = true
		for _, key := range f.JiraKeys {
			add(l.jira, key, f.ID, "")
		}
	}
	l.repoIDs, l.attachments = historyRepositoryIDs(st), repositoryAttachments(st)
	l.usual = usualProducts(st)
	base := map[string]string{}
	registered := l.repoIDs
	for _, b := range currentRepositoryBindings(st) {
		base[b.RepositoryID] = configuredBase(b)
		binding := b
		l.bindings[b.RepositoryID] = &binding
		if l.repoProducts[registered[b.RepositoryID]] == nil {
			l.repoProducts[registered[b.RepositoryID]] = map[string]bool{}
		}
		l.repoProducts[registered[b.RepositoryID]][b.ProductID] = true
	}
	feature := map[string]string{}
	for _, in := range st.Integrations {
		if !l.features[in.FeatureID] {
			continue
		}
		feature[in.ID] = in.FeatureID
		for _, key := range in.JiraKeys {
			add(l.jira, key, in.FeatureID, in.ID)
		}
		for _, pr := range in.PullRequests {
			if number, err := strconv.Atoi(pr.ID); err == nil {
				add(l.existing, mergeRequestTarget(registered[pr.RepositoryID], number), in.FeatureID, in.ID)
			}
		}
		for _, b := range in.Branches {
			if b.Name != base[b.RepositoryID] {
				add(l.existing, branchTarget(registered[b.RepositoryID], b.Name), in.FeatureID, in.ID)
			}
		}
		for _, c := range in.Commits {
			add(l.existing, commitTarget(registered[c.RepositoryID], c.SHA), in.FeatureID, in.ID)
		}
	}
	for _, r := range st.IntegrationRevisions {
		// A revision without commits of its own names the base head, which is not
		// the work of that Integration.
		if feature[r.IntegrationID] == "" || r.BaseCommit == r.HeadCommit {
			continue
		}
		for _, sha := range append([]string{r.HeadCommit}, r.Commits...) {
			add(l.existing, commitTarget(registered[r.RepositoryID], sha), feature[r.IntegrationID], r.IntegrationID)
		}
	}
	for _, link := range st.HistoryLinks {
		repoID := link.RegisteredRepositoryID
		if repoID == "" {
			repoID = registered[link.RepositoryID]
		}
		target := commitTarget(repoID, link.Commit)
		if link.MergeRequest > 0 {
			target = mergeRequestTarget(repoID, link.MergeRequest)
		}
		l.manual[target] = link.FeatureID
	}
	return l
}

// repositoryAttachments lists the Products of every registered repository.
func repositoryAttachments(st *domain.State) map[string][]string {
	registered := historyRepositoryIDs(st)
	attachments := map[string][]string{}
	for _, repo := range st.Repositories {
		if repo.DetachedAt == nil {
			attachments[registered[repo.ID]] = append(attachments[registered[repo.ID]], repo.ProductID)
		}
	}
	for registeredID, products := range attachments {
		slices.Sort(products)
		attachments[registeredID] = slices.Compact(products)
	}
	return attachments
}

// usualProducts needs the authoritative State. A State filtered for a caller
// has neither registered repositories nor attachments of unreadable Products.
func usualProducts(st *domain.State) map[string]string {
	defaults := make(map[string]string, len(st.RegisteredRepositories))
	for _, registered := range st.RegisteredRepositories {
		defaults[registered.ID] = registered.DefaultProductID
	}
	usual := map[string]string{}
	for registeredID, products := range repositoryAttachments(st) {
		if product := defaults[registeredID]; slices.Contains(products, product) {
			usual[registeredID] = product
		} else if len(products) == 1 {
			usual[registeredID] = products[0]
		}
	}
	return usual
}

// moveFeature makes the linker answer as if the Feature were in another Product
// with these repositories attached there.
func (l *historyLinker) moveFeature(featureID, productID string, registeredIDs []string) {
	l.products[featureID] = productID
	for _, registeredID := range registeredIDs {
		if l.repoProducts[registeredID] == nil {
			l.repoProducts[registeredID] = map[string]bool{}
		}
		l.repoProducts[registeredID][productID] = true
	}
	l.resolved = map[string]domain.HistoryLinkResult{}
}

func (l *historyLinker) attachedProducts(registeredID string) []string {
	return l.attachments[registeredID]
}

func (l *historyLinker) usualProduct(registeredID string) string { return l.usual[registeredID] }

// mergeRequest is asked again for every commit of the merge request.
func (l *historyLinker) mergeRequest(mr *domain.MergeRequestObservation) domain.HistoryLinkResult {
	if link, ok := l.resolved[mr.ID]; ok {
		return link
	}
	repositoryID := mr.RegisteredRepositoryID
	targets := []string{mergeRequestTarget(repositoryID, mr.IID), branchTarget(repositoryID, mr.SourceBranch), commitTarget(repositoryID, mr.HeadSHA), commitTarget(repositoryID, mr.MergeSHA), commitTarget(repositoryID, mr.SquashSHA)}
	texts := []string{mr.Title, mr.SourceBranch}
	commitMessages := make([]string, 0, len(mr.Commits))
	for _, c := range mr.Commits {
		targets = append(targets, commitTarget(repositoryID, c.SHA))
		commitMessages = append(commitMessages, c.Message)
	}
	texts = append(texts, strings.Join(commitMessages, "\n"))
	l.resolved[mr.ID] = l.resolve(mr.RegisteredRepositoryID, targets, mr.FeatureRefs, texts)
	return l.resolved[mr.ID]
}

// commit gives a commit the link of the merge request that brought it, unless
// somebody linked the commit itself.
func (l *historyLinker) commit(repositoryID, sha, message string, refs []string, mr *domain.MergeRequestObservation) domain.HistoryLinkResult {
	if l.repoIDs[repositoryID] != "" {
		repositoryID = l.repoIDs[repositoryID]
	}
	target := commitTarget(repositoryID, sha)
	if _, manual := l.manual[target]; mr != nil && !manual {
		link := l.mergeRequest(mr)
		if link.FeatureID != "" {
			link.LinkRule = "merge_request"
		}
		return link
	}
	return l.resolve(repositoryID, []string{target}, refs, []string{message})
}

// resolve applies the rules in order; targets[0] is the record itself. A rule
// that finds several Features ends the search: the choice is left to a person.
func (l *historyLinker) resolve(repositoryID string, targets, refs, texts []string) domain.HistoryLinkResult {
	if featureID, ok := l.manual[targets[0]]; ok {
		return domain.HistoryLinkResult{FeatureID: featureID, ProductID: l.products[featureID], LinkRule: "manual"}
	}
	named := map[string]string{}
	for _, ref := range refs {
		if l.features[ref] {
			named[ref] = ""
		}
	}
	existing := map[string]string{}
	for _, target := range targets {
		if !strings.HasSuffix(target, "\x00") {
			mergeCandidates(existing, l.existing[target])
		}
	}
	for _, rule := range []struct {
		name  string
		found map[string]string
	}{{"feature_line", named}, {"integration", existing}} {
		l.filterHistoryCandidates(rule.found, l.repoProducts[repositoryID])
		if len(rule.found) == 1 {
			for featureID, integrationID := range rule.found {
				return domain.HistoryLinkResult{FeatureID: featureID, ProductID: l.products[featureID], IntegrationID: integrationID, LinkRule: rule.name}
			}
		}
		if len(rule.found) > 1 {
			return domain.HistoryLinkResult{LinkRule: rule.name, Candidates: slices.Sorted(maps.Keys(rule.found))}
		}
	}
	var ambiguous map[string]string
	for _, text := range texts {
		found := map[string]string{}
		for _, key := range l.jiraKeys(text) {
			mergeCandidates(found, l.jira[key])
		}
		l.filterHistoryCandidates(found, l.repoProducts[repositoryID])
		if len(found) == 1 {
			for featureID, integrationID := range found {
				return domain.HistoryLinkResult{FeatureID: featureID, ProductID: l.products[featureID], IntegrationID: integrationID, LinkRule: "jira_key"}
			}
		}
		if len(found) > 1 && ambiguous == nil {
			ambiguous = found
		}
	}
	if ambiguous != nil {
		return domain.HistoryLinkResult{LinkRule: "jira_key", Candidates: slices.Sorted(maps.Keys(ambiguous))}
	}
	return domain.HistoryLinkResult{}
}

func (l *historyLinker) filterHistoryCandidates(found map[string]string, products map[string]bool) {
	for featureID := range found {
		if !products[l.products[featureID]] {
			delete(found, featureID)
		}
	}
}

func mergeCandidates(into, from map[string]string) {
	for featureID, integrationID := range from {
		if old, ok := into[featureID]; ok && old != integrationID {
			integrationID = ""
		}
		into[featureID] = integrationID
	}
}

var jiraKeyInText = regexp.MustCompile(`[A-Z0-9_]+-[0-9]+[A-Z0-9]*`)

// jiraKeys finds known whole keys: ABC-12 is not in ABC-123 or XABC-12. An
// underscore may be a part of the key or a separator (feature_ABC-12), so the
// longest known key wins.
func (l *historyLinker) jiraKeys(text string) []string {
	var out []string
	for _, word := range jiraKeyInText.FindAllString(strings.ToUpper(text), -1) {
		for {
			if l.jira[word] != nil {
				out = append(out, word)
				break
			}
			_, rest, found := strings.Cut(word, "_")
			if !found {
				break
			}
			word = rest
		}
	}
	return out
}

// applyHistoryLink stores a manual decision. It always wins over the rules and
// the synchronization never touches it.
func applyHistoryLink(st *domain.State, c domain.Command, m domain.Meta) (any, domain.Meta, error) {
	var in struct {
		RepositoryID string `json:"repository_id"`
		MergeRequest int    `json:"merge_request"`
		Commit       string `json:"commit"`
		Automatic    bool   `json:"automatic"`
	}
	if err := decode(c.Data, &in); err != nil {
		return nil, m, err
	}
	in.Commit = strings.ToLower(in.Commit)
	if in.MergeRequest < 0 || (in.MergeRequest > 0) == (in.Commit != "") {
		return nil, m, invalid("give either merge_request or commit")
	}
	repository := repositoryByID(st, in.RepositoryID)
	if repository == nil {
		return nil, m, missing("repository", in.RepositoryID)
	}
	if repository.DetachedAt != nil {
		return nil, m, invalid("repository is detached")
	}
	repositoryIDs := historyRepositoryIDs(st)
	registeredID := repositoryIDs[repository.ID]
	if c.Action == "link_repository_history" {
		i := slices.IndexFunc(st.Features, func(f domain.Feature) bool { return f.ID == c.FeatureID })
		if i < 0 || c.ProductID != "" && c.ProductID != st.Features[i].ProductID {
			return nil, m, missing("feature", c.FeatureID)
		}
		if in.Automatic {
			return nil, m, invalid("automatic is only for unlink_repository_history")
		}
		if repository.ProductID != st.Features[i].ProductID {
			return nil, m, invalid("repository must be attached to the Feature Product")
		}
		m.ProductID, m.FeatureID = st.Features[i].ProductID, c.FeatureID
	} else {
		if repository.ProductID != c.ProductID {
			return nil, m, invalid("repository outside product")
		}
		m.ProductID, m.FeatureID = c.ProductID, ""
	}
	recorded := false
	if in.MergeRequest > 0 {
		recorded = slices.ContainsFunc(st.MergeRequestObservations, func(r domain.MergeRequestObservation) bool {
			return r.ProductID == "" && r.IntegrationID == "" && r.RegisteredRepositoryID == registeredID && r.IID == in.MergeRequest
		})
	} else {
		recorded = slices.ContainsFunc(st.BaseCommits, func(r domain.BaseCommit) bool {
			return r.ProductID == "" && r.RegisteredRepositoryID == registeredID && r.SHA == in.Commit
		})
	}
	if !recorded {
		return nil, m, invalid("the merge request or base branch commit is not recorded in this Product")
	}
	st.HistoryLinks = slices.DeleteFunc(st.HistoryLinks, func(l domain.HistoryLink) bool {
		return (l.RegisteredRepositoryID == registeredID || l.RegisteredRepositoryID == "" && repositoryIDs[l.RepositoryID] == registeredID) && l.MergeRequest == in.MergeRequest && l.Commit == in.Commit
	})
	link := domain.HistoryLink{Meta: m, RegisteredRepositoryID: registeredID, MergeRequest: in.MergeRequest, Commit: in.Commit}
	if !in.Automatic {
		st.HistoryLinks = append(st.HistoryLinks, link)
	}
	return link, m, nil
}
