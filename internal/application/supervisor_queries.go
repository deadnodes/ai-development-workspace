package application

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"time"

	"releasecontrol/internal/domain"
)

// Only collections used by the three supervisor reads enter scopedState. The
// full borrowed state remains available for current wake and registration tests.
func supervisorScope(st *domain.State, name string) domain.State {
	narrow := domain.State{Products: st.Products}
	switch name {
	case "list_execution_events":
		narrow.Integrations = st.Integrations
		narrow.ExecutionEvents = st.ExecutionEvents
	case "list_executions":
		narrow.IntegrationExecutions = st.IntegrationExecutions
	case "list_supervisor_orchestrators":
		narrow.ExecutionGroups = st.ExecutionGroups
	}
	return narrow
}

func copyExecutionEvent(event domain.ExecutionEvent) domain.ExecutionEvent {
	event.QuestionIDs = slices.Clone(event.QuestionIDs)
	event.ReadQuestionIDs = slices.Clone(event.ReadQuestionIDs)
	event.GroupIDs = slices.Clone(event.GroupIDs)
	event.Acknowledgements = slices.Clone(event.Acknowledgements)
	event.Delivery.LastAttemptAt = copyTime(event.Delivery.LastAttemptAt)
	event.Delivery.AcknowledgedAt = copyTime(event.Delivery.AcknowledgedAt)
	event.Resolution.ResolvedAt = copyTime(event.Resolution.ResolvedAt)
	if event.GroupIdle != nil {
		payload := *event.GroupIdle
		payload.Members = slices.Clone(payload.Members)
		for index := range payload.Members {
			member := &payload.Members[index]
			if member.SecondsSinceLastProgress != nil {
				value := *member.SecondsSinceLastProgress
				member.SecondsSinceLastProgress = &value
			}
			if member.SecondsSinceHeartbeat != nil {
				value := *member.SecondsSinceHeartbeat
				member.SecondsSinceHeartbeat = &value
			}
			member.ProgressClockAt = copyTime(member.ProgressClockAt)
		}
		event.GroupIdle = &payload
	}
	if event.FeatureUnstaffed != nil {
		payload := *event.FeatureUnstaffed
		payload.Integrations = slices.Clone(payload.Integrations)
		event.FeatureUnstaffed = &payload
	}
	return event
}

func copyIntegrationExecution(ex domain.IntegrationExecution) domain.IntegrationExecution {
	ex.LeaseUntil = copyTime(ex.LeaseUntil)
	ex.LastHeartbeat = copyTime(ex.LastHeartbeat)
	ex.LastProgress = copyTime(ex.LastProgress)
	ex.ClaimedAt = copyTime(ex.ClaimedAt)
	ex.TurnEndAt = copyTime(ex.TurnEndAt)
	ex.Reconciliation.Since = copyTime(ex.Reconciliation.Since)
	if ex.BlockerFence != nil {
		value := *ex.BlockerFence
		ex.BlockerFence = &value
	}
	if ex.StalledTimeoutSeconds != nil {
		value := *ex.StalledTimeoutSeconds
		ex.StalledTimeoutSeconds = &value
	}
	return ex
}

func executionEventLess(a, b domain.ExecutionEvent) bool {
	if a.CreatedAt.Equal(b.CreatedAt) {
		return a.ID < b.ID
	}
	return a.CreatedAt.Before(b.CreatedAt)
}

func (s *Service) listExecutionEvents(ctx context.Context, id string) (any, error) {
	items := []domain.ExecutionEvent{}
	limit, dueOnly := 0, false
	err := s.view(ctx, func(authoritative *domain.State) error {
		st, err := scopedState(ctx, supervisorScope(authoritative, "list_execution_events"))
		if err != nil {
			return err
		}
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
				return invalid("invalid event query")
			}
			productID = envelope.ProductID
			options.Cursor = envelope.Cursor
			options.Type = envelope.Type
			options.Limit = envelope.Limit
			options.UnresolvedOnly = envelope.UnresolvedOnly
			options.DueOnly = envelope.DueOnly
		}
		if !productExists(&st, productID) {
			return missing("product", productID)
		}
		if options.Limit < 0 || options.Limit > 100 {
			return invalid("limit must be between 1 and 100")
		}
		if options.Limit == 0 {
			options.Limit = 100
		}
		pageSize := options.Limit + 1
		product := productByID(st, productID)
		now := time.Now().UTC()
		var cursorTime time.Time
		var cursorID string
		if options.Cursor != "" {
			var ok bool
			cursorTime, cursorID, ok = parseExecutionEventCursor(options.Cursor)
			if !ok {
				return invalid("invalid cursor")
			}
		}
		for _, ev := range st.ExecutionEvents {
			if ev.ProductID != productID || options.Type != "" && ev.Type != options.Type ||
				options.UnresolvedOnly && ev.Resolution.ResolvedAt != nil ||
				options.Cursor != "" && (ev.CreatedAt.Before(cursorTime) || ev.CreatedAt.Equal(cursorTime) && ev.ID <= cursorID) ||
				options.DueOnly && (ev.Resolution.ResolvedAt != nil || ev.Delivery.Terminal || now.Before(ev.Delivery.NextAttemptAt)) {
				continue
			}
			if !executionEventVisibleTo(ctx, &st, ev) || options.DueOnly && (!groupWakeCurrent(authoritative, ev) || domain.IsGroupIdleEvent(ev.Type) && !groupIdleEventCurrent(authoritative, ev, now)) {
				continue
			}
			ev.OrchestratorSkill = ""
			ev.GroupIdleEpisode = ""
			if product != nil && product.AgentRoles != nil {
				ev.OrchestratorSkill = product.AgentRoles.OrchestratorSkill
			}
			position := sort.Search(len(items), func(i int) bool { return !executionEventLess(items[i], ev) })
			if position >= pageSize {
				continue
			}
			if len(items) < pageSize {
				items = append(items, domain.ExecutionEvent{})
			}
			copy(items[position+1:], items[position:])
			items[position] = ev
		}
		limit, dueOnly = options.Limit, options.DueOnly
		for index := range items {
			items[index] = copyExecutionEvent(items[index])
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return executionEventPage(items, limit, dueOnly)
}

func (s *Service) listExecutions(ctx context.Context, id string) (any, error) {
	items := []domain.IntegrationExecution{}
	err := s.view(ctx, func(authoritative *domain.State) error {
		st, err := scopedState(ctx, supervisorScope(authoritative, "list_executions"))
		if err != nil {
			return err
		}
		if !productExists(&st, id) {
			return missing("product", id)
		}
		for _, ex := range st.IntegrationExecutions {
			if ex.ProductID == id {
				items = append(items, copyIntegrationExecution(ex))
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return items, nil
}

// User registrations are absent from general State snapshots; this query
// projects the caller's own registrations from the borrowed full state.
func (s *Service) listSupervisorOrchestrators(ctx context.Context, productID string) (any, error) {
	if productID == "" {
		return nil, invalid("product_id required")
	}
	if err := authorize(ctx, "read", productID); err != nil {
		return nil, err
	}
	items := make([]domain.ExecutionHarness, 0)
	err := s.view(ctx, func(authoritative *domain.State) error {
		visible, err := scopedState(ctx, supervisorScope(authoritative, "list_supervisor_orchestrators"))
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(visible.Products, func(product domain.Product) bool { return product.ID == productID }) {
			return missing("product", productID)
		}
		for _, group := range visible.ExecutionGroups {
			if group.ProductID == productID && group.ClosedAt == nil && group.OrchestratorHarness.Kind != "" && groupIdleOwnerVisible(ctx, group.Owner) {
				items = append(items, group.OrchestratorHarness)
			}
		}
		user := workUser(ctx)
		for _, registration := range authoritative.UserOrchestrators {
			if registration.UnregisteredAt == nil && (registration.UserID == user || workUserMatches(ctx, registration.UserID)) &&
				(registration.ProductID == productID || registration.ProductID == "") && registrationVisible(authoritative, registration, productID) {
				items = append(items, registration.Harness)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"items": items}, nil
}
