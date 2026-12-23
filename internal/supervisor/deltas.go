package supervisor

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"releasecontrol/internal/domain"
)

const maxDeltaBatch = 20
const maxDeltaObservations = 4096

// Only hashes and delivery status are persisted; event bodies remain in RCP.
// Sending is intentionally not success: a crash or uncertain observation must
// remain visible for operator reconciliation instead of replaying terminal input.
type deltaObservation struct {
	ProductID     string    `json:"product_id"`
	IntegrationID string    `json:"integration_id,omitempty"`
	GroupID       string    `json:"group_id,omitempty"`
	FirstSeen     time.Time `json:"first_seen"`
	Status        string    `json:"status"`
}

func deltaKey(event domain.ExecutionEvent) string {
	identity := struct {
		Product, Owner, Registration, Integration, Feature, Type string
		Cause                                                    domain.ExecutionEventCause
		Fence, Generation                                        uint64
		Target                                                   domain.ExecutionWakeTarget
		Episode                                                  string
		Questions                                                []string
	}{event.ProductID, event.Owner, event.RegistrationID, event.IntegrationID, event.FeatureID, event.Type, event.Cause, event.Fence, event.ConditionGeneration, event.WakeTarget, event.GroupIdleEpisode, event.QuestionIDs}
	raw, _ := json.Marshal(identity)
	if event.GroupIdle != nil {
		clocks := []any{}
		if event.Type != domain.EventGroupMemberStale {
			clocks = append(clocks, event.GroupIdle.GroupActivityAt)
		}
		for _, member := range event.GroupIdle.Members {
			clocks = append(clocks, []any{member.IntegrationID, member.State, member.NextAction, member.ProgressClockAt})
		}
		payload, _ := json.Marshal(clocks)
		raw = append(raw, payload...)
	}
	if event.FeatureUnstaffed != nil {
		payload, _ := json.Marshal(event.FeatureUnstaffed)
		raw = append(raw, payload...)
	}
	return paneHash(raw)
}

func (s *Supervisor) observeDeltas(product string, events []domain.ExecutionEvent) ([]domain.ExecutionEvent, error) {
	s.mu.Lock()
	if s.observations == nil {
		s.observations = map[string]deltaObservation{}
	}
	var eligible []domain.ExecutionEvent
	var pending []domain.ExecutionEvent
	starts := map[string]time.Time{}
	seen := map[string]bool{}
	journalFull := false
	for _, event := range events {
		if event.ProductID != product || event.Resolution.ResolvedAt != nil || event.Delivery.Terminal {
			continue
		}
		key := deltaKey(event)
		if seen[key] {
			continue
		}
		seen[key] = true
		observation, exists := s.observations[key]
		if !exists {
			if len(s.observations) >= maxDeltaObservations {
				if !journalFull {
					slog.Warn("supervisor delta journal full; new changes deferred without eviction", "product_id", product, "limit", maxDeltaObservations)
					journalFull = true
				}
				continue
			}
			observation = deltaObservation{ProductID: event.ProductID, IntegrationID: event.IntegrationID, GroupID: wakeGroup(event), FirstSeen: s.Now(), Status: "pending"}
			s.observations[key] = observation
		}
		// Owner reminders remain periodic, but unknown input is never replayed.
		if event.Type == domain.EventGroupOwnerBlocked {
			if observation.Status != "sending" && observation.Status != "unknown" {
				eligible = append(eligible, event)
			}
			continue
		}

		if observation.Status == "pending" {
			pending = append(pending, event)
			window := deltaWindowKey(event)
			if first, exists := starts[window]; !exists || observation.FirstSeen.Before(first) {
				starts[window] = observation.FirstSeen
			}
		}
	}
	for _, event := range pending {
		if s.Config.BatchFor == 0 || !s.Now().Before(starts[deltaWindowKey(event)].Add(s.Config.BatchFor)) {
			eligible = append(eligible, event)
		}
	}
	s.mu.Unlock()
	return eligible, s.saveState()
}

func (s *Supervisor) wakeDelta(ctx context.Context, request WakeRequest) WakeResult {
	// Reconnect requests use their separate persisted lifecycle.
	if len(request.Events) == 0 {
		return s.Adapter.Wake(ctx, request)
	}
	s.setDeltaStatus(request.Events, "sending")
	if err := s.saveState(); err != nil {
		return WakeResult{Outcome: Failed, Detail: "delivery intent persistence failed"}
	}
	result := s.Adapter.Wake(ctx, request)
	status := "unknown"
	if result.Outcome == Delivered {
		status = "delivered"
	} else if result.Outcome == SkippedActive || result.Outcome == Unsupported || safeBeforeSendFailure(result.Detail) {
		status = "pending"
	}
	s.setDeltaStatus(request.Events, status)
	if err := s.saveState(); err != nil {
		return WakeResult{Outcome: Failed, Detail: "delivery outcome persistence failed"}
	}
	if status == "unknown" {
		slog.Warn("supervisor delivery requires reconciliation; automatic replay suppressed", "group_id", request.GroupID, "items", len(request.Events), "detail", result.Detail)
	}
	return result
}

func (s *Supervisor) setDeltaStatus(events []domain.ExecutionEvent, status string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.observations == nil {
		s.observations = map[string]deltaObservation{}
	}
	for _, event := range events {
		key := deltaKey(event)
		observation := s.observations[key]
		observation.ProductID, observation.IntegrationID, observation.GroupID = event.ProductID, event.IntegrationID, wakeGroup(event)
		observation.Status = status
		s.observations[key] = observation
	}
}

func safeBeforeSendFailure(detail string) bool {
	switch detail {
	case "busy", "provider usage limit reached", "quota fallback unavailable", "tmux pane unavailable", "process check failed", "idle check interrupted", "permission prompt", "event wake requires bracketed paste mode":
		return true
	}
	return false
}

func targetedDeltaPrompt(events []domain.ExecutionEvent) string {
	var message strings.Builder
	fmt.Fprintf(&message, "[RCP supervisor] %d task changes. Reconcile only the listed tasks against current RCP state/fence; Stop is not completion. Verify results and record progress/status/report before releasing completed execution. Do not restart unrelated work.", len(events))
	groups := map[string]bool{}
	actions := map[string][]string{}
	var order []string
	overflow := false
	add := func(id, action string) {
		if !idleIDPattern.MatchString(id) {
			return
		}
		if _, exists := actions[id]; !exists {
			if len(order) >= maxDeltaBatch {
				overflow = true
				return
			}
			order = append(order, id)
		}
		for _, existing := range actions[id] {
			if existing == action {
				return
			}
		}
		actions[id] = append(actions[id], action)
	}
	for _, event := range events {
		group := wakeGroup(event)
		if group != "" && !groups[group] {
			fmt.Fprintf(&message, "\nRead get_execution_group group_id=%s once for these changes.", group)
			groups[group] = true
		}
		if event.GroupIdle != nil && event.GroupIdle.GroupID == group {
			for _, member := range event.GroupIdle.Members {
				action := "check durable progress/result and report precise blocker or missing action"
				switch member.NextAction {
				case "claim":
					action = "check dependencies and eligibility; claim only actionable work"
				case "resume", "takeover":
					action = "check executor/result; use current fenced recovery and report outcome"
				case "wait", "none":
					action = "verify waiting condition; report only a changed condition, do not restart waiting work"
				}
				add(member.IntegrationID, action+"; read current fence in group "+group)
			}
			if event.GroupIdle.MemberTotal > len(event.GroupIdle.Members) {
				fmt.Fprintf(&message, "\nEvent %s group %s has %d affected members beyond its preview: use get_execution_group group_id=%s to inspect the remaining members against this event's condition and current next_action; do not restart waiting or unaffected members.", event.ID, group, event.GroupIdle.MemberTotal-len(event.GroupIdle.Members), group)
			}
			continue
		}
		if event.Type == domain.EventFeatureUnstaffed {
			add(event.FeatureID, "feature has no executor; resume this feature, verify remaining eligible work and plan its scoped integrations")
			continue
		}
		action := "check stopped turn/result; report outcome and follow this task's fenced next_action"
		switch event.Type {
		case "execution_unassigned":
			action = "check eligibility/dependencies; claim only actionable work"
		case "execution_lost":
			action = "check executor and durable result; recover with current fence or report blocker"
		case "execution_stalled":
			action = "check executor/background work or blocker; report precise missing action"
		}
		add(event.IntegrationID, fmt.Sprintf("fence=%d generation=%d %s: %s", event.Fence, event.ConditionGeneration, safeEventType(event.Type), action))
	}
	for _, id := range order {
		fmt.Fprintf(&message, "\n%s: %s.", id, strings.Join(actions[id], "; "))
	}
	if overflow {
		message.WriteString("\nAdditional affected references remain beyond the 20 task lines: inspect the listed groups and current event previews before acting; do not continue unrelated or waiting members.")
	}
	return message.String()
}

func deltaWindowKey(event domain.ExecutionEvent) string {
	raw, _ := json.Marshal([]any{event.ProductID, event.Owner, event.WakeTarget.Kind, event.WakeTarget.SessionRef, event.WakeTarget.TmuxTarget, event.WakeTarget.HarnessRevision})
	return paneHash(raw)
}

// Reserve complete event previews before claiming. Never acknowledge a whole
// event after omitting its task lines; the skipped event remains due in RCP.
func boundedDeltaEvents(events []domain.ExecutionEvent) []domain.ExecutionEvent {
	selected := make([]domain.ExecutionEvent, 0, min(len(events), maxDeltaBatch))
	tasks := map[string]bool{}
	for _, event := range events {
		if len(selected) >= maxDeltaBatch {
			break
		}
		var refs []string
		if event.GroupIdle != nil {
			for _, member := range event.GroupIdle.Members {
				if idleIDPattern.MatchString(member.IntegrationID) {
					refs = append(refs, "task:"+member.IntegrationID)
				}
			}
		} else if event.IntegrationID != "" {
			refs = append(refs, "task:"+event.IntegrationID)
		} else if event.FeatureID != "" {
			refs = append(refs, "feature:"+event.FeatureID)
		}
		if len(refs) == 0 {
			refs = []string{"event:" + event.ID}
		}
		extra := map[string]bool{}
		for _, ref := range refs {
			if !tasks[ref] {
				extra[ref] = true
			}
		}
		if len(tasks)+len(extra) > maxDeltaBatch {
			continue
		}
		for ref := range extra {
			tasks[ref] = true
		}
		selected = append(selected, event)
	}
	return selected
}
