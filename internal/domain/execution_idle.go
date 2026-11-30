package domain

import "time"

const (
	EventFeatureUnstaffed      = "feature_unstaffed"
	EventGroupIdle             = "group_idle"
	EventGroupWaitTimeout      = "group_wait_timeout"
	EventGroupMemberActionable = "group_member_actionable"
	EventGroupMemberStale      = "group_member_stale"
	EventGroupOwnerBlocked     = "group_owner_blocked"
	MaxExecutionIdleSeconds    = 7 * 24 * 60 * 60
	MaxExecutionIdlePreview    = 10
	MaxExecutionEventPageBytes = 1 << 20
)

type ExecutionFeatureUnstaffedPayload struct {
	FeatureTitle     string                                 `json:"feature_title"`
	Integrations     []ExecutionFeatureUnstaffedIntegration `json:"integrations"`
	IntegrationTotal int                                    `json:"integration_total"`
}
type ExecutionFeatureUnstaffedIntegration struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Title  string `json:"title"`
}

func IsGroupIdleEvent(eventType string) bool {
	switch eventType {
	case EventGroupIdle, EventGroupWaitTimeout, EventGroupMemberActionable, EventGroupMemberStale, EventGroupOwnerBlocked:
		return true
	}
	return false
}

func IsGuardedExecutionWake(eventType string) bool {
	return eventType == "execution_stalled" || IsGroupIdleEvent(eventType)
}

type ExecutionIdlePolicy struct {
	IdleAfterSeconds            int `json:"idle_after_seconds"`
	WaitTimeoutSeconds          int `json:"wait_timeout_seconds"`
	OwnerBlockedIntervalSeconds int `json:"owner_blocked_interval_seconds"`
	MemberStaleAfterSeconds     int `json:"member_stale_after_seconds"`
}

type ExecutionGroupIdlePayload struct {
	GroupID         string                     `json:"group_id"`
	GroupActivityAt time.Time                  `json:"group_activity_at"`
	Members         []ExecutionGroupIdleMember `json:"members"`
	MemberTotal     int                        `json:"member_total"`
}

type ExecutionGroupIdleMember struct {
	IntegrationID            string     `json:"integration_id"`
	FeatureID                string     `json:"feature_id"`
	State                    string     `json:"state"`
	DesiredState             string     `json:"desired_state"`
	SecondsSinceLastProgress *int64     `json:"seconds_since_last_progress"`
	SecondsSinceHeartbeat    *int64     `json:"seconds_since_heartbeat"`
	NextAction               string     `json:"next_action"`
	ProgressClockAt          *time.Time `json:"progress_clock_at,omitempty"`
}
