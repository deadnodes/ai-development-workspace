package delivery

import (
	"context"
	"time"
)

type RuntimeTarget struct {
	ProductID, EnvironmentID, ApplicationID string
	Target                                  string // Stable cluster/Flux/workload identity; empty for legacy observers.
}
type RuntimeEvidence struct {
	Healthy bool
	Details string
}
type RuntimeObserver interface {
	TargetIdentity() RuntimeTarget
	Observe(context.Context, string, string) RuntimeEvidence
}

// RuntimeSnapshotObserver reads configured workloads independently of deployments
// initiated by this control plane. Snapshot errors never imply a healthy runtime.
type RuntimeSnapshotObserver interface {
	TargetIdentity() RuntimeTarget
	Snapshot(context.Context) RuntimeSnapshot
}
type RuntimeSnapshot struct {
	Context            string                 `json:"context,omitempty"`
	ProductID          string                 `json:"product_id"`
	EnvironmentID      string                 `json:"environment_id"`
	ApplicationID      string                 `json:"application_id"`
	ObservedAt         time.Time              `json:"observed_at"`
	Namespace          string                 `json:"namespace"`
	Deployment         string                 `json:"deployment"`
	Container          string                 `json:"container"`
	WorkloadImage      string                 `json:"workload_image"`
	Generation         int64                  `json:"generation"`
	ObservedGeneration int64                  `json:"observed_generation"`
	DesiredReplicas    int                    `json:"desired_replicas"`
	Health             string                 `json:"health"`
	Pods               []RuntimePod           `json:"pods"`
	Flux               *RuntimeFluxSnapshot   `json:"flux,omitempty"`
	ArgoCD             *RuntimeArgoCDSnapshot `json:"argocd,omitempty"`
	Errors             []string               `json:"errors"`
}
type RuntimeArgoCDSnapshot struct {
	Namespace     string                 `json:"namespace"`
	Application   string                 `json:"application"`
	SyncStatus    string                 `json:"sync_status"`
	HealthStatus  string                 `json:"health_status"`
	HealthMessage string                 `json:"health_message,omitempty"`
	Revision      string                 `json:"revision"`
	Revisions     []string               `json:"revisions,omitempty"`
	Images        []string               `json:"images"`
	Operation     RuntimeArgoCDOperation `json:"operation"`
	ReconciledAt  string                 `json:"reconciled_at,omitempty"`
	History       []RuntimeArgoCDHistory `json:"history"`
	Status        string                 `json:"status"`
	Error         string                 `json:"error,omitempty"`
}
type RuntimeArgoCDOperation struct {
	Phase      string   `json:"phase,omitempty"`
	Message    string   `json:"message,omitempty"`
	StartedAt  string   `json:"started_at,omitempty"`
	FinishedAt string   `json:"finished_at,omitempty"`
	Revision   string   `json:"revision,omitempty"`
	Revisions  []string `json:"revisions,omitempty"`
}
type RuntimeArgoCDHistory struct {
	ID              int64    `json:"id"`
	Revision        string   `json:"revision"`
	Revisions       []string `json:"revisions,omitempty"`
	DeployedAt      string   `json:"deployed_at"`
	DeployStartedAt string   `json:"deploy_started_at,omitempty"`
	InitiatedBy     string   `json:"initiated_by,omitempty"`
	Automated       bool     `json:"automated"`
}
type RuntimePod struct {
	Name    string `json:"name"`
	UID     string `json:"uid"`
	Phase   string `json:"phase"`
	Image   string `json:"image"`
	ImageID string `json:"image_id"`
	Ready   bool   `json:"ready"`
}
type RuntimeFluxSnapshot struct {
	Revision string `json:"revision"`
	Status   string `json:"status"`
	Error    string `json:"error,omitempty"`
}

// RuntimeVerificationScope identifies operator-declared complete workload coverage.
// BindingHash is an opaque fingerprint of the resolved endpoint and TLS/auth binding;
// URLs, credentials and their paths must never appear in this structure.
type RuntimeVerificationScope struct {
	ProductID         string `json:"product_id"`
	EnvironmentID     string `json:"environment_id"`
	ApplicationID     string `json:"application_id"`
	Context           string `json:"context"`
	Namespace         string `json:"namespace"`
	Deployment        string `json:"deployment"`
	Container         string `json:"container"`
	FluxNamespace     string `json:"flux_namespace"`
	Kustomization     string `json:"kustomization"`
	VerificationGroup string `json:"verification_group"`
	BindingHash       string `json:"binding_hash"`
}
type RuntimeVerificationObserver interface {
	RuntimeSnapshotObserver
	RuntimeVerificationScope() (RuntimeVerificationScope, error)
}
