// Package builds describes the existing build, registry, and native worker surfaces.
package builds

import (
	"fmt"

	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugin"
)

func New(configured bool) plugin.Plugin {
	return plugin.Plugin{
		ID: "builds", Title: "Builds", About: "Build pipelines, registry and native worker records.",
		InUse: func(st *domain.State) bool { return configured || InUse(st) }, Busy: Busy,
		Owns: plugin.Owns{
			Commands: []string{"configure_component", "queue_worker_job", "cancel_worker_job", "reconcile_worker_job", "queue_worker_publication", "reconcile_worker_publication", "refresh_registry_inventory", "pin_artifact", "release_artifact_pin", "configure_artifact_retention", "configure_publication", "record_package_artifact"},
			Tools:    []string{"queue_build", "get_build", "cancel_build", "close_build", "list_builds", "list_build_profiles", "sign_artifact", "list_signatures", "get_artifact_retention", "get_worker_job", "get_worker_history"},
			Routes:   []string{"POST /api/builds", "GET /api/builds", "GET /api/builds/{id}", "POST /api/builds/{id}/cancel", "POST /api/builds/{id}/close", "GET /api/build-profiles", "POST /api/signatures", "GET /api/signatures", "GET /api/public/prod-signatures/{digest}", "GET /api/products/{id}/retention", "GET /api/worker-jobs/{id}", "GET /api/worker-history", "/api/worker/", "POST /api/worker/claim", "POST /api/worker/heartbeat", "POST /api/worker/report", "POST /api/worker/start"},
			Statuses: []string{"build", "signing", "worker_job", "worker_attempt", "artifact_availability"},
		},
	}
}

// These collections have only build, registry or native-worker records.
func InUse(st *domain.State) bool {
	if len(st.Builds)+len(st.BuildReceipts)+len(st.ComponentBuilds)+len(st.DeliveryBuildRuns)+len(st.ArtifactSignatures)+len(st.RegistryInventories)+len(st.ArtifactPins)+len(st.NativeQuarantines)+len(st.WorkerJobs)+len(st.WorkerAttempts)+len(st.PublicationTargets)+len(st.PackageArtifacts) > 0 {
		return true
	}
	for _, op := range st.Operations {
		if op.Kind == domain.WorkerOperationKind || op.Kind == domain.RegistryObserveOperationKind || op.Kind == "CHECK_PUBLICATION" {
			return true
		}
	}
	return false
}

func Busy(st *domain.State, productID string) string {
	for _, b := range st.Builds {
		if (productID == "" || b.ProductID == productID) && b.Status != "SUCCEEDED" && b.Status != "FAILED" && b.Status != "CANCELLED" {
			return fmt.Sprintf("build %s (%s)", b.ID, b.ProfileID)
		}
	}
	for _, j := range st.WorkerJobs {
		if (productID == "" || j.ProductID == productID) && j.Status != "SUCCEEDED" && j.Status != "FAILED" && j.Status != "CANCELLED" && j.Status != "DEADLINE_EXCEEDED" {
			return "worker job " + j.ID
		}
	}
	for _, op := range st.Operations {
		if (productID == "" || op.ProductID == productID) && (op.Kind == domain.WorkerOperationKind || op.Kind == domain.RegistryObserveOperationKind || op.Kind == "CHECK_PUBLICATION") && !domain.TerminalOperation(op.Status) {
			return "operation " + op.ID
		}
	}
	return ""
}
