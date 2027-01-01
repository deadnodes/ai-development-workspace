package domain

import (
	"releasecontrol/internal/delivery"
	"slices"
	"time"
)

// Concrete persisted MVP configuration; credential fields are references only.
type GitHubConnection struct {
	Connected       bool       `json:"connected"`
	LastTestedAt    *time.Time `json:"last_tested_at,omitempty"`
	LastError       string     `json:"last_error,omitempty"`
	RepositoryCount int        `json:"repository_count"`
	Meta
	Name   string              `json:"name"`
	Config delivery.Connection `json:"config"`
}
type RepositoryBinding struct {
	BaseBranch string `json:"base_branch"`
	Meta
	RepositoryID  string `json:"repository_id"`
	ConnectionID  string `json:"connection_id"`
	FullName      string `json:"full_name"`
	Role          string `json:"role"`
	DefaultBranch string `json:"default_branch"`
}
type NativeBinding struct {
	BuildRecipeID       string         `json:"build_recipe_id"`
	PublicationRecipeID string         `json:"publication_recipe_id"`
	Parameters          map[string]any `json:"parameters"`
}
type NativeDelivery struct {
	ParentHash                string    `json:"parent_hash,omitempty"`
	ConfigRevision            string    `json:"config_revision"`
	BuildRecipeHash           string    `json:"build_recipe_hash"`
	BuildRecipeRevision       string    `json:"build_recipe_revision"`
	PublicationRecipeHash     string    `json:"publication_recipe_hash"`
	PublicationRecipeRevision string    `json:"publication_recipe_revision"`
	Deadline                  time.Time `json:"deadline"`
	BuildJobID                string    `json:"build_job_id,omitempty"`
	PublicationJobID          string    `json:"publication_job_id,omitempty"`
}
type ComponentBuild struct {
	Native         *NativeBinding `json:"native,omitempty"`
	Mode           string         `json:"mode,omitempty"`
	Profile        string         `json:"profile,omitempty"`
	RebuildMissing bool           `json:"rebuild_missing"`
	Meta
	ApplicationID   string            `json:"application_id"`
	ConnectionID    string            `json:"connection_id"`
	Workflow        string            `json:"workflow"`
	ImageRepository string            `json:"image_repository"`
	WorkflowRef     string            `json:"workflow_ref"`
	Inputs          map[string]string `json:"inputs"`
}
type EnvironmentBinding struct {
	GitOpsMode string `json:"gitops_mode"`
	Meta
	EnvironmentID string `json:"environment_id"`
	ApplicationID string `json:"application_id"`
	Purpose       string `json:"purpose"`
	ConnectionID  string `json:"connection_id"`
	RepositoryID  string `json:"repository_id"`
	Ref           string `json:"ref"`
	Path          string `json:"path"`
	ImageField    string `json:"image_field"`
	DigestField   string `json:"digest_field"`
	AllowDeploy   bool   `json:"allow_deploy"`
}
type GitObservation struct {
	Commits []delivery.CommitInfo `json:"commits"`
	Meta
	IntegrationID   string    `json:"integration_id"`
	RepositoryID    string    `json:"repository_id"`
	Branch          string    `json:"branch"`
	HeadCommit      string    `json:"head_commit"`
	MainCommit      string    `json:"main_commit"`
	Ahead           int       `json:"ahead"`
	Behind          int       `json:"behind"`
	BehindTruncated bool      `json:"behind_truncated,omitempty"`
	Status          string    `json:"status"`
	ObservedAt      time.Time `json:"observed_at"`
}

type MergeRequestObservation struct {
	Meta
	IntegrationID          string    `json:"integration_id,omitempty"`
	RepositoryID           string    `json:"repository_id"`
	RegisteredRepositoryID string    `json:"registered_repository_id"`
	ConnectionRef          string    `json:"connection_ref"`
	ProviderBaseURL        string    `json:"provider_base_url"`
	IID                    int       `json:"iid"`
	URL                    string    `json:"url"`
	Title                  string    `json:"title"`
	Description            string    `json:"description,omitempty"`
	State                  string    `json:"state"`
	Draft                  bool      `json:"draft"`
	SourceBranch           string    `json:"source_branch"`
	TargetBranch           string    `json:"target_branch"`
	HeadSHA                string    `json:"head_sha"`
	MergeSHA               string    `json:"merge_sha,omitempty"`
	Author                 string    `json:"author"`
	MergedBy               string    `json:"merged_by"`
	ProviderCreatedAt      time.Time `json:"provider_created_at"`
	ProviderUpdatedAt      time.Time `json:"provider_updated_at"`
	ProviderMergedAt       time.Time `json:"provider_merged_at"`
	ApprovalState          string    `json:"approval_state"`
	ApprovalsCount         int       `json:"approvals_count"`
	Approvers              []string  `json:"approvers"`
	ContentHash            string    `json:"content_hash"`
	ObservedAt             time.Time `json:"observed_at"`
	LastSeenAt             time.Time `json:"last_seen_at"`
	// Set only on repository history rows, which have no IntegrationID. There is
	// one such row per merge request; it is updated in place and never pruned.
	SquashSHA   string                `json:"squash_sha,omitempty"`
	Commits     []delivery.CommitInfo `json:"commits,omitempty"`
	FeatureRefs []string              `json:"feature_refs,omitempty"`
}

// RepositoryHistorySync is how far the history of one repository has been read.
type RepositoryHistorySync struct {
	Meta
	RepositoryID           string    `json:"repository_id"`
	RegisteredRepositoryID string    `json:"registered_repository_id"`
	Kind                   string    `json:"kind"`
	Since                  time.Time `json:"since"`
	Cursor                 time.Time `json:"cursor"`
	BackfillDone           bool      `json:"backfill_done"`
	// Base commits are read by SHA: everything reachable from HeadSHA is recorded,
	// TargetSHA of Branch is being read now, from page Page.
	Branch        string    `json:"branch,omitempty"`
	HeadSHA       string    `json:"head_sha,omitempty"`
	TargetSHA     string    `json:"target_sha,omitempty"`
	Page          int       `json:"page,omitempty"`
	LastSuccessAt time.Time `json:"last_success_at"`
	LastError     string    `json:"last_error,omitempty"`
	// LastErrorAt is when the current error was first seen.
	LastErrorAt time.Time `json:"last_error_at"`
}

// BaseCommit is a commit that reached the base branch, with or without a merge
// request. There is one row per registered repository and SHA; it never changes
// and is never pruned.
type BaseCommit struct {
	Meta
	RepositoryID           string `json:"repository_id"`
	RegisteredRepositoryID string `json:"registered_repository_id"`
	Branch                 string `json:"branch"`
	delivery.CommitInfo
	FeatureRefs []string `json:"feature_refs,omitempty"`
}

// HistoryLink is a manual decision about one merge request or base commit. An
// empty FeatureID says that it belongs to no Feature.
type HistoryLink struct {
	Meta
	RepositoryID           string `json:"repository_id,omitempty"`
	RegisteredRepositoryID string `json:"registered_repository_id,omitempty"`
	MergeRequest           int    `json:"merge_request,omitempty"`
	Commit                 string `json:"commit,omitempty"`
}
type ArgoCDSyncEvent struct {
	Meta
	EnvironmentID     string    `json:"environment_id"`
	ApplicationID     string    `json:"application_id"`
	Target            string    `json:"target"`
	ArgoCDNamespace   string    `json:"argocd_namespace"`
	ArgoCDApplication string    `json:"argocd_application"`
	HistoryID         int64     `json:"history_id"`
	Revision          string    `json:"revision"`
	Revisions         []string  `json:"revisions,omitempty"`
	DeployedAt        time.Time `json:"deployed_at"`
	DeployStartedAt   time.Time `json:"deploy_started_at,omitempty"`
	InitiatedBy       string    `json:"initiated_by,omitempty"`
	Automated         bool      `json:"automated"`
	FirstSeenAt       time.Time `json:"first_seen_at"`
	SnapshotID        string    `json:"snapshot_id"`
}

type CommitStatusObservation struct {
	Meta
	IntegrationID                string `json:"integration_id,omitempty"`
	RepositoryID                 string `json:"repository_id"`
	RegisteredRepositoryID       string `json:"registered_repository_id"`
	ConnectionRef                string `json:"connection_ref"`
	ProviderBaseURL              string `json:"provider_base_url"`
	delivery.CommitStatusSummary `json:"summary"`
	ContentHash                  string    `json:"content_hash"`
	ObservedAt                   time.Time `json:"observed_at"`
	LastSeenAt                   time.Time `json:"last_seen_at"`
}

type JenkinsJob struct {
	Meta
	ConnectionID   string    `json:"connection_id"`
	JobPath        string    `json:"job_path"`
	RepositoryID   string    `json:"repository_id,omitempty"`
	ImageParameter string    `json:"image_parameter,omitempty"`
	LastPolledAt   time.Time `json:"last_polled_at,omitempty"`
	LastError      string    `json:"last_error,omitempty"`
}

type JenkinsBuildObservation struct {
	Meta
	ConnectionID    string    `json:"connection_id"`
	JobID           string    `json:"job_id"`
	JobPath         string    `json:"job_path"`
	Number          int       `json:"number"`
	URL             string    `json:"url"`
	Status          string    `json:"status"`
	RawResult       string    `json:"raw_result,omitempty"`
	Building        bool      `json:"building"`
	SHA             string    `json:"sha,omitempty"`
	Branch          string    `json:"branch,omitempty"`
	Author          string    `json:"author,omitempty"`
	Image           string    `json:"image,omitempty"`
	RepositoryID    string    `json:"repository_id,omitempty"`
	StartedAt       time.Time `json:"started_at"`
	DurationSeconds int64     `json:"duration_seconds"`
	ContentHash     string    `json:"content_hash"`
	ObservedAt      time.Time `json:"observed_at"`
	LastSeenAt      time.Time `json:"last_seen_at"`
}
type DeliverySnapshot struct {
	MainCandidate    *MainCandidateProof    `json:"main_candidate,omitempty"`
	BuildBaseline    *ComponentBuild        `json:"build_baseline,omitempty"`
	Native           *NativeDelivery        `json:"native,omitempty"`
	Revision         IntegrationRevision    `json:"revision"`
	Application      Application            `json:"application"`
	Build            ComponentBuild         `json:"build"`
	Target           EnvironmentBinding     `json:"target"`
	Environment      Environment            `json:"environment"`
	Source           RepositoryBinding      `json:"source"`
	GitOps           RepositoryBinding      `json:"gitops"`
	SourceConnection delivery.Connection    `json:"source_connection"`
	GitOpsConnection delivery.Connection    `json:"gitops_connection"`
	BuildRequest     delivery.BuildRequest  `json:"build_request"`
	GitOpsRequest    delivery.GitOpsRequest `json:"gitops_request"`
}

// EnvironmentSelection is a CAS token for desired intent, independent of runtime evidence.
type EnvironmentSelection struct {
	CompositionID string `json:"composition_id"`
	OperationID   string `json:"operation_id"`
	Generation    uint64 `json:"generation"`
}

// FeatureUpdateRequest is the durable, exact input receipt of one feature patch.
type FeatureUpdateRequest struct {
	EnvironmentID     string                `json:"environment_id"`
	RevisionIDs       []string              `json:"revision_ids"`
	Name              string                `json:"name,omitempty"`
	IdempotencyKey    string                `json:"idempotency_key"`
	ExpectedSelection *EnvironmentSelection `json:"expected_selection"`
}
type ExternalOperation struct {
	ReleaseNotesIntentHash     string                       `json:"release_notes_intent_hash,omitempty"`
	Intelligence               *IntelligenceTask            `json:"intelligence,omitempty"`
	DevRestorationUnapproved   bool                         `json:"dev_restoration_unapproved,omitempty"`
	DevRestoration             *DevRestorationProof         `json:"dev_restoration,omitempty"`
	DevRestorationPlan         *DevRestorationPlan          `json:"dev_restoration_plan,omitempty"`
	DevRestorationConfirmation *DevRestorationConfirmation  `json:"dev_restoration_confirmation,omitempty"`
	DevRestorationVerification *DevRestorationVerification  `json:"dev_restoration_verification,omitempty"`
	DevRestorationRelease      *DevRestorationRelease       `json:"dev_restoration_release,omitempty"`
	DevRestorationAvailability []DevBaselineComponentResult `json:"dev_restoration_availability,omitempty"`

	DevBaseline               *DevBaselineProof          `json:"dev_baseline,omitempty"`
	DevBaselineResult         *DevBaselineResult         `json:"dev_baseline_result,omitempty"`
	DevRuntime                *DevRuntimeProof           `json:"dev_runtime,omitempty"`
	DevRuntimeResult          *DevRuntimeResult          `json:"dev_runtime_result,omitempty"`
	DevActivation             *DevActivationProof        `json:"dev_activation,omitempty"`
	DevActivationGroupID      string                     `json:"dev_activation_group_id,omitempty"`
	DevActivationBatch        *delivery.GitOpsBatchApply `json:"dev_activation_batch,omitempty"`
	DevActivationIntentHash   string                     `json:"dev_activation_intent_hash,omitempty"`
	DevActivationPRHash       string                     `json:"dev_activation_pr_hash,omitempty"`
	DevActivationResultHash   string                     `json:"dev_activation_result_hash,omitempty"`
	ReservationMutationIntent string                     `json:"reservation_mutation_intent,omitempty"`
	ReservationEpoch          uint64                     `json:"reservation_epoch"`
	DevReservation            *DevReservationProof       `json:"dev_reservation,omitempty"`
	ReservationQuarantined    bool                       `json:"reservation_quarantined,omitempty"`
	MainCandidate             *MainCandidateProof        `json:"main_candidate,omitempty"`
	SourceRetentionOriginID   string                     `json:"source_retention_origin_id,omitempty"`
	SourceRetentionParentID   string                     `json:"source_retention_parent_id,omitempty"`

	FeatureUpdate *FeatureUpdateRequest `json:"feature_update,omitempty"`

	RegistryObservation *WorkerInputs               `json:"registry_observation,omitempty"`
	CheckPublication    *CheckPublication           `json:"check_publication,omitempty"`
	RequestKey          string                      `json:"request_key,omitempty"`
	RequestHash         string                      `json:"request_hash,omitempty"`
	Native              *NativeDelivery             `json:"native,omitempty"`
	GitOpsPR            *delivery.GitOpsPullRequest `json:"gitops_pr,omitempty"`
	ExistingArtifact    *DeliveryArtifact           `json:"existing_artifact,omitempty"`
	PreparedDeployments []DeliverySnapshot          `json:"prepared_deployments,omitempty"`
	ParentID            string                      `json:"parent_id,omitempty"`
	ChildIDs            []string                    `json:"child_ids,omitempty"`
	IntegrationIDs      []string                    `json:"integration_ids,omitempty"`
	CompositionSnapshot *Composition                `json:"composition_snapshot,omitempty"`
	Sources             []FlowSource                `json:"sources,omitempty"`
	BuildOnly           bool                        `json:"build_only,omitempty"`
	ReleaseCandidateID  string                      `json:"release_candidate_id,omitempty"`

	DeploymentState string     `json:"deployment_state"`
	RequestedBy     string     `json:"requested_by"`
	StartedAt       *time.Time `json:"started_at,omitempty"`
	CurrentStep     string     `json:"current_step"`
	Error           string     `json:"error,omitempty"`
	Meta
	Kind           string                   `json:"kind"`
	IntegrationID  string                   `json:"integration_id"`
	RepositoryID   string                   `json:"repository_id,omitempty"`
	EnvironmentID  string                   `json:"environment_id,omitempty"`
	ApplicationID  string                   `json:"application_id,omitempty"`
	Status         string                   `json:"status"`
	Phase          string                   `json:"phase"`
	Detail         string                   `json:"detail"`
	Snapshot       *DeliverySnapshot        `json:"snapshot,omitempty"`
	ExpectedDigest string                   `json:"expected_digest,omitempty"`
	Artifact       *delivery.ArtifactResult `json:"artifact,omitempty"`
	Run            *delivery.RunResult      `json:"run,omitempty"`
	GitOpsBase     *delivery.GitOpsSnapshot `json:"gitops_base,omitempty"`
	GitOpsResult   *delivery.GitOpsResult   `json:"gitops_result,omitempty"`
	Attempts       int                      `json:"attempts"`
	NextAttemptAt  time.Time                `json:"next_attempt_at"`
	LeaseOwner     string                   `json:"lease_owner,omitempty"`
	LeaseUntil     time.Time                `json:"lease_until"`
	FinishedAt     *time.Time               `json:"finished_at,omitempty"`
}

// Connections lists the connections an operation was planned with. Refreshes
// record none; they use the current one of their repositories.
func (op ExternalOperation) Connections() []delivery.Connection {
	var out []delivery.Connection
	for _, snap := range op.PreparedDeployments {
		out = append(out, snap.SourceConnection, snap.GitOpsConnection)
	}
	if op.Snapshot != nil {
		out = append(out, op.Snapshot.SourceConnection, op.Snapshot.GitOpsConnection)
	}
	for _, source := range op.Sources {
		out = append(out, source.Connection)
	}
	if op.CheckPublication != nil {
		out = append(out, op.CheckPublication.Connection)
	}
	if op.DevActivation != nil {
		for _, group := range op.DevActivation.Groups {
			out = append(out, group.Connection)
		}
	}
	if op.DevRestoration != nil {
		for _, effect := range op.DevRestoration.Effects {
			out = append(out, effect.Connection)
		}
	}
	return slices.DeleteFunc(out, func(c delivery.Connection) bool { return c == delivery.Connection{} })
}

// CheckPublication is a server-frozen destination and bounded provider intent.
// The passive worker operation remains solely an execution projection.
type CheckPublication struct {
	JobID                string                        `json:"job_id"`
	WorkerOperationID    string                        `json:"worker_operation_id"`
	Inputs               WorkerInputs                  `json:"inputs"`
	InputHash            string                        `json:"input_hash"`
	Source               RepositoryBinding             `json:"source"`
	Connection           delivery.Connection           `json:"connection"`
	ProviderRepositoryID int64                         `json:"provider_repository_id,omitempty"`
	Identity             delivery.CheckRunIdentity     `json:"identity"`
	FinalizeDeadline     time.Time                     `json:"finalize_deadline"`
	Observations         int                           `json:"observations"`
	Intent               *delivery.CheckRunWrite       `json:"intent,omitempty"`
	IntentHash           string                        `json:"intent_hash,omitempty"`
	Observed             *delivery.CheckRunObservation `json:"observed,omitempty"`
}
type OperationStep struct {
	Meta
	OperationID string            `json:"operation_id"`
	Phase       string            `json:"phase"`
	Status      string            `json:"status"`
	Detail      string            `json:"detail"`
	Evidence    map[string]string `json:"evidence,omitempty"`
}

// RegisteredRepository is instance-wide identity; Repository remains a stable
// product attachment projection for backwards compatibility.
type RegisteredRepository struct {
	ProviderAPIURL string   `json:"provider_api_url"`
	ConnectionIDs  []string `json:"connection_ids"`
	Meta
	DefaultProductID     string               `json:"default_product_id,omitempty"`
	ConnectionID         string               `json:"connection_id"`
	ProviderRepositoryID int64                `json:"provider_repository_id"`
	FullName             string               `json:"full_name"`
	DefaultBranch        string               `json:"default_branch"`
	URL                  string               `json:"url"`
	Private              bool                 `json:"private"`
	ObservedAt           time.Time            `json:"observed_at"`
	ProviderKind         string               `json:"provider_kind,omitempty"`
	BaseURL              string               `json:"base_url,omitempty"`
	ConnectionRef        string               `json:"connection_ref,omitempty"`
	CurrentLocation      *RepositoryLocation  `json:"current_location,omitempty"`
	LocationHistory      []RepositoryLocation `json:"location_history,omitempty"`
}

// RepositoryLocation is an append-only provider address for the stable registry ID.
type RepositoryLocation struct {
	ProviderKind      string     `json:"provider_kind"`
	BaseURL           string     `json:"base_url"`
	ProviderProjectID int64      `json:"provider_project_id,omitempty"`
	Path              string     `json:"path"`
	ConnectionRef     string     `json:"connection_ref"`
	URL               string     `json:"url,omitempty"`
	VerifiedAt        time.Time  `json:"verified_at"`
	RetiredAt         *time.Time `json:"retired_at,omitempty"`
}
type ConnectionGrant struct {
	Meta
	ConnectionID string `json:"connection_id"`
}

type DeliveryArtifact struct {
	Provenance string          `json:"provenance,omitempty"`
	Native     *NativeArtifact `json:"native,omitempty"`
	Meta
	OperationID     string                `json:"operation_id"`
	ApplicationID   string                `json:"application_id"`
	RepositoryID    string                `json:"repository_id"`
	SourceCommit    string                `json:"source_commit"`
	ImageRepository string                `json:"image_repository"`
	Tag             string                `json:"tag"`
	Digest          string                `json:"digest"`
	Availability    string                `json:"availability"`
	ObservedAt      time.Time             `json:"observed_at"`
	BuildRequest    delivery.BuildRequest `json:"build_request"`
	BuildRunID      int64                 `json:"build_run_id"`
}
type DeliveryBuildRun struct {
	Meta
	OperationID   string                `json:"operation_id"`
	ApplicationID string                `json:"application_id"`
	Request       delivery.BuildRequest `json:"request"`
	Result        delivery.RunResult    `json:"result"`
}
