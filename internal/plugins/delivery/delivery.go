// Package delivery describes existing deployment and release surfaces.
package delivery

import (
	"time"

	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugin"
)

func New(configured bool) plugin.Plugin {
	return plugin.Plugin{
		ID: "delivery", Title: "Delivery", About: "Deployments, compositions, releases and runtime evidence.",
		Needs: []string{"builds"}, InUse: func(st *domain.State) bool { return configured || InUse(st) }, Busy: Busy,
		Owns: plugin.Owns{
			Commands: []string{"configure_environment", "deploy_integration", "deploy_existing_artifact", "plan_composition", "select_composition", "assemble_environment", "update_environment_feature", "reconcile_composition", "claim_composition_conflict", "record_conflict_resolution", "verify_conflict_resolution", "record_runtime_observation", "reserve_candidate_dev", "capture_candidate_dev_baseline", "deploy_candidate_dev", "verify_candidate_dev_runtime", "release_candidate_dev", "request_candidate_dev_restoration", "confirm_candidate_dev_restoration", "verify_candidate_dev_restoration", "release_candidate_dev_after_restoration", "prepare_release_candidate", "promote_release_candidate", "create_test_scenario", "revise_test_scenario", "record_scenario_run", "plan_release", "record_release", "create_hotfix", "refresh_environment_runtime", "cancel_native_delivery"},
			Tools:    []string{"deploy_build", "close_deployment", "reconcile_deployment", "get_deployment", "list_deployments", "deploy_integration", "deploy_existing_artifact", "refresh_environment_runtime", "get_environment_state", "get_runtime_report", "request_prod_promotion", "get_prod_promotion", "list_prod_promotions", "request_candidate_dev_restoration", "confirm_candidate_dev_restoration", "verify_candidate_dev_restoration", "release_candidate_dev_after_restoration", "capture_candidate_dev_baseline", "verify_candidate_dev_runtime", "deploy_candidate_dev", "reserve_candidate_dev", "release_candidate_dev", "update_environment_feature", "assemble_environment", "claim_composition_conflict", "record_conflict_resolution", "verify_conflict_resolution", "reconcile_composition", "prepare_release_candidate", "promote_release_candidate", "create_hotfix", "record_runtime_observation", "create_test_scenario", "revise_test_scenario", "record_scenario_run"},
			Routes:   []string{"POST /api/deployments", "POST /api/deployments/{id}/close", "POST /api/deployments/{id}/reconcile", "GET /api/deployments/{id}", "GET /api/deployments", "POST /api/integrations/{id}/deploy", "GET /api/environments/{id}/state", "GET /api/runtime-reports", "POST /api/runtime-reports", "POST /api/prod-promotions", "GET /api/prod-promotions", "GET /api/prod-promotions/{id}", "POST /api/prod-promotions/claim", "POST /api/prod-promotions/{id}/heartbeat", "POST /api/prod-promotions/{id}/result", "POST /api/products/{id}/candidate-dev/request-restoration", "POST /api/products/{id}/candidate-dev/confirm-restoration", "POST /api/products/{id}/candidate-dev/verify-restoration", "POST /api/products/{id}/candidate-dev/release-after-restoration", "POST /api/products/{id}/candidate-dev/capture-baseline", "POST /api/products/{id}/candidate-dev/verify-runtime", "POST /api/products/{id}/candidate-dev/deploy", "POST /api/products/{id}/candidate-dev/reserve", "POST /api/products/{id}/candidate-dev/release", "POST /api/features/{id}/update-environment", "POST /api/products/{id}/assemble-environment", "POST /api/products/{id}/conflicts/claim", "POST /api/products/{id}/conflicts/resolution", "POST /api/products/{id}/conflicts/verify", "POST /api/compositions/{id}/reconcile", "POST /api/release-candidates", "POST /api/release-candidates/{id}/promote", "POST /api/features/{id}/hotfix", "POST /api/operations/{id}/runtime", "POST /api/test-scenarios", "POST /api/test-scenarios/revisions", "POST /api/scenario-runs"},
			Skills:   []string{"rcp-delivery"},
			Statuses: []string{"deployment", "runtime_comparison", "runtime_health", "composition_conflict", "scenario_result", "composition", "release", "deployment_state"},
		},
	}
}

func OperationKind(kind string) bool {
	switch kind {
	case "DEPLOY", "COMPOSE", "RELEASE_CANDIDATE", "RELEASE_PROMOTION", "REFRESH_RUNTIME", "DEV_RESERVATION", "DEV_RESERVATION_RELEASE", "DEV_CANDIDATE_BASELINE_CAPTURE", "DEV_CANDIDATE_DEPLOY", "DEV_CANDIDATE_RUNTIME_VERIFY", "DEV_CANDIDATE_RESTORATION", "DEV_RESTORATION_CONFIRMATION", "DEV_RESTORATION_VERIFICATION", "DEV_RESTORATION_RELEASE":
		return true
	}
	return false
}

func InUse(st *domain.State) bool {
	if len(st.Deployments)+len(st.DeploymentReceipts)+len(st.EnvironmentBindings)+len(st.DeliveryArtifacts)+len(st.Compositions)+len(st.CompositionConflicts)+len(st.ProdPromotions)+len(st.ScenarioVersions)+len(st.ScenarioRuns)+len(st.RuntimeSnapshots)+len(st.RuntimeObservations)+len(st.ArgoCDSyncEvents)+len(st.Releases) > 0 {
		return true
	}
	for _, op := range st.Operations {
		if OperationKind(op.Kind) || domain.IsRestorationOperation(op) {
			return true
		}
	}
	return false
}

func Busy(st *domain.State, productID string) string {
	for _, d := range st.Deployments {
		if (productID == "" || d.ProductID == productID) && d.Status != "SUCCEEDED" && d.Status != "FAILED" {
			return "deployment " + d.ID
		}
	}
	for _, p := range st.ProdPromotions {
		if (productID == "" || p.ProductID == productID) && p.ClaimID != "" && p.FinishedAt == nil && p.LeaseExpiresAt != nil && !time.Now().After(*p.LeaseExpiresAt) {
			return "production promotion " + p.ID
		}
	}
	for _, op := range st.Operations {
		if productID != "" && op.ProductID != productID || !OperationKind(op.Kind) && !domain.IsRestorationOperation(op) {
			continue
		}
		if op.Kind == "DEV_RESERVATION" {
			released := false
			for _, receipt := range st.Operations {
				if domain.ValidRestorationRelease(st, receipt, op) || receipt.Kind == "DEV_RESERVATION_RELEASE" && receipt.Status == "SUCCEEDED" && receipt.Phase == "RELEASED" && receipt.ProductID == op.ProductID && receipt.EnvironmentID == op.EnvironmentID && receipt.DevReservation != nil && receipt.DevReservation.ReservationOperationID == op.ID {
					released = true
					break
				}
			}
			if !released {
				return "candidate Dev reservation " + op.ID
			}
		}
		if !domain.TerminalOperation(op.Status) {
			return "operation " + op.ID
		}
	}
	return ""
}
