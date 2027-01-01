package application

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"releasecontrol/internal/auth"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugins/delivery"
	"releasecontrol/internal/workspace"
)

func operationFinishedAt(op domain.ExternalOperation) time.Time {
	if op.FinishedAt != nil {
		return *op.FinishedAt
	}
	return op.CreatedAt
}

func observationSeenAt(lastSeen, observed time.Time) time.Time {
	if !lastSeen.IsZero() {
		return lastSeen
	}
	return observed
}

func executionNextAction(in *domain.Integration, ex *domain.IntegrationExecution, events []domain.ExecutionEvent, group *domain.ExecutionGroup) map[string]string {
	current := in.Status
	desired := "ready"
	code, text := "claim", ""
	if ex != nil {
		desired = ex.DesiredState
		if desired == "" {
			desired = "ready"
		}
	}
	if ex == nil || ex.State == "unassigned" || ex.State == "exited_incomplete" || ex.State == "paused" {
		text = fmt.Sprintf("Integration status is %s; desired_state is %s. Call claim_execution to resume work. Use the returned fence for every transition_integration and record_progress; reach desired_state, then call release_execution(outcome=completed).", current, desired)
	} else if ex.State == "completed" || ex.State == "cancelled" {
		code, text = "none", fmt.Sprintf("Integration status is %s; desired_state is %s. No action required.", current, desired)
	} else if ex.State == "blocked" && ex.Reconciliation.Cause == domain.ExecutionCauseBlockerResolved {
		code, text = "resume", fmt.Sprintf("Call next_work as the current assignee to confirm eligibility, then report_execution with state=running and fence=%d.", ex.Fence)
	} else if ex.State == "waiting_external" || ex.State == "blocked" {
		ref := ex.WaitingRef
		if ref == "" {
			ref = ex.BlockerRef
		}
		code, text = "wait", fmt.Sprintf("Integration status is %s; desired_state is %s. Wait for reference %s, then inspect get_execution_group.", current, desired, ref)
	} else if ex.State == "lost" || ex.State == "stalled" {
		code = "resume"
		var delivered string
		for _, ev := range events {
			if ev.IntegrationID == in.ID && ev.Resolution.ResolvedAt == nil && (ev.Type == "execution_lost" || ev.Type == "execution_stalled") {
				for _, ack := range ev.Acknowledgements {
					if ack.Outcome == "delivered" {
						delivered = ev.ID
						break
					}
				}
			}
			if delivered != "" {
				break
			}
		}
		if delivered != "" && group != nil && group.OrchestratorID != ex.OrchestratorID {
			code = "takeover"
			text = fmt.Sprintf("Integration status is %s; desired_state is %s. Replacement orchestrator: call takeover_execution with delivered event id %s. Use the returned fence for every transition_integration and record_progress; reach desired_state, then call release_execution(outcome=completed).", current, desired, delivered)
		} else {
			text = fmt.Sprintf("Integration status is %s; desired_state is %s. You hold fence %d. Call heartbeat_execution(integration_id, fence=%d) to resume, finish the work, then transition_integration to %s (current: %s) with execution_fence=%d and call release_execution(outcome=completed).", current, desired, ex.Fence, ex.Fence, desired, current, ex.Fence)
		}
	} else {
		code = "advance"
		steps := remainingExecutionSteps(current, desired)
		text = fmt.Sprintf("Integration status is %s; desired_state is %s. Remaining transition steps: %s. Transition with execution_fence=%d, then call release_execution(outcome=completed).", current, desired, strings.Join(steps, " -> "), ex.Fence)
	}
	return map[string]string{"code": code, "text": text}
}

func remainingExecutionSteps(current, desired string) []string {
	order := []string{"planned", "working", "implemented", "verifying", "ready", "released"}
	i, j := slices.Index(order, current), slices.Index(order, desired)
	if i < 0 || j < 0 || i >= j {
		return []string{}
	}
	return append([]string(nil), order[i+1:j+1]...)
}

func executionEventPage(items []domain.ExecutionEvent, limit int, dueOnly bool) (any, error) {
	count := min(len(items), limit)
	next := ""
	if dueOnly {
		remaining := domain.MaxExecutionEventPageBytes - len(`{"items":[],"next_cursor":}`) - 1
		for index := range count {
			event := items[index]
			raw, err := json.Marshal(event)
			if err != nil {
				return nil, err
			}
			cursor, _ := json.Marshal(executionEventCursor(event))
			if index == 0 && len(raw)+len(cursor)+1 > remaining {
				event = compactExecutionDelivery(event)
				raw, err = json.Marshal(event)
				if err != nil {
					return nil, err
				}
			}
			if len(raw)+len(cursor)+1 > remaining {
				if index == 0 {
					next = executionEventCursor(event)
				}
				count = index
				break
			}
			items[index] = event
			remaining -= len(raw) + 1
		}
	}
	if count > 0 && count < len(items) {
		next = executionEventCursor(items[count-1])
	}
	return map[string]any{"items": items[:count], "next_cursor": next}, nil
}

func compactExecutionDelivery(event domain.ExecutionEvent) domain.ExecutionEvent {
	bounded := func(value string) string {
		if len(value) > 256 {
			return ""
		}
		return value
	}
	wake := event.WakeTarget
	wake.Kind, wake.SessionRef, wake.TmuxTarget, wake.GroupID = bounded(wake.Kind), bounded(wake.SessionRef), bounded(wake.TmuxTarget), bounded(wake.GroupID)
	wake.Source = bounded(wake.Source)
	compact := domain.ExecutionEvent{
		ID: event.ID, CreatedAt: event.CreatedAt, Type: bounded(event.Type), Cause: domain.ExecutionEventCause(bounded(string(event.Cause))),
		ProductID: bounded(event.ProductID), IntegrationID: bounded(event.IntegrationID),
		WakeTarget: wake, OrchestratorSkill: bounded(event.OrchestratorSkill),
		Delivery: domain.ExecutionEventDelivery{NextAttemptAt: event.Delivery.NextAttemptAt},
	}
	if len(event.QuestionIDs) != 0 {
		if questionID := bounded(event.QuestionIDs[0]); questionID != "" {
			compact.QuestionIDs = []string{questionID}
		}
	}
	if event.GroupIdle != nil {
		payload := *event.GroupIdle
		payload.GroupID = bounded(payload.GroupID)
		payload.Members = slices.Clone(payload.Members[:min(len(payload.Members), domain.MaxExecutionIdlePreview)])
		for index := range payload.Members {
			member := &payload.Members[index]
			member.IntegrationID, member.FeatureID = bounded(member.IntegrationID), ""
			member.State, member.DesiredState, member.NextAction = bounded(member.State), bounded(member.DesiredState), bounded(member.NextAction)
		}
		compact.GroupIdle = &payload
	}
	return compact
}

func executionEventCursor(event domain.ExecutionEvent) string {
	return fmt.Sprintf("%s|%s", event.CreatedAt.UTC().Format(time.RFC3339Nano), event.ID)
}

func (s *Service) Query(ctx context.Context, name, id string) (any, error) {
	if name == "list_supervisor_orchestrators" {
		return s.listSupervisorOrchestrators(ctx, id)
	}
	switch name {
	case "list_questions", "get_question", "get_dependency_graph", "next_work", "status_overview":
		return s.queryWork(ctx, name, id)
	}
	if name == "list_branches" {
		return s.listBranches(ctx, id)
	}
	if name == "test_connection" || name == "discover_repositories" {
		if err := authorize(ctx, "admin", ""); err != nil {
			return nil, err
		}
	}
	authoritative, e := s.readDerivedState(ctx)
	if e != nil {
		return nil, e
	}
	st, e := scopedState(ctx, authoritative)
	if e != nil {
		return nil, e
	}
	freshness, e := s.runtimeFreshness(ctx, &st)
	if e != nil {
		return nil, e
	}
	request := *s
	request.runtimeFreshnessSnapshot = freshness
	s = &request
	switch name {
	case "get_execution_group":
		for _, g := range st.ExecutionGroups {
			if g.ID == id {
				if g.ProductID == "" {
					return nil, invalid("SCOPE_MISMATCH")
				}
				if !groupIdleOwnerVisible(ctx, g.Owner) {
					return nil, fmt.Errorf("%w: NOT_ASSIGNEE", auth.ErrForbidden)
				}
				ownedMembers := func(ids []string) []string {
					return slices.DeleteFunc(slices.Clone(ids), func(iid string) bool {
						in := integration(&st, iid)
						return in == nil || in.ProductID != g.ProductID || in.Assignee != g.Owner
					})
				}
				g.MemberIntegrationIDs = ownedMembers(g.MemberIntegrationIDs)
				g.Revisions = slices.Clone(g.Revisions)
				for index := range g.Revisions {
					g.Revisions[index].MemberIntegrationIDs = ownedMembers(g.Revisions[index].MemberIntegrationIDs)
				}
				members := []map[string]any{}
				for _, iid := range g.MemberIntegrationIDs {
					in := integration(&st, iid)
					if in == nil {
						continue
					}
					var ex *domain.IntegrationExecution
					for j := range st.IntegrationExecutions {
						if st.IntegrationExecutions[j].IntegrationID == iid {
							ex = &st.IntegrationExecutions[j]
						}
					}
					next := executionNextAction(in, ex, st.ExecutionEvents, &g)
					effectiveTimeout, timeoutSource := 900, "global"
					if ex != nil {
						global := 900
						if s.executionDefaults != nil {
							global = s.executionDefaults.StalledTimeout
						}
						effectiveTimeout, timeoutSource = effectiveStalledTimeout(&st, ex, global)
					}
					openEvents := []domain.ExecutionEvent{}
					for _, ev := range st.ExecutionEvents {
						if ev.IntegrationID == iid && ev.Resolution.ResolvedAt == nil {
							openEvents = append(openEvents, ev)
						}
					}
					members = append(members, map[string]any{"integration": in, "execution": ex, "open_events": openEvents, "effective_stalled_timeout_seconds": effectiveTimeout, "stalled_timeout_source": timeoutSource, "desired_state": func() string {
						if ex != nil {
							return ex.DesiredState
						}
						return ""
					}(), "action_required": ex != nil && ex.Reconciliation.ActionRequired, "reason": func() string {
						if ex != nil {
							return ex.Reconciliation.Reason
						}
						return ""
					}(), "next_action": next})
				}
				return map[string]any{"group": g, "members": members, "idle_evaluation": groupIdleStatus(&st, g, time.Now().UTC())}, nil
			}
		}
		return nil, missing("execution_group", id)
	case "list_execution_events":
		var options struct {
			Cursor         string `json:"cursor"`
			Type           string `json:"type"`
			Limit          int    `json:"limit"`
			UnresolvedOnly bool   `json:"unresolved_only"`
			DueOnly        bool   `json:"due_only"`
		}
		productID := id
		if strings.HasPrefix(id, "{") {
			var envelope struct {
				ProductID      string `json:"product_id"`
				Cursor         string `json:"cursor"`
				Type           string `json:"type"`
				Limit          int    `json:"limit"`
				UnresolvedOnly bool   `json:"unresolved_only"`
				DueOnly        bool   `json:"due_only"`
			}
			if err := json.Unmarshal([]byte(id), &envelope); err != nil {
				return nil, invalid("invalid event query")
			}
			productID = envelope.ProductID
			options.Cursor = envelope.Cursor
			options.Type = envelope.Type
			options.Limit = envelope.Limit
			options.UnresolvedOnly = envelope.UnresolvedOnly
			options.DueOnly = envelope.DueOnly
		}
		if !productExists(&st, productID) {
			return nil, missing("product", productID)
		}
		if options.Limit < 0 || options.Limit > 100 {
			return nil, invalid("limit must be between 1 and 100")
		}
		if options.Limit == 0 {
			options.Limit = 100
		}
		items := []domain.ExecutionEvent{}
		product := productByID(st, productID)
		now := time.Now().UTC()
		var cursorTime time.Time
		var cursorID string
		if options.Cursor != "" {
			var ok bool
			cursorTime, cursorID, ok = parseExecutionEventCursor(options.Cursor)
			if !ok {
				return nil, invalid("invalid cursor")
			}
		}
		for _, ev := range st.ExecutionEvents {
			if ev.ProductID != productID {
				continue
			}
			if options.Type != "" && ev.Type != options.Type {
				continue
			}
			if !executionEventVisibleTo(ctx, &st, ev) {
				continue
			}
			if options.UnresolvedOnly && ev.Resolution.ResolvedAt != nil {
				continue
			}
			if options.Cursor != "" && (ev.CreatedAt.Before(cursorTime) || ev.CreatedAt.Equal(cursorTime) && ev.ID <= cursorID) {
				continue
			}
			if options.DueOnly && (ev.Resolution.ResolvedAt != nil || ev.Delivery.Terminal || now.Before(ev.Delivery.NextAttemptAt) || !groupWakeCurrent(&authoritative, ev) || (domain.IsGroupIdleEvent(ev.Type) && !groupIdleEventCurrent(&authoritative, ev, now))) {
				continue
			}
			ev.OrchestratorSkill = ""
			ev.GroupIdleEpisode = ""
			if product != nil && product.AgentRoles != nil {
				ev.OrchestratorSkill = product.AgentRoles.OrchestratorSkill
			}
			items = append(items, ev)
		}
		sort.Slice(items, func(i, j int) bool {
			if items[i].CreatedAt.Equal(items[j].CreatedAt) {
				return items[i].ID < items[j].ID
			}
			return items[i].CreatedAt.Before(items[j].CreatedAt)
		})
		return executionEventPage(items, options.Limit, options.DueOnly)
	case "list_executions":
		if !productExists(&st, id) {
			return nil, missing("product", id)
		}
		items := []domain.IntegrationExecution{}
		for _, ex := range st.IntegrationExecutions {
			if ex.ProductID == id {
				items = append(items, ex)
			}
		}
		return items, nil
	case "get_intelligence_task":
		return s.intelligenceQuery(&st, id)
	case "get_feature_graph":
		graph, err := featureGraphForContext(ctx, st, id)
		if err != nil {
			return nil, err
		}
		for i := range graph.Deployments {
			for j := range graph.Deployments[i].RuntimeObservations {
				r := &graph.Deployments[i].RuntimeObservations[j]
				r.ObservedAt = domain.RuntimeObservedAt(r.RuntimeObservation, freshness)
			}
		}
		return graph, nil
	case "get_artifact_retention":
		if !productExists(&st, id) {
			return nil, missing("product", id)
		}
		return s.evaluateRetention(st, id, time.Now().UTC(), freshness), nil
	case "get_product_configuration":
		return productConfiguration(st, id)
	case "test_connection", "discover_repositories":
		c := connection(&st, id)
		if c == nil {
			return nil, missing("connection", id)
		}
		if pluginValue, kind, ok := s.pluginForConnectionKind(c.Config.ProviderKind); ok {
			if err := s.pluginOffError(&authoritative, pluginValue, ""); err != nil {
				return nil, err
			}
			if name == "discover_repositories" {
				return nil, invalid("repository discovery is unsupported for %s", pluginValue.Title)
			}
			if kind.Client == nil {
				return nil, invalid("%s provider not configured", pluginValue.Title)
			}
			err := kind.Client.TestConnection(ctx, c.Config)
			now := time.Now().UTC()
			saveErr := s.store.Update(ctx, func(current *domain.State) error {
				if e := s.pluginOffError(current, pluginValue, ""); e != nil {
					return e
				}
				v := connection(current, id)
				if v == nil {
					return missing("connection", id)
				}
				v.Connected = err == nil
				v.LastTestedAt = &now
				v.LastError = ""
				if err != nil {
					v.LastError = err.Error()
				}
				return nil
			})
			if saveErr != nil {
				return nil, saveErr
			}
			if err != nil {
				return nil, invalid("connection test: %s", err)
			}
			return map[string]any{"ok": true, "connection_id": id}, nil
		}
		provider := s.providerFor(c.Config)
		if provider == nil {
			return nil, invalid("external provider not configured")
		}
		if name == "test_connection" {
			err := provider.TestConnection(ctx, c.Config)
			now := time.Now().UTC()
			saveErr := s.store.Update(ctx, func(current *domain.State) error {
				v := connection(current, id)
				if v == nil {
					return missing("connection", id)
				}
				v.Connected = err == nil
				v.LastTestedAt = &now
				v.LastError = ""
				if err != nil {
					v.LastError = err.Error()
				}
				return nil
			})
			if saveErr != nil {
				return nil, saveErr
			}
			if err != nil {
				return nil, invalid("connection test: %s", err)
			}
			return map[string]any{"ok": true, "connection_id": id}, nil
		}
		repos, err := provider.DiscoverRepositories(ctx, c.Config)
		if err != nil {
			return nil, invalid("repository discovery: %s", err)
		}
		now := time.Now().UTC()
		err = s.store.Update(ctx, func(current *domain.State) error {
			v := connection(current, id)
			if v == nil {
				return missing("connection", id)
			}
			v.RepositoryCount = len(repos)
			v.Connected = true
			v.LastTestedAt = &now
			v.LastError = ""
			for _, info := range repos {
				if workspace.CloneURLHasCredentials(info.URL) {
					return invalid("discovered repository clone URL contains credentials, query parameters or a fragment")
				}
				registered := registeredRepositoryIdentity(current, id, info.FullName, info.ID)
				if registered == nil {
					current.RegisteredRepositories = append(current.RegisteredRepositories, domain.RegisteredRepository{Meta: domain.Meta{ID: generateRegistryID(), Actor: attributedActor(ctx, "discovery"), CreatedAt: now, UpdatedAt: now}, ConnectionID: id})
					registered = &current.RegisteredRepositories[len(current.RegisteredRepositories)-1]
				}
				kind := v.Config.ProviderKind
				if kind == "" {
					kind = "github"
				}
				baseURL := strings.TrimRight(v.Config.APIURL, "/")
				if registered.ProviderKind != "" && (registered.ProviderKind != kind || registered.BaseURL != baseURL || registered.ProviderRepositoryID != info.ID || registered.FullName != info.FullName || registered.ConnectionRef != id || registered.URL != info.URL) {
					previous := domain.RepositoryLocation{ProviderKind: registered.ProviderKind, BaseURL: registered.BaseURL, ProviderProjectID: registered.ProviderRepositoryID, Path: registered.FullName, ConnectionRef: registered.ConnectionRef, URL: registered.URL, VerifiedAt: registered.ObservedAt}
					if registered.CurrentLocation != nil {
						previous = *registered.CurrentLocation
					}
					previous.RetiredAt = &now
					registered.LocationHistory = append(registered.LocationHistory, previous)
				}
				associateRegistryConnection(registered, v)
				registered.ProviderRepositoryID = info.ID
				registered.FullName = info.FullName
				registered.DefaultBranch = info.DefaultBranch
				registered.URL = info.URL
				registered.Private = info.Private
				registered.ObservedAt = now
				registered.ProviderKind, registered.BaseURL, registered.ConnectionRef = kind, baseURL, id
				registered.CurrentLocation = &domain.RepositoryLocation{ProviderKind: kind, BaseURL: baseURL, ProviderProjectID: info.ID, Path: info.FullName, ConnectionRef: id, URL: info.URL, VerifiedAt: now}
				registered.UpdatedAt = now
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		return repos, nil

	case "get_integration_context":
		in := integration(&st, id)
		if in == nil {
			return nil, missing("integration", id)
		}
		featureContext, e := s.resumeFromState(ctx, st, in.FeatureID, usualProducts(&authoritative))
		if e != nil {
			return nil, e
		}
		out := map[string]any{"integration": in, "feature_context": featureContext}
		addDeliveryContext(out, st, in.FeatureID, id)
		out["external_context"] = externalContext(&st, in.FeatureID, id)
		return out, nil
	case "get_integration_git":
		in := integration(&st, id)
		if in == nil {
			return nil, missing("integration", id)
		}
		obs := []domain.GitObservation{}
		revisions := []domain.IntegrationRevision{}
		for _, o := range st.GitObservations {
			if o.IntegrationID == id {
				obs = append(obs, o)
			}
		}
		for _, r := range st.IntegrationRevisions {
			if r.IntegrationID == id {
				revisions = append(revisions, r)
			}
		}
		prs := []GraphPullRequest{}
		graph, err := featureGraphForContext(ctx, st, in.FeatureID)
		if err != nil {
			return nil, err
		}
		for _, repository := range graph.Repositories {
			for _, pr := range repository.PullRequests {
				if graphContains(pr.IntegrationIDs, id) {
					prs = append(prs, pr)
				}
			}
		}
		type mergeRequestKey struct {
			repositoryID string
			providerBase string
			iid          int
		}
		latestMR := map[mergeRequestKey]domain.MergeRequestObservation{}
		latestMRRank := map[mergeRequestKey]int{}
		for _, mr := range st.MergeRequestObservations {
			if mr.IntegrationID != id {
				continue
			}
			repositoryID := mr.RegisteredRepositoryID
			if repositoryID == "" {
				repositoryID = mr.RepositoryID
			}
			key := mergeRequestKey{repositoryID, mr.ProviderBaseURL, mr.IID}
			old, ok := latestMR[key]
			rank := snapshotConnectionRank(&st, mr.RepositoryID, mr.ConnectionRef)
			if !ok || rank > latestMRRank[key] || rank == latestMRRank[key] && !snapshotSeenAt(mr.LastSeenAt, mr.ObservedAt).Before(snapshotSeenAt(old.LastSeenAt, old.ObservedAt)) {
				latestMR[key] = mr
				latestMRRank[key] = rank
			}
		}
		mergeRequests := make([]domain.MergeRequestObservation, 0, len(latestMR))
		for _, mr := range latestMR {
			mergeRequests = append(mergeRequests, mr)
		}
		sort.Slice(mergeRequests, func(i, j int) bool {
			iSeen, jSeen := observationSeenAt(mergeRequests[i].LastSeenAt, mergeRequests[i].ObservedAt), observationSeenAt(mergeRequests[j].LastSeenAt, mergeRequests[j].ObservedAt)
			if iSeen.Equal(jSeen) {
				return mergeRequests[i].ObservedAt.After(mergeRequests[j].ObservedAt)
			}
			return iSeen.After(jSeen)
		})
		if len(mergeRequests) > 50 {
			mergeRequests = mergeRequests[:50]
		}
		type commitStatusKey struct {
			repositoryID string
			providerBase string
			sha          string
		}
		latestStatus := map[commitStatusKey]domain.CommitStatusObservation{}
		latestStatusRank := map[commitStatusKey]int{}
		for _, status := range st.CommitStatusObservations {
			if status.IntegrationID != id {
				continue
			}
			repositoryID := status.RegisteredRepositoryID
			if repositoryID == "" {
				repositoryID = status.RepositoryID
			}
			key := commitStatusKey{repositoryID, status.ProviderBaseURL, status.SHA}
			old, ok := latestStatus[key]
			rank := snapshotConnectionRank(&st, status.RepositoryID, status.ConnectionRef)
			if !ok || rank > latestStatusRank[key] || rank == latestStatusRank[key] && !snapshotSeenAt(status.LastSeenAt, status.ObservedAt).Before(snapshotSeenAt(old.LastSeenAt, old.ObservedAt)) {
				latestStatus[key] = status
				latestStatusRank[key] = rank
			}
		}
		statuses := make([]GitCommitStatusProjection, 0, len(latestStatus))
		for _, status := range latestStatus {
			statuses = append(statuses, projectCommitStatus(status, time.Now()))
		}
		sort.Slice(statuses, func(i, j int) bool {
			iSeen, jSeen := observationSeenAt(statuses[i].LastSeenAt, statuses[i].ObservedAt), observationSeenAt(statuses[j].LastSeenAt, statuses[j].ObservedAt)
			if iSeen.Equal(jSeen) {
				return statuses[i].ObservedAt.After(statuses[j].ObservedAt)
			}
			return iSeen.After(jSeen)
		})
		if len(statuses) > 50 {
			statuses = statuses[:50]
		}
		return map[string]any{"integration_id": id, "branches": in.Branches, "commits": in.Commits, "revisions": revisions, "observations": obs, "pull_requests": prs, "merge_requests": mergeRequests, "commit_statuses": statuses}, nil
	case "get_unlinked_git_commits":
		if !productExists(&st, id) {
			return nil, missing("product", id)
		}
		return unlinkedGitCommits(st, id, usualProducts(&authoritative)), nil
	case "get_environment_state":
		env := environmentByID(&st, id)
		if env == nil {
			return nil, missing("environment", id)
		}
		bindings := []domain.EnvironmentBinding{}
		operations := []domain.ExternalOperation{}
		for _, b := range st.EnvironmentBindings {
			if b.EnvironmentID == id {
				bindings = append(bindings, b)
			}
		}
		for _, op := range st.Operations {
			if op.EnvironmentID == id {
				operations = append(operations, op)
			}
		}
		observations := []domain.RuntimeObservation{}
		for _, r := range st.RuntimeObservations {
			if r.EnvironmentID == id {
				observations = append(observations, r)
			}
		}
		snapshots := []domain.RuntimeSnapshot{}
		for _, v := range st.RuntimeSnapshots {
			if v.EnvironmentID == id && v.ProductID == env.ProductID {
				snapshots = append(snapshots, v)
			}
		}
		argoHistory := []domain.ArgoCDSyncEvent{}
		for _, event := range st.ArgoCDSyncEvents {
			if event.EnvironmentID == id && event.ProductID == env.ProductID {
				argoHistory = append(argoHistory, event)
			}
		}
		sort.Slice(argoHistory, func(i, j int) bool {
			if !argoHistory[i].DeployedAt.Equal(argoHistory[j].DeployedAt) {
				return argoHistory[i].DeployedAt.After(argoHistory[j].DeployedAt)
			}
			return argoHistory[i].HistoryID > argoHistory[j].HistoryID
		})
		argoHistoryTruncated := len(argoHistory) > 50
		if argoHistoryTruncated {
			argoHistory = argoHistory[:50]
		}
		out := s.candidateRuntimeState(&st, id, "")
		for k, v := range s.restorationQuery(&st, id) {
			out[k] = v
		}
		for k, v := range s.baselineQuery(&st, id) {
			out[k] = v
		}
		for k, v := range map[string]any{"dev_reservation": ReservationState(&st, id), "runtime_targets": s.runtimeTargets(env.ProductID, id), "runtime_snapshots": snapshots, "argocd_sync_history": argoHistory, "argocd_sync_history_truncated": argoHistoryTruncated, "environment": env, "bindings": bindings, "operations": operations, "desired_composition": compositionByID(&st, env.DesiredCompositionID), "runtime_observations": observationViews(observations, freshness), "reconciliation": "Runtime evidence is recorded by the configured read-only Flux, Argo CD, Kubernetes observer or an external executor. Inspect each observation actor, timestamp and details; only exact matching healthy commit/digest evidence confirms reconciliation."} {
			out[k] = v
		}
		return out, nil
	case "get_worker_job":
		j := workerJob(&st, id)
		if j == nil {
			return nil, missing("worker job", id)
		}
		attempts := []domain.WorkerAttempt{}
		for _, a := range st.WorkerAttempts {
			if a.JobID == j.ID {
				attempts = append(attempts, a)
			}
		}
		return map[string]any{"job": j, "attempts": attempts}, nil
	case "get_operation":
		for _, op := range st.Operations {
			if op.ID == id {
				steps := []domain.OperationStep{}
				for _, step := range st.OperationSteps {
					if step.OperationID == id {
						steps = append(steps, step)
					}
				}
				children := []domain.ExternalOperation{}
				for _, child := range st.Operations {
					if child.ParentID == id {
						children = append(children, child)
					}
				}
				contexts := map[string]any{}
				for _, iid := range op.IntegrationIDs {
					in := integration(&st, iid)
					if in == nil {
						continue
					}
					if _, found := contexts[in.FeatureID]; !found {
						value, err := s.Resume(ctx, in.FeatureID)
						if err != nil {
							return nil, err
						}
						contexts[in.FeatureID] = value
					}
				}
				activationID := ""
				if op.Kind == devActivationKind {
					activationID = op.ID
				}
				if op.Kind == devRuntimeKind {
					activationID = op.ParentID
				}
				out := s.candidateRuntimeState(&st, op.EnvironmentID, activationID)
				for k, v := range s.restorationQuery(&st, op.EnvironmentID) {
					out[k] = v
				}
				for k, v := range s.baselineQuery(&st, op.EnvironmentID) {
					out[k] = v
				}
				for k, v := range map[string]any{"runtime_observations": observationViews(operationObservations(&st, op.ID), freshness), "operation": op, "steps": steps, "children": children, "feature_contexts": contexts, "dev_reservation": ReservationState(&st, op.EnvironmentID)} {
					out[k] = v
				}
				if action := operationConflictAction(&st, op, time.Now().UTC()); action != nil {
					out["agent_action"] = action
				} else if action := operationBuildFailureAction(&st, op, time.Now().UTC()); action != nil {
					out["agent_action"] = action
				}
				return out, nil
			}
		}
		return nil, missing("operation", id)
	case "list_attention":
		if !productExists(&st, id) {
			return nil, missing("product", id)
		}
		builds, deliveryOn := s.Enabled(&st, "builds", id), s.Enabled(&st, "delivery", id)
		items := []map[string]any{}
		if builds {
			items = retentionAttentionReport(s.evaluateRetention(st, id, time.Now().UTC(), freshness))
		}
		for _, question := range st.Memories {
			if question.ProductID == id && question.Kind == "question" && question.Status == "open" && question.Question != nil && workUserMatches(ctx, question.Question.AddressedTo) {
				items = append(items, map[string]any{"id": "question:" + question.ID, "question_id": question.ID, "feature_id": question.FeatureID, "code": "OPEN_QUESTION", "text": question.Title})
			}
		}
		for i := range st.Integrations {
			in := &st.Integrations[i]
			if in.ProductID == id && in.Assignee != "" && !executionVisibleTo(ctx, in) {
				items = append(items, map[string]any{"id": "integration:" + in.ID, "integration_id": in.ID, "code": "none", "text": "assigned to " + in.Assignee})
			}
		}
		var secretWarnings []map[string]any
		var secretRefreshFailures map[string]bool
		if err := s.view(ctx, func(raw *domain.State) error {
			if err := requireProductRead(ctx, raw, id); err != nil {
				return err
			}
			secretWarnings = connectionSecretWarnings(raw, id)
			secretRefreshFailures = connectionSecretRefreshFailures(raw, id, secretWarnings)
			return nil
		}); err != nil {
			return nil, err
		}
		items = append(items, secretWarnings...)
		items = append(items, unlinkedGitCommitAttention(unlinkedGitCommits(st, id, usualProducts(&authoritative)))...)
		if builds {
			items = append(items, buildReconciliationAttention(st, id, time.Now().UTC())...)
		}
		for _, ex := range st.IntegrationExecutions {
			if ex.ProductID == id && ex.Reconciliation.Enabled && ex.Reconciliation.ActionRequired && executionVisibleTo(ctx, integration(&st, ex.IntegrationID)) {
				items = append(items, map[string]any{"id": "execution:" + ex.IntegrationID, "integration_id": ex.IntegrationID, "reason": ex.Reconciliation.Reason, "state": ex.State, "generation": ex.Reconciliation.Generation})
			}
		}
		_, _, escalationThreshold := executionNotifyConfig(s)
		for _, ev := range st.ExecutionEvents {
			if ev.ProductID == id && ev.Resolution.ResolvedAt == nil && executionEventVisibleTo(ctx, &st, ev) && (ev.EscalationRequired || ev.Delivery.Attempts >= escalationThreshold) {
				items = append(items, map[string]any{"id": "execution-event:" + ev.ID, "execution_event_id": ev.ID, "integration_id": ev.IntegrationID, "reason": "EXECUTION_EVENT_ESCALATION_REQUIRED", "type": ev.Type, "attempts": ev.Delivery.Attempts})
			}
		}
		if deliveryOn && s.builds != nil {
			items = append(items, deploymentReconciliationAttention(st, id, time.Now().UTC(), time.Duration(s.builds.config.StaleTimeoutSeconds())*time.Second)...)
		}
		if builds {
			items = append(items, buildCIAttention(st, id)...)
			items = append(items, mainCIAttention(st, id)...)
		}
		for _, finding := range st.Findings {
			if finding.ProductID == id && finding.Status == "open" && finding.ReviewSource != nil {
				integrationID := ""
				if len(finding.IntegrationIDs) > 0 {
					integrationID = finding.IntegrationIDs[0]
				}
				items = append(items, map[string]any{"id": finding.ID, "reason": "CODE_REVIEW_FINDING", "detail": finding.Body, "feature_id": finding.FeatureID, "integration_ids": finding.IntegrationIDs, "integration_id": integrationID, "priority": finding.ReviewSource.Priority, "url": finding.ReviewSource.Comment.URL})
			}
		}
		type refreshFailures struct {
			latest domain.ExternalOperation
			count  int
		}
		refreshLatest := map[string]refreshFailures{}
		refreshSuccess := map[string]time.Time{}
		// A scan that read only some branches does not prove the failure is gone.
		partialScans := map[string]bool{}
		for _, step := range st.OperationSteps {
			for _, key := range []string{"failed_branches", "remaining_branches"} {
				if count := step.Evidence[key]; count != "" && count != "0" {
					partialScans[step.OperationID] = true
				}
			}
		}
		refreshKey := func(op domain.ExternalOperation) string {
			scope := op.IntegrationID
			if op.Kind == "REFRESH_REPOSITORY_GIT" {
				scope = op.RepositoryID
			}
			return op.Kind + "/" + scope
		}
		for _, op := range st.Operations {
			if op.ProductID != id || op.Status != "SUCCEEDED" || op.FinishedAt == nil {
				continue
			}
			if partialScans[op.ID] {
				continue
			}
			switch op.Kind {
			case "REFRESH_GIT", "REFRESH_REPOSITORY_GIT":
				key := refreshKey(op)
				if op.FinishedAt.After(refreshSuccess[key]) {
					refreshSuccess[key] = *op.FinishedAt
				}
			}
		}
		for _, op := range st.Operations {
			if op.ProductID != id || op.Status != "FAILED" || op.Kind != "REFRESH_REPOSITORY_GIT" {
				continue
			}
			key := refreshKey(op)
			if refreshSuccess[key].After(operationFinishedAt(op)) {
				continue
			}
			entry := refreshLatest[key]
			entry.count++
			if entry.count == 1 || op.CreatedAt.After(entry.latest.CreatedAt) {
				entry.latest = op
			}
			refreshLatest[key] = entry
		}
		for _, op := range st.Operations {
			if (!deliveryOn && (delivery.OperationKind(op.Kind) || domain.IsRestorationOperation(op))) || (!builds && (op.Kind == domain.WorkerOperationKind || op.Kind == domain.RegistryObserveOperationKind || op.Kind == "CHECK_PUBLICATION")) {
				continue
			}
			if op.Kind == "REFRESH_REPOSITORY_GIT" {
				entry := refreshLatest[refreshKey(op)]
				if entry.count == 0 || entry.latest.ID != op.ID || entry.latest.ProductID != id || refreshSuccess[refreshKey(op)].After(operationFinishedAt(op)) {
					continue
				}
			}
			if secretRefreshFailures[op.ID] {
				continue
			}
			if op.ProductID == id && (op.Status == "FAILED" || op.DeploymentState == "GITOPS_APPLIED") {
				if op.Kind == "REFRESH_GIT" && op.Status == "FAILED" {
					// A feature branch commonly disappears after its PR is merged.
					// Keep that observation in audit history, but do not turn the
					// expected 404 into an actionable attention item.
					if isDeletedBranchObservation(op.Detail) {
						continue
					}
					if refreshSuccess[refreshKey(op)].After(operationFinishedAt(op)) {
						continue
					}
				}
				reason := "OPERATION_FAILED"
				if op.Kind == "DEPLOY" || op.Kind == "RELEASE_CANDIDATE" || op.Kind == "RELEASE_PROMOTION" || op.Kind == devActivationKind {
					reason = "DEPLOY_FAILED"
				}
				if op.Kind == "CHECK_PUBLICATION" {
					reason = "CHECK_PUBLICATION_RECONCILIATION_REQUIRED"
				}
				if op.Kind == "REFRESH_GIT" || op.Kind == "REFRESH_REPOSITORY_GIT" {
					reason = "GIT_SYNC_FAILED"
				}
				if op.Kind == "REFRESH_RUNTIME" {
					reason = "RUNTIME_REFRESH_FAILED"
				}
				if op.Kind == "COMPOSE" {
					reason = "COMPOSITION_FAILED"
				}
				if op.Phase == "BUILD_LOOKUP" || op.Phase == "DISPATCH" {
					reason = "BUILD_FAILED"
				}
				if op.Phase == "COMPOSE_SOURCE" {
					for _, source := range op.Sources {
						if source.Result != nil && source.Result.Conflict {
							reason = "MERGE_CONFLICT"
						}
					}
				}
				if op.Phase == "INSPECT" {
					reason = "ARTIFACT_MISSING"
				}
				if op.DeploymentState == "GITOPS_APPLIED" {
					latest := latestRuntimeTargets(st.RuntimeObservations, op.ID)
					observed := len(latest) > 0
					for _, r := range latest {
						observed = observed && r.Healthy && r.EnvironmentID == op.EnvironmentID && op.Artifact != nil && op.GitOpsResult != nil && r.ArtifactDigest == op.Artifact.Digest && r.GitOpsCommit == op.GitOpsResult.CommitSHA
					}
					if observed {
						continue
					}
					reason = "PENDING_RECONCILIATION"
				}
				item := map[string]any{"id": op.ID, "reason": reason, "detail": op.Detail, "integration_id": op.IntegrationID, "environment_id": op.EnvironmentID}
				if op.Kind == "REFRESH_REPOSITORY_GIT" {
					item["repository_id"] = op.RepositoryID
					item["count"] = refreshLatest[refreshKey(op)].count
				}
				items = append(items, item)
			}
		}
		// Git branch drift is read-only context, not an Operations task. It is
		// available through get_git_state / the feature graph; a concrete deploy
		// operation still performs its own freshness and divergence checks.
		if s.serviceAgentAttention != nil {
			warnings, err := s.serviceAgentAttention.ServiceAgentAttention(ctx, id)
			if err != nil {
				return nil, err
			}
			items = append(items, warnings...)
			if provider, ok := s.serviceAgentAttention.(interface {
				EmergencySignInAttention(context.Context, string) ([]map[string]any, error)
			}); ok {
				warnings, err = provider.EmergencySignInAttention(ctx, id)
				if err != nil {
					return nil, err
				}
				items = append(items, warnings...)
			}
		}
		sort.Slice(items, func(i, j int) bool { return items[i]["id"].(string) < items[j]["id"].(string) })
		return items, nil
	}
	return nil, invalid("unknown query")
}

// listSupervisorOrchestrators returns only targets visible to this caller for
// one Product. User registrations are intentionally omitted from general State
// snapshots, so this narrowly scoped query projects the caller's own record.
func (s *Service) listSupervisorOrchestrators(ctx context.Context, productID string) (any, error) {
	if productID == "" {
		return nil, invalid("product_id required")
	}
	if err := authorize(ctx, "read", productID); err != nil {
		return nil, err
	}
	authoritative, err := s.readDerivedState(ctx)
	if err != nil {
		return nil, err
	}
	visible, err := scopedState(ctx, authoritative)
	if err != nil {
		return nil, err
	}
	productVisible := slices.ContainsFunc(visible.Products, func(product domain.Product) bool { return product.ID == productID })
	if !productVisible {
		return nil, missing("product", productID)
	}
	items := make([]domain.ExecutionHarness, 0)
	for _, group := range visible.ExecutionGroups {
		if group.ProductID == productID && group.ClosedAt == nil && group.OrchestratorHarness.Kind != "" && groupIdleOwnerVisible(ctx, group.Owner) {
			items = append(items, group.OrchestratorHarness)
		}
	}
	user := workUser(ctx)
	for _, registration := range authoritative.UserOrchestrators {
		if registration.UnregisteredAt == nil && (registration.UserID == user || workUserMatches(ctx, registration.UserID)) &&
			(registration.ProductID == productID || registration.ProductID == "") && registrationVisible(&authoritative, registration, productID) {
			items = append(items, registration.Harness)
		}
	}
	return map[string]any{"items": items}, nil
}

func (s *Service) listBranches(ctx context.Context, repositoryID string) (any, error) {
	if err := authorize(ctx, "read", ""); err != nil {
		return nil, err
	}
	var selected domain.GitHubConnection
	var locator string
	if err := s.view(ctx, func(st *domain.State) error {
		principal, restricted := auth.FromContext(ctx)
		binding := repositoryBinding(st, repositoryID)
		if binding == nil || requireProductRead(ctx, st, binding.ProductID) != nil || restricted && !allowedProduct(principal, binding.ProductID) {
			return missing("repository binding", repositoryID)
		}
		conn := connection(st, binding.ConnectionID)
		if conn == nil || s.provider == nil {
			return invalid("external provider/connection unavailable")
		}
		selected, locator = *conn, repositoryLocator(st, *binding)
		return nil
	}); err != nil {
		return nil, err
	}
	branches, err := s.providerFor(selected.Config).Branches(ctx, selected.Config, locator)
	if err != nil {
		return nil, invalid("branch discovery: %s", err)
	}
	return branches, nil
}

func parseExecutionEventCursor(cursor string) (time.Time, string, bool) {
	parts := strings.SplitN(cursor, "|", 2)
	if len(parts) != 2 || parts[1] == "" {
		return time.Time{}, "", false
	}
	t, err := time.Parse(time.RFC3339Nano, parts[0])
	return t, parts[1], err == nil
}

func generateRegistryID() string { return id() }
func addDeliveryContext(out map[string]any, st domain.State, featureID, integrationID string) {
	conflicts := []domain.CompositionConflict{}
	for _, conflict := range st.CompositionConflicts {
		for _, in := range conflict.Integrations {
			if in.FeatureID == featureID && (integrationID == "" || in.ID == integrationID) {
				conflicts = append(conflicts, conflict)
				break
			}
		}
	}
	out["composition_conflicts"] = conflicts
	observations := []domain.GitObservation{}
	operations := []domain.ExternalOperation{}
	artifacts := []domain.DeliveryArtifact{}
	builds := []domain.DeliveryBuildRun{}
	operationIDs := map[string]bool{}
	relevantIntegrations := map[string]bool{}
	for _, in := range st.Integrations {
		if in.FeatureID == featureID && (integrationID == "" || in.ID == integrationID) {
			relevantIntegrations[in.ID] = true
		}
	}
	for _, op := range st.Operations {
		for _, iid := range op.IntegrationIDs {
			if relevantIntegrations[iid] {
				operationIDs[op.ID] = true
				for _, cid := range op.ChildIDs {
					operationIDs[cid] = true
				}
			}
		}
	}
	for _, op := range st.Operations {
		if operationIDs[op.ID] || (op.FeatureID == featureID && (integrationID == "" || op.IntegrationID == integrationID)) {
			operations = append(operations, op)
			operationIDs[op.ID] = true
		}
	}
	for _, v := range st.GitObservations {
		if v.FeatureID == featureID && (integrationID == "" || v.IntegrationID == integrationID) {
			observations = append(observations, v)
		}
	}
	for _, v := range st.DeliveryArtifacts {
		if operationIDs[v.OperationID] {
			artifacts = append(artifacts, v)
		}
	}
	for _, v := range st.DeliveryBuildRuns {
		if operationIDs[v.OperationID] {
			builds = append(builds, v)
		}
	}
	reviewSyncs := []domain.ReviewSync{}
	for _, v := range st.ReviewSyncs {
		if v.FeatureID == featureID && (integrationID == "" || v.IntegrationID == integrationID) {
			reviewSyncs = append(reviewSyncs, v)
		}
	}
	scenarios := []domain.ScenarioVersion{}
	scenarioIDs := []string{}
	f := feature(&st, featureID)
	for _, v := range st.ScenarioVersions {
		if f == nil || v.ProductID != f.ProductID {
			continue
		}
		relevant := len(v.IntegrationIDs) == 0
		for _, iid := range v.IntegrationIDs {
			if relevantIntegrations[iid] {
				relevant = true
			}
		}
		if relevant {
			scenarios = append(scenarios, v)
			scenarioIDs = append(scenarioIDs, v.ID)
		}
	}
	runs := []domain.ScenarioRun{}
	for _, r := range st.ScenarioRuns {
		if slices.Contains(scenarioIDs, r.ScenarioVersionID) {
			runs = append(runs, r)
		}
	}
	runtime := []domain.RuntimeObservation{}
	for _, r := range st.RuntimeObservations {
		if operationIDs[r.OperationID] {
			runtime = append(runtime, r)
		}
	}
	publicationTargets := []domain.PublicationTarget{}
	packageArtifacts := []domain.PackageArtifact{}
	relevantRepos := map[string]bool{}
	for _, in := range st.Integrations {
		if relevantIntegrations[in.ID] {
			for _, rid := range in.Repositories {
				relevantRepos[rid] = true
			}
			for _, b := range in.Branches {
				relevantRepos[b.RepositoryID] = true
			}
		}
	}
	if integrationID == "" && f != nil {
		for _, rid := range f.Repositories {
			relevantRepos[rid] = true
		}
	}
	for _, artifact := range st.PackageArtifacts {
		if f != nil && artifact.ProductID == f.ProductID && relevantIntegrations[artifact.IntegrationID] {
			relevantRepos[artifact.RepositoryID] = true
		}
	}
	libraries := map[string]bool{}
	components := []domain.Application{}
	for _, app := range st.Applications {
		if f != nil && app.ProductID == f.ProductID && relevantRepos[app.RepositoryID] {
			components = append(components, app)
			libraries[app.ID] = true
		}
	}
	for _, v := range st.PublicationTargets {
		if libraries[v.ApplicationID] {
			publicationTargets = append(publicationTargets, v)
		}
	}
	for _, v := range st.PackageArtifacts {
		if libraries[v.ApplicationID] && (v.IntegrationID == "" || relevantIntegrations[v.IntegrationID]) {
			packageArtifacts = append(packageArtifacts, v)
		}
	}
	out["components"] = components
	out["publication_targets"] = publicationTargets
	out["package_artifacts"] = packageArtifacts
	out["scenario_versions"] = scenarios
	out["scenario_runs"] = runs
	out["runtime_observations"] = runtime
	out["review_syncs"] = reviewSyncs
	out["git_observations"] = observations
	out["operations"] = operations
	out["artifacts"] = artifacts
	out["build_runs"] = builds
}
