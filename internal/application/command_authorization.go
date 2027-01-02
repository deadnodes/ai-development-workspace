package application

import (
	"context"
	"errors"
	"slices"
	"strings"

	"releasecontrol/internal/auth"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugin"
)

// Specialized commands may perform several reads and transactions around
// provider IO. Authorize every admission and each atomic mutation against its
// own current state, using the immutable, attributed incoming command.
type commandAuthorizationStore struct {
	Store
	owner                 *Service
	command               domain.Command
	action                *plugin.Action
	checkCreationIdentity bool
}

func (s commandAuthorizationStore) Read(ctx context.Context) (domain.State, error) {
	st, err := s.Store.Read(ctx)
	if err != nil {
		return domain.State{}, err
	}
	if err = authorizeCommand(ctx, st, s.command, true); err != nil {
		return domain.State{}, err
	}
	if err = authorizeCommandExtra(ctx, &st, s.command); err != nil {
		return domain.State{}, err
	}
	return st, nil
}

func authorizeCommandExtra(ctx context.Context, st *domain.State, command domain.Command) error {
	if command.Action == "link_repository_history" || command.Action == "unlink_repository_history" {
		return authorizeHistoryLinkScope(ctx, st, command)
	}
	if command.Action == "set_repository_default_product" {
		if repository := repositoryByID(st, command.ID); repository != nil {
			registered := registeredRepositoryByID(st, historyRepositoryID(st, repository.ID))
			if registered != nil && registered.DefaultProductID != "" && usualProduct(st, registered.ID) == registered.DefaultProductID && registered.DefaultProductID != command.ProductID {
				if requireProductRead(ctx, st, registered.DefaultProductID) != nil || authorize(ctx, "admin", registered.DefaultProductID) != nil {
					return invalid("cannot change the usual Product")
				}
			}
		}
	}
	return nil
}

func authorizeHistoryLinkScope(ctx context.Context, st *domain.State, command domain.Command) error {
	var input struct {
		RepositoryID string `json:"repository_id"`
		MergeRequest int    `json:"merge_request"`
		Commit       string `json:"commit"`
		Automatic    bool   `json:"automatic"`
	}
	if err := decode(command.Data, &input); err != nil {
		return err
	}
	repository := repositoryByID(st, input.RepositoryID)
	if repository == nil {
		return nil
	}
	registeredID := historyRepositoryID(st, repository.ID)
	mergeRequest, commit := input.MergeRequest, input.Commit
	linkProduct := ""
	for _, manual := range st.HistoryLinks {
		if manual.RegisteredRepositoryID == registeredID && mergeRequest == manual.MergeRequest && (commit == "" || strings.EqualFold(commit, manual.Commit)) && manual.FeatureID != "" {
			linkProduct = manual.ProductID
		}
	}
	if linkProduct == "" {
		linker := newHistoryLinker(st)
		for i := range st.MergeRequestObservations {
			row := &st.MergeRequestObservations[i]
			if row.ProductID == "" && row.IntegrationID == "" && row.RegisteredRepositoryID == registeredID && mergeRequest == row.IID {
				linkProduct = linker.mergeRequest(row).ProductID
			}
		}
		if commit != "" {
			for i := range st.BaseCommits {
				row := &st.BaseCommits[i]
				if row.RegisteredRepositoryID == registeredID && strings.EqualFold(commit, row.SHA) {
					mergeRequest := mergeRequestsByCommit(st)[baseCommitKey(registeredID, row.Branch, row.SHA)]
					linkProduct = linker.commit(registeredID, row.SHA, row.Message, row.FeatureRefs, mergeRequest).ProductID
				}
			}
		}
	}
	target := repository.ProductID
	if command.Action == "link_repository_history" {
		for _, f := range st.Features {
			if f.ID == command.FeatureID {
				target = f.ProductID
			}
		}
	}
	if linkProduct != "" && linkProduct != target {
		if requireProductRead(ctx, st, linkProduct) != nil || authorize(ctx, "write", linkProduct) != nil {
			return invalid("history record is linked in another Product")
		}
	}
	return nil
}

func (s commandAuthorizationStore) Update(ctx context.Context, change func(*domain.State) error) error {
	update := s.Store.Update
	// These command implementations mutate only these collections (including
	// derived gates). Other commands retain the fully isolated callback contract.
	var scope *domain.StateMutationScope
	if s.action != nil {
		scope = &domain.StateMutationScope{MutableCollections: slices.Clone(s.action.MutableCollections), AppendCollections: slices.Clone(s.action.AppendCollections)}
	}
	switch s.command.Action {
	case "link_repository_history", "unlink_repository_history":
		scope = &domain.StateMutationScope{MutableCollections: []string{"history_links"}, AppendCollections: []string{"events"}}
	case "claim_execution", "takeover_execution":
		scope = &domain.StateMutationScope{MutableCollections: []string{"integrations", "integration_executions", "execution_events", "execution_groups"}, AppendCollections: []string{"events"}}
	case "heartbeat_execution", "report_execution", "release_execution", "set_desired_state":
		scope = &domain.StateMutationScope{MutableCollections: []string{"integration_executions", "execution_events"}, AppendCollections: []string{"events"}}
	case "assign_integration", "unassign_integration":
		scope = &domain.StateMutationScope{MutableCollections: []string{"integrations", "integration_executions", "execution_events", "execution_groups", "memories"}, AppendCollections: []string{"events"}}
	case "report_turn_end", "report_turn_start":
		scope = &domain.StateMutationScope{MutableCollections: []string{"integration_executions", "execution_groups"}, AppendCollections: []string{"events"}}
	case "claim_execution_event_delivery", "ack_execution_event", "resolve_execution_event":
		scope = &domain.StateMutationScope{MutableCollections: []string{"execution_events"}, AppendCollections: []string{"events"}}
	case "create_execution_group":
		scope = &domain.StateMutationScope{MutableCollections: []string{"integrations", "execution_events"}, AppendCollections: []string{"integration_executions", "execution_groups", "events"}}
	case "add_execution_group_member", "remove_execution_group_member":
		scope = &domain.StateMutationScope{MutableCollections: []string{"integrations", "execution_groups", "execution_events", "user_orchestrators"}, AppendCollections: []string{"events"}}
	case "set_execution_group_harness":
		scope = &domain.StateMutationScope{MutableCollections: []string{"execution_groups", "execution_events", "user_orchestrators"}, AppendCollections: []string{"events"}}
	case "set_product_stalled_timeout", "set_product_idle_policy", "set_product_agent_roles":
		scope = &domain.StateMutationScope{MutableCollections: []string{"products"}, AppendCollections: []string{"events"}}
	case "upsert_agent_skill", "delete_agent_skill":
		scope = &domain.StateMutationScope{MutableCollections: []string{"product_agent_skills"}, AppendCollections: []string{"events"}}
	case "record_runtime_observation":
		scope = &domain.StateMutationScope{MutableCollections: []string{"gates"}, AppendCollections: []string{"runtime_observations", "events"}}
	case "record_progress":
		if _, fenced := s.command.Data["execution_fence"]; fenced {
			scope = &domain.StateMutationScope{MutableCollections: []string{"integrations", "integration_executions", "execution_events", "gates"}, AppendCollections: []string{"memories", "events"}}
		} else {
			scope = &domain.StateMutationScope{MutableCollections: []string{"integrations", "integration_executions", "gates"}, AppendCollections: []string{"memories"}}
		}
	case "record_decision", "record_discovery", "add_blocker", "handoff":
		scope = &domain.StateMutationScope{MutableCollections: []string{"gates"}, AppendCollections: []string{"memories"}}
		if s.command.Action == "record_decision" {
			if replaces, _ := s.command.Data["replaces"].(string); replaces != "" {
				scope.MutableCollections = append(scope.MutableCollections, "memories")
				scope.AppendCollections = nil
			}
		}
	case "create_integration", "update_integration", "start_integration", "complete_integration", "transition_integration":
		// Creating or reopening an integration can reactivate its parent.
		if _, fenced := s.command.Data["execution_fence"]; fenced {
			scope = &domain.StateMutationScope{MutableCollections: []string{"features", "integrations", "gates", "integration_executions", "execution_events"}, AppendCollections: []string{"events"}}
		} else {
			scope = &domain.StateMutationScope{MutableCollections: []string{"features", "integrations", "gates"}}
		}
	case "create_feature":
		scope = &domain.StateMutationScope{MutableCollections: []string{"features", "gates"}}
	case "update_feature":
		scope = &domain.StateMutationScope{MutableCollections: []string{"features", "gates", "memories", "events"}}
		if status, _ := s.command.Data["status"].(string); status != "" && status != "archived" {
			scope.FeatureRestoreHistoryID = s.command.FeatureID
		}
	case "resolve_blocker":
		scope = &domain.StateMutationScope{MutableCollections: []string{"memories", "gates"}}
	}

	// Creation identity checks include journal IDs outside the write projection.
	// Delivery retries have their own exact replay admission and keep that path.
	if s.checkCreationIdentity && commandNeedsNewID(s.command) {
		if scope == nil {
			scope = &domain.StateMutationScope{AllCollections: true}
		}
		scope.RequireAbsentIDs = []string{s.command.ID}
		scope.AllowExistingRecords = s.command.Action == "deploy_integration" || s.command.Action == "deploy_existing_artifact" || s.command.Action == "update_environment_feature"
	}

	if _, authenticated := auth.FromContext(ctx); authenticated {
		ids, err := commandReferenceIDs(s.command)
		if err != nil {
			return err
		}
		if scope == nil {
			scope = &domain.StateMutationScope{AllCollections: true}
		}
		scope.EventReferences = ids
	}
	reconcileWork := true
	switch s.command.Action {
	case "delete_product", "record_runtime_observation", "record_progress", "record_decision", "record_discovery", "add_blocker", "handoff", "resolve_blocker", "set_product_stalled_timeout", "set_product_idle_policy", "set_product_agent_roles", "upsert_agent_skill", "delete_agent_skill", "report_turn_start", "set_execution_group_harness", "remove_execution_group_member", "claim_execution_event_delivery", "ack_execution_event", "resolve_execution_event":
		reconcileWork = false
	}
	if reconcileWork && scope != nil && !scope.AllCollections {
		if !slices.Contains(scope.MutableCollections, "user_orchestrators") {
			scope.MutableCollections = append(scope.MutableCollections, "user_orchestrators")
		}
		scope.AppendCollections = slices.DeleteFunc(scope.AppendCollections, func(name string) bool { return name == "execution_events" })
		if !slices.Contains(scope.MutableCollections, "execution_events") {
			scope.MutableCollections = append(scope.MutableCollections, "execution_events")
		}
		if !slices.Contains(scope.MutableCollections, "events") && !slices.Contains(scope.AppendCollections, "events") {
			scope.AppendCollections = append(scope.AppendCollections, "events")
		}
	}
	if scoped, ok := s.Store.(interface {
		UpdateScoped(context.Context, domain.StateMutationScope, func(*domain.State) error) error
	}); ok && scope != nil {
		update = func(ctx context.Context, fn func(*domain.State) error) error {
			return scoped.UpdateScoped(ctx, *scope, fn)
		}
	}
	err := update(ctx, func(st *domain.State) error {
		if _, authenticated := auth.FromContext(ctx); authenticated {
			if err := authorizeCommand(ctx, *st, s.command, true); err != nil {
				return err
			}
		}
		if err := authorizeCommandExtra(ctx, st, s.command); err != nil {
			return err
		}
		if s.owner != nil {
			if err := s.owner.commandPluginError(st, s.command); err != nil {
				return err
			}
		}
		if err := change(st); err != nil {
			return err
		}
		if reconcileWork && len(st.UserOrchestrators) > 0 {
			reconcileUserWork(st, nowUTC())
		}
		return nil
	})
	if errors.Is(err, domain.ErrIdentityExists) {
		return invalid("id already exists")
	}
	return err
}

func commandProduct(st *domain.State, c domain.Command) string {
	if c.ProductID != "" {
		return c.ProductID
	}
	for _, i := range st.Integrations {
		if i.ID == c.IntegrationID {
			return i.ProductID
		}
	}
	for _, f := range st.Features {
		if f.ID == c.FeatureID {
			return f.ProductID
		}
	}
	// These commands address an existing record by ID instead of carrying a
	// Product, Feature or Integration field. Resolve only their own record kind.
	switch c.Action {
	case "select_composition", "reconcile_composition":
		for _, row := range st.Compositions {
			if row.ID == c.ID {
				return row.ProductID
			}
		}
	case "promote_release_candidate", "record_runtime_observation", "cancel_native_delivery":
		for _, row := range st.Operations {
			if row.ID == c.ID {
				return row.ProductID
			}
		}
	}
	return ""
}
