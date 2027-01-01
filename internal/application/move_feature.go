package application

import (
	"cmp"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"releasecontrol/internal/domain"
)

type moveCollectionPolicy string

const (
	moveAllowed moveCollectionPolicy = "moved"
	moveIgnored moveCollectionPolicy = "ignored"
	moveBlocked moveCollectionPolicy = "blocking"
)

// Every State collection must have a deliberate move policy.
var moveFeatureCollections = map[string]moveCollectionPolicy{
	"Features": moveAllowed, "Integrations": moveAllowed, "Memories": moveAllowed, "Gates": moveAllowed,
	"Checks": moveAllowed, "Results": moveAllowed, "Findings": moveAllowed, "FeatureDependencies": moveAllowed,
	"HistoryLinks": moveAllowed, "Operations": moveAllowed, "GitObservations": moveAllowed,
	"MergeRequestObservations": moveAllowed, "CommitStatusObservations": moveAllowed,
	// The journal is append-only: old events keep the Product they were written in,
	// and reads follow the current Product of the Feature.
	"Events": moveIgnored,
	// Shared repository history has no integration owner and stays registered-repository scoped.
	"BaseCommits": moveIgnored, "RepositoryHistorySyncs": moveIgnored, "OperationSteps": moveAllowed, "ReviewSyncs": moveAllowed, "ExternalScopes": moveAllowed,
	"IntegrationRevisions": moveBlocked, "Compositions": moveBlocked, "Builds": moveBlocked,
	"Deployments": moveBlocked, "Releases": moveBlocked, "DeliveryArtifacts": moveBlocked,
	"PackageArtifacts": moveBlocked, "WorkerJobs": moveBlocked, "ScenarioVersions": moveBlocked,
	"ScenarioRuns": moveBlocked, "IntegrationExecutions": moveAllowed, "ExecutionGroups": moveBlocked,
	"ExecutionEvents": moveAllowed, "ArtifactPins": moveBlocked, "ArtifactSignatures": moveBlocked,
	"BuildReceipts": moveBlocked, "DeploymentReceipts": moveBlocked, "ProdPromotions": moveBlocked,
	"DeliveryBuildRuns": moveBlocked, "JenkinsBuildObservations": moveBlocked, "ArgoCDSyncEvents": moveBlocked,
	"Applications": moveBlocked, "ComponentBuilds": moveBlocked, "EnvironmentBindings": moveBlocked,
	"Environments": moveBlocked, "Repositories": moveBlocked,
	// Product and provider registry records are shared configuration, not Feature-owned history.
	"Products": moveIgnored, "PluginChoices": moveIgnored, "RegisteredRepositories": moveIgnored, "GitHubConnections": moveIgnored,
	"ConnectionGrants": moveIgnored, "RepositoryBindings": moveIgnored,
	// These infrastructure and workspace projections are not Feature-owned.
	"ExternalSystems": moveIgnored, "SystemRelationships": moveIgnored, "JenkinsJobs": moveIgnored,
	"RegistryInventories": moveIgnored, "RuntimeSnapshots": moveIgnored, "RuntimeObservations": moveIgnored,
	"LocalCheckouts": moveIgnored, "ProjectKnowledge": moveIgnored,
	"WorkspaceDocuments": moveIgnored, "PublicationTargets": moveIgnored, "NativeQuarantines": moveIgnored,
	"WorkerAttempts": moveIgnored, "CompositionConflicts": moveIgnored,
	"UserOrchestrators": moveIgnored, "ProductAgentSkills": moveIgnored,
}

type moveFeaturePlan struct {
	feature domain.Feature
	source  domain.Product
	target  domain.Product
	owned   map[string]map[int]bool
	result  domain.MoveFeatureResult
	repoMap map[string]string
	attach  []domain.Repository
}

func moveReferences(v reflect.Value, ids map[string]bool) bool { return moveReferenceValue(v, ids, "") }

func moveReferenceValue(v reflect.Value, ids map[string]bool, fieldName string) bool {
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return false
		}
		v = v.Elem()
	}
	switch v.Kind() {
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			f, name := v.Field(i), strings.ToLower(v.Type().Field(i).Name)
			name = strings.ReplaceAll(name, "_", "")
			if f.Kind() == reflect.String && referenceField(name) && ids[f.String()] && f.String() != "" {
				return true
			}
			if f.Kind() == reflect.Slice || f.Kind() == reflect.Array || f.Kind() == reflect.Struct || f.Kind() == reflect.Pointer || f.Kind() == reflect.Interface {
				if moveReferenceValue(f, ids, name) {
					return true
				}
			}
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			item := v.Index(i)
			if item.Kind() == reflect.String && referenceField(fieldName) && ids[item.String()] {
				return true
			}
			if moveReferenceValue(item, ids, fieldName) {
				return true
			}
		}
	case reflect.Map:
		iter := v.MapRange()
		for iter.Next() {
			name := ""
			if iter.Key().Kind() == reflect.String {
				name = strings.ReplaceAll(strings.ToLower(iter.Key().String()), "_", "")
			}
			if moveReferenceValue(iter.Value(), ids, name) {
				return true
			}
		}
	}
	return false
}

func referenceField(name string) bool {
	return name != "id" && name != "productid" && name != "repositoryid" && name != "registeredrepositoryid" && (strings.HasSuffix(name, "id") || strings.HasSuffix(name, "ids") || strings.Contains(name, "featureref") || strings.Contains(name, "integrationref"))
}

func planMoveFeature(st domain.State, featureID, targetID string, attach bool) (moveFeaturePlan, error) {
	plan := moveFeaturePlan{owned: map[string]map[int]bool{}, repoMap: map[string]string{}}
	var source *domain.Feature
	for i := range st.Features {
		if st.Features[i].ID == featureID {
			source = &st.Features[i]
			break
		}
	}
	if source == nil {
		return plan, missing("feature", featureID)
	}
	plan.feature = *source
	for _, p := range st.Products {
		if p.ID == source.ProductID {
			plan.source = p
		}
		if p.ID == targetID {
			plan.target = p
		}
	}
	if plan.source.ID == "" {
		return plan, missing("feature", featureID)
	}
	if plan.target.ID == "" {
		return plan, missing("product", targetID)
	}
	plan.result = domain.MoveFeatureResult{Feature: *source, FromProductID: source.ProductID, ToProductID: targetID, Moves: []domain.MoveFeatureCollection{}, BlockedBy: []domain.MoveFeatureCollection{}, Repositories: []domain.MoveFeatureRepository{}, UnlinkedMergeRequests: []domain.MoveFeatureMergeRequest{}, NewlyLinkedMergeRequests: []domain.MoveFeatureMergeRequest{}}
	if source.ProductID == targetID {
		return plan, nil
	}

	ownedIDs := map[string]bool{source.ID: true}
	for _, x := range st.Integrations {
		if x.FeatureID == source.ID {
			ownedIDs[x.ID] = true
		}
	}
	for _, x := range st.Gates {
		if x.FeatureID == source.ID {
			ownedIDs[x.ID] = true
		}
	}
	for _, x := range st.Checks {
		if x.FeatureID == source.ID || ownedIDs[x.GateID] {
			ownedIDs[x.ID] = true
		}
	}
	for _, x := range st.Results {
		if x.FeatureID == source.ID || ownedIDs[x.CheckID] {
			ownedIDs[x.ID] = true
		}
	}
	for _, x := range st.Findings {
		if x.FeatureID == source.ID || ownedIDs[x.ResultID] {
			ownedIDs[x.ID] = true
		}
	}
	for _, x := range st.Operations {
		if x.FeatureID == source.ID || ownedIDs[x.IntegrationID] {
			ownedIDs[x.ID] = true
		}
	}
	for i := 0; i < reflect.TypeOf(st).NumField(); i++ {
		name := reflect.TypeOf(st).Field(i).Name
		if _, ok := moveFeatureCollections[name]; !ok {
			return plan, fmt.Errorf("move_feature collection policy missing: %s", name)
		}
	}
	blocked := map[string]int{}
	sv := reflect.ValueOf(st)
	for i := 0; i < sv.NumField(); i++ {
		name := sv.Type().Field(i).Name
		policy := moveFeatureCollections[name]
		rows := sv.Field(i)
		for j := 0; j < rows.Len(); j++ {
			row := rows.Index(j)
			referencesFeature := moveReferences(row, ownedIDs)
			if name == "IntegrationExecutions" && referencesFeature && !integrationExecutionFinished(&st, row.Interface().(domain.IntegrationExecution)) {
				blocked[name]++
				continue
			}
			if name == "ExecutionEvents" && referencesFeature && row.Interface().(domain.ExecutionEvent).Resolution.ResolvedAt == nil {
				blocked[name]++
				continue
			}
			// System relationships belong to the source Product and stay there.
			if name == "ExternalScopes" && referencesFeature && len(row.Interface().(domain.ExternalScope).RelationshipIDs) > 0 {
				blocked[name]++
				continue
			}
			if name == "Operations" && referencesFeature {
				op := row.Interface().(domain.ExternalOperation)
				if !terminalOperation(op.Status) || !slices.Contains([]string{"REFRESH_GIT", "REFRESH_REPOSITORY_GIT", "SYNC_PULL_REQUEST_REVIEW"}, op.Kind) {
					blocked[name]++
					continue
				}
			}
			if referencesFeature && ((name == "Gates" && hasForeignIntegration(row.Interface().(domain.Gate).IntegrationIDs, ownedIDs)) || (name == "Operations" && hasForeignIntegration(row.Interface().(domain.ExternalOperation).IntegrationIDs, ownedIDs))) {
				blocked[name]++
				continue
			}
			// The environment of a gate belongs to the source Product: after a move no result could pass it.
			if name == "Gates" && referencesFeature && row.Interface().(domain.Gate).EnvironmentID != "" {
				blocked[name]++
				continue
			}
			if policy == moveAllowed && moveRowOwned(name, row, source.ID, ownedIDs) {
				plan.own(name, j)
				continue
			}
			if policy == moveIgnored || !referencesFeature {
				continue
			}
			if policy == moveBlocked {
				blocked[name]++
			}
		}
	}
	for name, indexes := range plan.owned {
		if len(indexes) > 0 && moveFeatureCollections[name] == moveAllowed {
			plan.result.Moves = append(plan.result.Moves, domain.MoveFeatureCollection{Kind: name, Count: len(indexes)})
		}
	}
	plan.result.Moves = append(plan.result.Moves, domain.MoveFeatureCollection{Kind: "Features", Count: 1})
	if count := severMovedDecisionLinks(&st, source.ID, targetID, false); count > 0 {
		plan.result.Moves = append(plan.result.Moves, domain.MoveFeatureCollection{Kind: "Decision links cleared", Count: count})
	}
	for name, count := range blocked {
		plan.result.BlockedBy = append(plan.result.BlockedBy, domain.MoveFeatureCollection{Kind: name, Count: count})
	}
	slices.SortFunc(plan.result.Moves, func(a, b domain.MoveFeatureCollection) int { return strings.Compare(a.Kind, b.Kind) })
	slices.SortFunc(plan.result.BlockedBy, func(a, b domain.MoveFeatureCollection) int { return strings.Compare(a.Kind, b.Kind) })
	linker := newHistoryLinker(&st)
	before := linkedMergeRequestObservations(&st, linker, source.ID)
	planRepositories(&plan, &st, linker, before, attach)
	return plan, planMergeRequestLinks(&plan, &st, before)
}

// linkedMergeRequestObservations maps the shared merge request records of a
// Feature to the rule that links them.
func linkedMergeRequestObservations(st *domain.State, linker *historyLinker, featureID string) map[*domain.MergeRequestObservation]string {
	linked := map[*domain.MergeRequestObservation]string{}
	for i := range st.MergeRequestObservations {
		mr := &st.MergeRequestObservations[i]
		if mr.ProductID != "" || mr.IntegrationID != "" {
			continue
		}
		if link := linker.mergeRequest(mr); link.FeatureID == featureID {
			linked[mr] = link.LinkRule
		}
	}
	return linked
}

// planMergeRequestLinks compares the links before and after the move. They are
// decided when read, among the repositories of the Feature's Product, so a move
// changes them although no record does.
func planMergeRequestLinks(plan *moveFeaturePlan, st *domain.State, before map[*domain.MergeRequestObservation]string) error {
	moved, err := movedLinkState(plan, st)
	if err != nil {
		return err
	}
	after := linkedMergeRequestObservations(&moved, newHistoryLinker(&moved), plan.feature.ID)
	registered := historyRepositoryIDs(st)
	names := map[string]string{}
	for _, repository := range st.Repositories {
		if repository.ProductID == plan.source.ID || repository.ProductID == plan.target.ID {
			names[registered[repository.ID]] = repository.Name
		}
	}
	changed := func(from, to map[*domain.MergeRequestObservation]string) []domain.MoveFeatureMergeRequest {
		items := []domain.MoveFeatureMergeRequest{}
		for mr := range from {
			if _, kept := to[mr]; !kept {
				items = append(items, domain.MoveFeatureMergeRequest{Repository: names[mr.RegisteredRepositoryID], Number: mr.IID, URL: mr.URL})
			}
		}
		slices.SortFunc(items, func(a, b domain.MoveFeatureMergeRequest) int {
			return cmp.Or(strings.Compare(a.Repository, b.Repository), a.Number-b.Number, strings.Compare(a.URL, b.URL))
		})
		return items
	}
	plan.result.UnlinkedMergeRequests = changed(before, after)
	plan.result.NewlyLinkedMergeRequests = changed(after, before)
	return nil
}

// movedLinkState is the State after the move as far as links depend on it. Only
// the changed rows are copied: the whole State may be hundreds of megabytes.
func movedLinkState(plan *moveFeaturePlan, st *domain.State) (domain.State, error) {
	moved := *st
	moved.Features, moved.Integrations = slices.Clone(st.Features), slices.Clone(st.Integrations)
	moved.Repositories, moved.RepositoryBindings = slices.Clone(st.Repositories), slices.Clone(st.RepositoryBindings)
	for i := range moved.Features {
		if moved.Features[i].ID == plan.feature.ID {
			moved.Features[i].ProductID = plan.target.ID
		}
	}
	for i := range plan.owned["Integrations"] {
		encoded, err := json.Marshal(st.Integrations[i])
		if err != nil {
			return moved, err
		}
		var copied domain.Integration
		if err := json.Unmarshal(encoded, &copied); err != nil {
			return moved, err
		}
		rewriteMoveFields(reflect.ValueOf(&copied).Elem(), plan.source.ID, plan.target.ID, plan.repoMap)
		moved.Integrations[i] = copied
	}
	// An attached repository gets the base branch of its source.
	for _, repository := range plan.attach {
		binding := *repositoryBinding(st, repository.ID)
		repository.ID, repository.ProductID = "attached:"+repository.ID, plan.target.ID
		binding.ID, binding.RepositoryID, binding.ProductID = "attached:"+binding.ID, repository.ID, plan.target.ID
		moved.Repositories = append(moved.Repositories, repository)
		moved.RepositoryBindings = append(moved.RepositoryBindings, binding)
	}
	return moved, nil
}

func integrationExecutionFinished(st *domain.State, execution domain.IntegrationExecution) bool {
	switch execution.State {
	case "completed", "cancelled":
		return true
	case "running", "waiting_external", "blocked", "paused", "stalled":
		// Somebody still holds the work, whatever status the Integration reached.
		return false
	}
	child := integration(st, execution.IntegrationID)
	return child != nil && (execution.DesiredState == "completed" && statusReachedIntegration(child.Status, "ready") || statusReachedIntegration(child.Status, execution.DesiredState))
}

func (p *moveFeaturePlan) own(collection string, index int) {
	if p.owned[collection] == nil {
		p.owned[collection] = map[int]bool{}
	}
	p.owned[collection][index] = true
}

func moveRowOwned(name string, row reflect.Value, featureID string, ids map[string]bool) bool {
	for row.Kind() == reflect.Pointer || row.Kind() == reflect.Interface {
		if row.IsNil() {
			return false
		}
		row = row.Elem()
	}
	str := func(field string) string {
		f := row.FieldByName(field)
		if f.IsValid() && f.Kind() == reflect.String {
			return f.String()
		}
		return ""
	}
	if id := str("FeatureID"); id != "" && id != featureID {
		return false
	}
	if name == "FeatureDependencies" {
		return str("FromFeatureID") == featureID
	}
	if name == "OperationSteps" {
		return ids[str("OperationID")]
	}
	if name == "Operations" {
		return str("FeatureID") == featureID || str("FeatureID") == "" && ids[str("IntegrationID")] && allOwnedIntegrations(row.FieldByName("IntegrationIDs"), ids)
	}
	if name == "Gates" {
		return str("FeatureID") == featureID
	}
	if name == "Checks" {
		return str("FeatureID") == featureID || ids[str("GateID")]
	}
	if name == "Results" {
		return str("FeatureID") == featureID || ids[str("CheckID")]
	}
	if name == "Findings" {
		return str("FeatureID") == featureID || ids[str("ResultID")]
	}
	for _, field := range []string{"FeatureID", "IntegrationID"} {
		if str(field) == featureID || ids[str(field)] {
			return true
		}
	}
	return false
}

func allOwnedIntegrations(v reflect.Value, ids map[string]bool) bool {
	if !v.IsValid() || v.Kind() != reflect.Slice || v.Len() == 0 {
		return false
	}
	for i := 0; i < v.Len(); i++ {
		if !ids[v.Index(i).String()] {
			return false
		}
	}
	return true
}

func hasForeignIntegration(integrations []string, owned map[string]bool) bool {
	for _, id := range integrations {
		if !owned[id] {
			return true
		}
	}
	return false
}

// planRepositories lists the repositories which the moved records name and those
// which only keep merge requests linked. The records need theirs in the target;
// for the others the move only warns.
func planRepositories(plan *moveFeaturePlan, st *domain.State, history *historyLinker, linked map[*domain.MergeRequestObservation]string, attach bool) {
	repoIDs := map[string]bool{}
	collectMoveRepositoryIDs(reflect.ValueOf(plan.feature), repoIDs, "")
	for _, repositoryID := range plan.feature.Repositories {
		repoIDs[repositoryID] = true
	}
	for name, indexes := range plan.owned {
		rows := reflect.ValueOf(*st).FieldByName(name)
		for i := range indexes {
			collectMoveRepositoryIDs(rows.Index(i), repoIDs, "")
		}
	}
	linkedRepositories := map[string]bool{}
	for mr, rule := range linked {
		if rule != "manual" && !history.repoProducts[mr.RegisteredRepositoryID][plan.target.ID] {
			linkedRepositories[mr.RegisteredRepositoryID] = true
		}
	}
	registered := historyRepositoryIDs(st)
	bindings := map[string]domain.RepositoryBinding{}
	for _, b := range currentRepositoryBindings(st) {
		bindings[b.RepositoryID] = b
	}
	seen := map[string]bool{}
	for _, source := range st.Repositories {
		linksOnly := !repoIDs[source.ID]
		if source.ProductID != plan.source.ID || linksOnly && (source.DetachedAt != nil || !linkedRepositories[registered[source.ID]]) {
			continue
		}
		seen[source.ID] = true
		rid := history.repoIDs[source.ID]
		if rid == "" {
			rid = registered[source.ID]
		}
		if rid == "" {
			rid = source.RegisteredRepositoryID
		}
		if rid == "" {
			rid = source.ID
		}
		if registeredRepositoryByID(st, rid) == nil {
			plan.result.Repositories = append(plan.result.Repositories, domain.MoveFeatureRepository{ID: rid, Name: rid, Status: "missing"})
			continue
		}
		if repositoryByID(st, source.ID) == nil {
			plan.result.Repositories = append(plan.result.Repositories, domain.MoveFeatureRepository{ID: rid, Name: source.Name, Status: "missing"})
			continue
		}
		var target *domain.Repository
		for i := range st.Repositories {
			x := &st.Repositories[i]
			tr := registered[x.ID]
			if tr == "" {
				tr = x.RegisteredRepositoryID
			}
			if tr == "" {
				tr = x.ID
			}
			if x.ProductID == plan.target.ID && tr == rid {
				target = x
				break
			}
		}
		if target != nil && target.DetachedAt == nil {
			plan.repoMap[source.ID] = target.ID
			plan.result.Repositories = append(plan.result.Repositories, domain.MoveFeatureRepository{ID: rid, Name: source.Name, Status: "kept"})
			continue
		}
		status := "missing"
		if attach {
			status = "to_attach"
		} else if linksOnly {
			status = "links_lost"
		}
		plan.result.Repositories = append(plan.result.Repositories, domain.MoveFeatureRepository{ID: rid, Name: source.Name, Status: status})
		if attach {
			binding, ok := bindings[source.ID]
			if !ok {
				plan.result.BlockedBy = append(plan.result.BlockedBy, domain.MoveFeatureCollection{Kind: "Repositories", Count: 1})
				continue
			}
			conn := connection(st, binding.ConnectionID)
			if conn == nil || !conn.Connected {
				plan.result.BlockedBy = append(plan.result.BlockedBy, domain.MoveFeatureCollection{Kind: "Repositories", Count: 1})
				continue
			}
			plan.attach = append(plan.attach, source)
		}
	}
	for repositoryID := range repoIDs {
		if !seen[repositoryID] {
			plan.result.Repositories = append(plan.result.Repositories, domain.MoveFeatureRepository{ID: repositoryID, Name: repositoryID, Status: "missing"})
		}
	}
	slices.SortFunc(plan.result.Repositories, func(a, b domain.MoveFeatureRepository) int {
		if n := strings.Compare(a.Name, b.Name); n != 0 {
			return n
		}
		return strings.Compare(a.ID, b.ID)
	})
}

func collectMoveRepositoryIDs(v reflect.Value, ids map[string]bool, field string) {
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return
		}
		v = v.Elem()
	}
	switch v.Kind() {
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			f := v.Field(i)
			name := strings.ToLower(v.Type().Field(i).Name)
			if f.Kind() == reflect.String && name == "repositoryid" && f.String() != "" {
				ids[f.String()] = true
			}
			if name == "repositories" && f.Kind() == reflect.Slice {
				for j := 0; j < f.Len(); j++ {
					if f.Index(j).Kind() == reflect.String {
						ids[f.Index(j).String()] = true
					}
				}
			}
			collectMoveRepositoryIDs(f, ids, name)
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			collectMoveRepositoryIDs(v.Index(i), ids, field)
		}
	}
}

func rewriteMoveFields(v reflect.Value, fromProduct, toProduct string, repoIDs map[string]string) {
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return
		}
		v = v.Elem()
	}
	switch v.Kind() {
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			f := v.Field(i)
			name := strings.ToLower(v.Type().Field(i).Name)
			if f.CanSet() && f.Kind() == reflect.String {
				if name == "productid" && f.String() == fromProduct {
					f.SetString(toProduct)
					continue
				}
				if strings.Contains(name, "repositoryid") && name != "registeredrepositoryid" && repoIDs[f.String()] != "" {
					f.SetString(repoIDs[f.String()])
					continue
				}
			}
			if f.CanSet() && f.Kind() == reflect.Slice && name == "repositories" && f.Type().Elem().Kind() == reflect.String {
				for j := 0; j < f.Len(); j++ {
					if to := repoIDs[f.Index(j).String()]; to != "" {
						f.Index(j).SetString(to)
					}
				}
			}
			if f.Kind() == reflect.Slice || f.Kind() == reflect.Array || f.Kind() == reflect.Struct || f.Kind() == reflect.Pointer || f.Kind() == reflect.Interface {
				rewriteMoveFields(f, fromProduct, toProduct, repoIDs)
			}
		}
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			rewriteMoveFields(v.Index(i), fromProduct, toProduct, repoIDs)
		}
	}
}

func planMoveFeatureCommand(st *domain.State, c domain.Command) (any, error) {
	var in domain.MoveFeatureRequest
	if err := decode(c.Data, &in); err != nil {
		return nil, err
	}
	plan, err := planMoveFeature(*st, c.FeatureID, c.ProductID, in.AttachRepositories)
	if err != nil {
		return nil, err
	}
	return plan.result, nil
}

func (s *Service) applyMoveFeature(st *domain.State, c domain.Command, m domain.Meta) (any, domain.Meta, error) {
	var in domain.MoveFeatureRequest
	if err := decode(c.Data, &in); err != nil {
		return nil, m, err
	}
	plan, err := planMoveFeature(*st, c.FeatureID, c.ProductID, in.AttachRepositories)
	if err != nil {
		return nil, m, err
	}
	if plan.feature.ProductID == plan.target.ID {
		m.ProductID = ""
		return plan.result, m, nil
	}
	if len(plan.result.BlockedBy) > 0 {
		return plan.result, m, invalid("feature move blocked by %v", plan.result.BlockedBy)
	}
	for _, r := range plan.result.Repositories {
		if r.Status == "missing" {
			return nil, m, invalid("repository attachment missing: %s", r.ID)
		}
	}
	if len(plan.attach) > 0 && !in.AttachRepositories {
		return nil, m, invalid("repository attachment missing: %s", plan.attach[0].Name)
	}
	repoMap := plan.repoMap
	for _, src := range plan.attach {
		binding := repositoryBinding(st, src.ID)
		if binding == nil {
			return nil, m, invalid("repository attachment missing: %s", src.Name)
		}
		cmd := domain.Command{Action: "import_repository", Actor: c.Actor, ProductID: c.ProductID, ID: id(), Data: map[string]any{"connection_id": binding.ConnectionID, "full_name": binding.FullName, "role": src.Role, "default_branch": binding.DefaultBranch, "base_branch": binding.BaseBranch, "url": src.URL, "note": src.Note}}
		attached, _, e := s.applyExternal(st, cmd, meta(cmd))
		if e != nil {
			return nil, m, e
		}
		repoMap[src.ID] = attached.(domain.Repository).ID
	}
	for name, indexes := range plan.owned {
		rows := reflect.ValueOf(st).Elem().FieldByName(name)
		for i := range indexes {
			rewriteMoveFields(rows.Index(i), plan.source.ID, plan.target.ID, repoMap)
		}
	}
	f := feature(st, c.FeatureID)
	rewriteMoveFields(reflect.ValueOf(f).Elem(), plan.source.ID, plan.target.ID, repoMap)
	f.ProductID = plan.target.ID
	if f.Status == "idea" && plan.source.Owner != plan.target.Owner {
		// The open request is addressed to the previous owner, who cannot answer
		// it any more. Withdraw it, so that the new owner can be asked.
		f.Revision++
		supersedeIdeaDecisions(st, f, c.Actor, nowUTC())
	}
	severMovedDecisionLinks(st, f.ID, plan.target.ID, true)
	plan.result.Feature = *f
	for i := range plan.result.Repositories {
		if plan.result.Repositories[i].Status == "to_attach" {
			plan.result.Repositories[i].Status = "attached"
		}
	}
	m.ProductID = plan.target.ID
	m.ID = f.ID
	m.FeatureID = f.ID
	return plan.result, m, nil
}

// severMovedDecisionLinks keeps decision chains within one Product. Preview
// counts the fields that execution will clear without changing the State.
func severMovedDecisionLinks(st *domain.State, featureID, targetID string, apply bool) int {
	byID := make(map[string]*domain.Memory, len(st.Memories))
	for i := range st.Memories {
		if st.Memories[i].Kind == "decision" {
			byID[st.Memories[i].ID] = &st.Memories[i]
		}
	}
	product := func(m *domain.Memory) string {
		if m.FeatureID == featureID {
			return targetID
		}
		return m.ProductID
	}
	count := 0
	for i := range st.Memories {
		m := &st.Memories[i]
		if m.Kind != "decision" {
			continue
		}
		for _, link := range []*string{&m.Replaces, &m.ReplacedBy} {
			other := byID[*link]
			if other == nil || m.FeatureID != featureID && other.FeatureID != featureID || product(m) == product(other) {
				continue
			}
			count++
			if apply {
				*link = ""
			}
		}
	}
	return count
}
