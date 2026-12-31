package transport

import (
	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugin"
	"slices"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

// CommandSchema is shared by HTTP discovery and MCP. The domain remains the
// authority for relationship and lifecycle validation.
func CommandSchema() map[string]any { return CommandSchemaFor(nil) }

func CommandSchemaFor(enabled []plugin.Plugin) map[string]any {
	return CommandSchemaWith(enabled, nil)
}

func CommandSchemaWith(enabled, all []plugin.Plugin) map[string]any {
	str := func() map[string]any { return map[string]any{"type": "string"} }
	props := map[string]any{}
	for _, k := range strings.Fields("action actor id product_id feature_id integration_id gate_id check_id result_id") {
		props[k] = str()
	}
	props["actor"] = map[string]any{"type": "string", "minLength": 1, "description": "Attribution; defaults to agent for legacy commands. Restoration requires explicit attribution. This is not authentication."}
	data := map[string]any{}
	codeDocument, err := jsonschema.For[domain.CodeIndex](nil)
	if err != nil {
		panic(err)
	}
	data["document"] = codeDocument
	for _, k := range strings.Fields("idempotency_key request_key recipe_id recipe_revision recipe_hash config_revision deadline outcome conflict_id name description title problem goal context owner assignee objective rationale status body reason current commit deployment session environment_id mechanism instructions result observations logs severity url provider notes repository_id path cluster namespace branch base_commit head_commit private_key_ref owner api_url registry_credential_ref connection_id full_name role default_branch application_id workflow image_repository workflow_ref purpose ref image_field digest_field revision_id artifact_id expected_digest team contact component_id external_system_id type base_branch finding_id gitops_commit artifact_digest details scenario_id scenario_version_id composition_id candidate_operation_id kind format registry_url package_name publication_target_id source_commit source_sha version checksum uri build_url visibility user_id completed_at plugin_id build_job_id token_ref ca_ref base_url") {
		data[k] = str()
	}
	data["enabled"] = map[string]any{"type": "boolean"}
	for _, p := range enabled {
		for _, action := range p.Actions {
			for name, property := range action.Properties {
				data[name] = property
			}
		}
	}
	data["task_kind"] = map[string]any{"type": "string", "enum": []string{"annotation", "summary", "log_summary", "release_notes", "conflict_patch"}}
	data["previous_release_id"] = str()
	data["previous_release_ids"] = map[string]any{"type": "object", "maxProperties": 20, "additionalProperties": str()}
	data["head_sha"] = str()
	data["intelligence_task_id"] = str()
	data["excerpts"] = map[string]any{"type": "array", "maxItems": 10, "items": map[string]any{"type": "string", "maxLength": 16384}}
	conflictFiles := map[string]any{"type": "array", "minItems": 1, "maxItems": 3, "items": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"path", "base", "ours", "theirs"}, "properties": map[string]any{"path": str(), "base": str(), "ours": str(), "theirs": str()}}}
	data["files"] = map[string]any{"anyOf": []any{conflictFiles, map[string]any{"type": "object", "additionalProperties": str()}}}
	data["orchestrator_skill"], data["worker_skill"] = str(), str()
	data["digest"] = str()
	data["merge_request"] = map[string]any{"type": "integer", "minimum": 1, "description": "Merge request number in the repository."}
	data["merge_request"] = map[string]any{"anyOf": []any{data["merge_request"], str()}}
	data["rejected"] = map[string]any{"type": "array", "maxItems": 8, "items": map[string]any{"type": "object", "required": []string{"option", "reason"}, "properties": map[string]any{"option": str(), "reason": str()}, "additionalProperties": false}}
	for _, field := range []string{"forced_by", "decided_by", "replaces"} {
		data[field] = str()
	}
	data["paths"] = map[string]any{"type": "array", "maxItems": 20, "items": str()}
	data["automatic"] = map[string]any{"type": "boolean", "description": "Drop the manual decision and let the rules link the record again."}
	data["reservation_operation_id"] = str()
	data["activation_operation_id"] = str()
	data["restoration_operation_id"] = str()
	data["restoration_verification_operation_id"] = str()
	data["expected_plan_hash"] = str()
	data["expected_selection"] = map[string]any{"type": "object", "additionalProperties": false, "required": []string{"composition_id", "operation_id", "generation"}, "properties": map[string]any{"composition_id": str(), "operation_id": str(), "generation": map[string]any{"type": "integer", "minimum": 0}}}
	data["idempotency_key"] = map[string]any{"type": "string", "minLength": 1, "maxLength": 128}
	data["execution_fence"] = map[string]any{"type": "integer", "minimum": 1}
	for _, field := range strings.Fields("question_id recommendation rationale from_feature_id to_feature_id dependency_id decision approval_question_id idea_promotion") {
		data[field] = str()
	}
	object := func(fields map[string]any, required ...string) map[string]any {
		return map[string]any{"type": "object", "properties": fields, "required": required, "additionalProperties": false}
	}
	decisionFields := func() map[string]any {
		return map[string]any{
			"rejected":  map[string]any{"type": "array", "maxItems": 8, "items": object(map[string]any{"option": map[string]any{"type": "string", "minLength": 1, "maxLength": 200}, "reason": map[string]any{"type": "string", "minLength": 1, "maxLength": 400}}, "option", "reason")},
			"forced_by": map[string]any{"type": "string", "maxLength": 1000}, "decided_by": map[string]any{"type": "string", "maxLength": 200}, "replaces": str(),
			"paths":         map[string]any{"type": "array", "maxItems": 20, "items": map[string]any{"type": "string", "minLength": 1, "maxLength": 512}},
			"merge_request": map[string]any{"type": "string", "maxLength": 512},
		}
	}
	enum := func(values ...string) map[string]any { return map[string]any{"type": "string", "enum": values} }
	data["accept"] = map[string]any{"type": "boolean"}
	data["priority"] = map[string]any{"type": []string{"integer", "null"}}
	data["context_refs"] = map[string]any{"type": "array", "items": str(), "maxItems": 50}
	data["options"] = map[string]any{"type": "array", "maxItems": 20, "items": object(map[string]any{"id": str(), "label": str(), "consequence": str()}, "id", "label", "consequence")}
	data["answers"] = map[string]any{"type": "array", "minItems": 1, "maxItems": 50, "items": object(map[string]any{"question_id": str(), "text": str(), "option_id": str(), "override": map[string]any{"type": "boolean"}, "validation": object(map[string]any{"verdict": enum("consistent", "contradicts", "unclear"), "note": str()}, "verdict", "note")}, "question_id", "text", "validation")}
	data["jira_keys"] = map[string]any{"type": "array", "items": str(), "maxItems": 50, "description": "Jira issue keys used to match work; keys only, not links."}
	data["add_jira_keys"] = map[string]any{"type": "array", "items": str(), "minItems": 1, "maxItems": 50, "description": "update_feature only: Jira issue keys to add to the keys the Feature already has."}
	jiraIssue := object(map[string]any{"key": str(), "title": str(), "title_source": enum("jira"), "role": enum("", "idea", "part", "fix", "test"), "status": str(), "status_source": enum("jira")}, "key")
	data["jira_issues"] = map[string]any{"type": "array", "maxItems": 50, "items": jiraIssue, "description": "Feature issue details. Status is text read from Jira; status_at is set by the server. title_source or status_source \"jira\" without the value hands the stored value over to RCP."}
	fillItem := object(map[string]any{"title": str(), "problem": str(), "goal": str(), "context": str(), "requirements": map[string]any{"type": "array", "items": str()}, "jira_keys": map[string]any{"type": "array", "minItems": 1, "items": str()}, "jira_issues": map[string]any{"type": "array", "maxItems": 50, "items": jiraIssue}, "status": enum("active", "planned", "completed"), "completed_at": str()}, "title", "problem", "goal", "jira_keys", "status")
	// Unknown fields reach the per-item check, which names them.
	fillItem["additionalProperties"] = true
	data["items"] = map[string]any{"type": "array", "minItems": 1, "maxItems": 20, "items": fillItem}
	for _, k := range strings.Fields("resolution_conflict_ids result_ids requirements constraints repositories dependencies acceptance_criteria working_areas remaining completed next warnings integration_ids gate_ids excluded_integration_ids interfaces contracts external_system_ids relationship_ids preconditions expected_outcomes finding_ids revision_ids") {
		data[k] = map[string]any{"type": "array", "items": str()}
	}
	for _, k := range []string{"blocking", "blocks_release", "allow_deploy", "rebuild_missing", "healthy", "force", "keep_current", "approve", "approve_main_update", "auto_refresh", "dry_run", "attach_repositories", "reviewed"} {
		data[k] = map[string]any{"type": "boolean"}
	}
	for _, k := range []string{"app_id", "installation_id", "max_attempts", "keep_last", "keep_previous"} {
		data[k] = map[string]any{"type": "integer"}
	}
	data["parameters"] = map[string]any{"type": "object", "additionalProperties": map[string]any{"anyOf": []any{str(), map[string]any{"type": "integer"}, map[string]any{"type": "boolean"}}}, "description": "Nonsecret typed parameters; worker recipes validate their exact approved schema."}
	for _, k := range []string{"source_commits", "artifact_digests", "gitops_commits"} {
		data[k] = map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}}
	}
	data["evidence"] = map[string]any{"type": "array", "items": str()}
	data["inputs"] = map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}}
	data["gitops_mode"] = map[string]any{"type": "string", "enum": []string{"DIRECT", "PR"}}
	data["position"] = map[string]any{"type": "integer"}
	data["steps"] = map[string]any{"type": "array", "items": str()}
	for _, k := range []string{"desired", "reconciled", "runtime", "composition"} {
		data[k] = map[string]any{"type": "object", "additionalProperties": true}
	}
	for k, fields := range map[string]string{"branches": "repository_id name", "commits": "repository_id sha", "artifacts": "kind url label", "pull_requests": "repository_id id url status"} {
		item := map[string]any{}
		for _, f := range strings.Fields(fields) {
			item[f] = str()
		}
		if k == "pull_requests" {
			item["status"] = map[string]any{"type": "string", "enum": domain.StatusCatalog()["pull_request"]}
		}
		data[k] = map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": item, "additionalProperties": false}}
	}
	// Existing integration edits use repository/SHA objects; immutable revision
	// capture uses an ordered list of commit SHAs. Domain validates per action.
	data["commits"] = map[string]any{"anyOf": []any{data["commits"], map[string]any{"type": "array", "items": str()}}}
	component := map[string]any{}
	for _, key := range []string{"application_id", "base_ref", "base_commit", "target_branch"} {
		component[key] = str()
	}
	component["revision_ids"] = map[string]any{"type": "array", "items": str()}
	compositionComponents := map[string]any{"type": "array", "items": map[string]any{
		"type": "object", "properties": component, "additionalProperties": false,
		"required": []string{"application_id", "base_ref", "base_commit", "target_branch", "revision_ids"},
	}}
	scenarioComponent := map[string]any{}
	for _, key := range []string{"application_id", "operation_id", "source_sha", "artifact_digest", "deployment_evidence"} {
		scenarioComponent[key] = str()
	}
	data["main_sources"] = map[string]any{"type": "array", "minItems": 1, "maxItems": 20, "items": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"application_id", "main_sha", "native", "revisions"}, "properties": map[string]any{
		"application_id": str(), "main_sha": map[string]any{"type": "string", "pattern": "^[0-9a-f]{40}$"},
		"native":    map[string]any{"type": "object", "additionalProperties": false, "required": []string{"build_recipe_id", "publication_recipe_id", "parameters"}, "properties": map[string]any{"build_recipe_id": str(), "publication_recipe_id": str(), "parameters": data["parameters"]}},
		"revisions": map[string]any{"type": "array", "minItems": 1, "maxItems": 20, "items": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"revision_id", "pull_request_number", "verification_result_ids"}, "properties": map[string]any{"revision_id": str(), "pull_request_number": map[string]any{"type": "integer", "minimum": 1, "maximum": 2147483647}, "verification_result_ids": map[string]any{"type": "array", "minItems": 1, "maxItems": 100, "items": str()}}}},
	}}}
	data["components"] = map[string]any{"anyOf": []any{compositionComponents, map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": scenarioComponent, "additionalProperties": false, "required": []string{"application_id", "operation_id", "source_sha", "artifact_digest"}}}}}
	data["observations"] = map[string]any{"anyOf": []any{str(), map[string]any{"type": "array", "items": str()}}}
	data["role"] = map[string]any{"type": "string", "enum": domain.RepositoryRoles()}
	data["kind"] = enum(append(domain.ComponentKinds(), "question", "conflict", "decision", "owner_action")...)
	data["script"] = map[string]any{"type": "string", "maxLength": 16384}
	for _, field := range []string{"why", "blocks", "verify", "url", "look_for"} {
		data[field] = map[string]any{"type": "string", "maxLength": 2048}
	}
	data["harness"] = object(map[string]any{"kind": str(), "tmux_target": str(), "session_ref": str()}, "kind")
	for _, key := range []string{"idle_after_seconds", "wait_timeout_seconds", "owner_blocked_interval_seconds", "member_stale_after_seconds"} {
		data[key] = map[string]any{"type": "integer", "minimum": 0, "maximum": domain.MaxExecutionIdleSeconds}
	}
	data["format"] = map[string]any{"type": "string", "enum": domain.PublicationFormats()}
	data["note"] = map[string]any{"type": "string", "maxLength": 500}
	props["data"] = map[string]any{"type": "object", "properties": data, "additionalProperties": false}
	actions := []struct{ names, refs, required string }{
		{"queue_intelligence_task", "product_id", "task_kind request_key"},
		{"cancel_intelligence_task", "product_id id", ""},
		{"refresh_registry_inventory", "product_id", "application_id recipe_id recipe_revision recipe_hash config_revision request_key deadline"},
		{"pin_artifact", "product_id", "application_id image_repository digest purpose request_key"},
		{"set_product_idle_policy", "product_id", "idle_after_seconds wait_timeout_seconds owner_blocked_interval_seconds member_stale_after_seconds"},
		{"upsert_agent_skill", "product_id", "name description body"},
		{"delete_agent_skill", "product_id", "name"},
		{"set_product_agent_roles", "product_id", "orchestrator_skill worker_skill"},
		{"release_artifact_pin", "product_id id", "application_id"},
		{"queue_worker_publication", "product_id", "build_job_id component_id recipe_id recipe_revision recipe_hash config_revision request_key deadline"},
		{"reconcile_worker_publication", "product_id id", ""},
		{"queue_worker_job", "product_id integration_id", "request_key recipe_id recipe_revision recipe_hash config_revision revision_id source_sha deadline max_attempts parameters"},
		{"cancel_worker_job", "product_id id", ""},
		{"reconcile_worker_job", "product_id id", "outcome"},
		{"update_environment_feature", "feature_id", "environment_id revision_ids idempotency_key expected_selection"},
		{"assemble_environment", "product_id", "environment_id"},
		{"request_candidate_dev_restoration", "product_id actor", "reservation_operation_id request_key expected_selection"},
		{"confirm_candidate_dev_restoration", "product_id actor", "restoration_operation_id expected_plan_hash request_key expected_selection"},
		{"verify_candidate_dev_restoration", "product_id actor", "restoration_operation_id request_key expected_selection"},
		{"release_candidate_dev_after_restoration", "product_id actor", "restoration_operation_id restoration_verification_operation_id request_key expected_selection"},
		{"reserve_candidate_dev", "product_id", "candidate_operation_id environment_id request_key expected_selection"},
		{"deploy_candidate_dev", "product_id", "reservation_operation_id request_key expected_selection"},
		{"verify_candidate_dev_runtime", "product_id", "activation_operation_id request_key expected_selection"},
		{"capture_candidate_dev_baseline", "product_id", "reservation_operation_id request_key expected_selection"},
		{"release_candidate_dev", "product_id", "reservation_operation_id request_key expected_selection"},
		{"claim_composition_conflict", "product_id", "conflict_id"},
		{"record_conflict_resolution", "product_id", "conflict_id commit rationale"},
		{"verify_conflict_resolution", "product_id", "conflict_id result_ids"},
		{"create_integration_branch", "integration_id", "application_id base_commit approve"},
		{"protect_integration_revision", "integration_id", "application_id revision_id approve"},
		{"delete_product", "product_id", "name"},
		{"reconcile_composition", "id", ""},
		{"prepare_release_candidate", "product_id", "name environment_id"},
		{"promote_release_candidate", "id", "approve"},
		{"create_hotfix", "feature_id", "title objective"},
		{"record_runtime_observation", "id", "gitops_commit artifact_digest healthy environment_id details"},
		{"create_test_scenario", "product_id", "title objective mechanism steps expected_outcomes"},
		{"revise_test_scenario", "product_id", "scenario_id title objective mechanism steps expected_outcomes"},
		{"record_scenario_run", "product_id", "scenario_version_id components result"},
		{"create_external_system", "", "name"}, {"update_external_system", "id", ""}, {"create_system_relationship", "product_id", "external_system_id type"}, {"set_external_scope", "", ""},
		{"grant_connection", "product_id", "connection_id"},
		{"set_plugin", "", "plugin_id enabled"},
		{"set_product_plugin", "product_id", "plugin_id enabled"},
		{"create_github_connection", "", "name app_id installation_id private_key_ref owner"},
		{"create_gitlab_connection", "", "name base_url token_ref"},
		{"link_repository_history", "feature_id", "repository_id"},
		{"unlink_repository_history", "product_id", "repository_id"},
		{"import_repository", "product_id", "connection_id full_name role default_branch"},
		{"detach_repository", "product_id id", ""},
		{"classify_repository", "id", "role"},
		{"set_repository_default_product", "product_id id", ""},
		{"configure_publication", "product_id", "application_id format registry_url package_name"},
		{"record_package_artifact", "product_id", "application_id publication_target_id source_commit version checksum uri"},
		{"configure_artifact_retention", "product_id", "application_id keep_last keep_current keep_previous"},
		{"configure_component", "product_id", "application_id connection_id image_repository"},
		{"configure_environment", "product_id", "environment_id purpose connection_id repository_id ref path image_field application_id allow_deploy"},
		{"refresh_environment_runtime", "product_id", "environment_id"},
		{"refresh_integration_git", "integration_id", ""}, {"refresh_repository_git", "product_id", "repository_id"},
		{"deploy_integration", "integration_id", "environment_id"},
		{"cancel_native_delivery", "product_id id", ""},
		{"deploy_existing_artifact", "integration_id", "environment_id application_id revision_id artifact_id"},
		{"create_product", "", "name"}, {"adopt_product_ownership", "product_id", ""}, {"set_product_visibility", "product_id", "visibility"}, {"add_product_member remove_product_member", "product_id", "user_id"}, {"create_feature", "product_id", "title problem goal"}, {"fill_features", "product_id", "items"}, {"review_feature", "feature_id", ""}, {"update_feature", "feature_id", ""}, {"move_feature", "feature_id product_id", "dry_run"},
		{"ask_question", "feature_id", "title body kind"}, {"answer_questions", "", "answers"}, {"withdraw_question", "", "question_id reason"},
		{"set_idea_promotion", "product_id", "idea_promotion"}, {"request_idea_promotion", "feature_id", "rationale"},
		{"propose_dependency", "", "from_feature_id to_feature_id type rationale"}, {"decide_dependency", "", "dependency_id decision"}, {"request_dependency_decision", "", "dependency_id"},
		{"register_user_orchestrator", "", "harness"}, {"unregister_user_orchestrator", "", ""},
		{"assign_integration", "integration_id", "assignee"}, {"unassign_integration", "integration_id", ""},
		{"create_integration", "feature_id", "title objective"}, {"update_integration", "integration_id", ""},
		{"start_integration complete_integration", "integration_id", ""}, {"transition_integration", "integration_id", "status"},
		{"record_progress record_discovery add_blocker handoff", "feature_id", ""}, {"record_decision", "feature_id", "reason"},
		{"resolve_blocker resolve_finding", "id", "body"}, {"create_gate", "feature_id", "title reason integration_ids"},
		{"add_check", "gate_id", "title mechanism"}, {"record_check_result", "check_id", "result"},
		{"record_finding", "result_id", "title severity"}, {"create_environment", "product_id", "name"}, {"update_environment", "id", ""},
		{"create_application", "product_id", "name repository_id"},
		{"record_integration_revision", "integration_id", "repository_id branch base_commit head_commit commits"},
		{"plan_composition", "product_id", "environment_id name components"},
		{"select_composition", "id", ""},
		{"create_repository", "product_id", "name url"}, {"plan_release", "product_id", "name integration_ids"}, {"record_release", "product_id", "name environment_id integration_ids"},
		{"upsert_code_index", "product_id", "repository_id document"},
	}
	for _, p := range enabled {
		for _, action := range p.Actions {
			actions = append(actions, struct{ names, refs, required string }{action.Name, action.Scope, strings.Join(action.Required, " ")})
		}
	}
	var variants []any
	for _, a := range actions {
		for _, name := range strings.Fields(a.names) {
			if owner, owned := pluginOwned(all, "command", name); owned && !pluginActive(enabled, owner.ID) {
				continue
			}
			required := append([]string{"action", "data"}, strings.Fields(a.refs)...)
			branch := map[string]any{"properties": map[string]any{"action": map[string]any{"const": name}}, "required": required}
			if a.required != "" {
				branch["properties"].(map[string]any)["data"] = map[string]any{"required": strings.Fields(a.required)}
			}

			dataRule := map[string]any{}
			if a.required != "" {
				dataRule["required"] = strings.Fields(a.required)
			}
			switch name {
			case "set_plugin", "set_product_plugin":
				dataRule = object(map[string]any{"plugin_id": str(), "enabled": map[string]any{"type": "boolean"}}, "plugin_id", "enabled")
			case "upsert_code_index":
				dataRule["properties"] = map[string]any{"repository_id": str(), "document": codeDocument}
				dataRule["type"] = "object"
				dataRule["additionalProperties"] = false
				for _, field := range strings.Fields("id feature_id integration_id gate_id check_id result_id") {
					branch["properties"].(map[string]any)[field] = false
				}
			case "create_product":
				dataRule["properties"] = map[string]any{"visibility": map[string]any{"type": "string", "enum": []string{"shared", "private"}}}
			case "set_product_visibility":
				dataRule["properties"] = map[string]any{"visibility": map[string]any{"type": "string", "enum": []string{"shared", "private"}}}
			case "adopt_product_ownership", "add_product_member", "remove_product_member":
				dataRule["properties"] = map[string]any{"user_id": str()}
			case "assign_integration":
				dataRule["properties"] = map[string]any{"assignee": str(), "force": map[string]any{"type": "boolean"}}
			case "create_feature":
				dataRule["properties"] = map[string]any{"status": enum("planned", "active", "idea")}
			case "fill_features":
				dataRule = object(map[string]any{"items": map[string]any{"type": "array", "minItems": 1, "maxItems": 20, "items": fillItem}}, "items")
			case "configure_component", "create_application":
				dataRule["properties"] = map[string]any{"kind": enum(domain.ComponentKinds()...)}
			case "update_feature":
				dataRule["properties"] = map[string]any{"status": map[string]any{"type": "string", "enum": domain.StatusCatalog()["feature"]}, "completed_at": str()}
			case "review_feature":
				dataRule["properties"] = map[string]any{"reviewed": map[string]any{"type": "boolean"}}
			case "transition_integration":
				statuses := []string{}
				for _, status := range domain.StatusCatalog()["integration"] {
					if status != "released" {
						statuses = append(statuses, status)
					}
				}
				dataRule["properties"] = map[string]any{"status": map[string]any{"type": "string", "enum": statuses}}
			case "classify_repository":
				dataRule["properties"] = map[string]any{"role": enum(domain.RepositoryRoles()...), "note": map[string]any{"type": "string", "maxLength": 500}}
			case "import_repository", "create_repository":
				dataRule["properties"] = map[string]any{"note": map[string]any{"type": "string", "maxLength": 500}}
			case "move_feature":
				dataRule["properties"] = map[string]any{"dry_run": map[string]any{"type": "boolean"}, "attach_repositories": map[string]any{"type": "boolean"}}
			case "record_decision":
				dataRule["properties"] = decisionFields()
			case "link_repository_history", "unlink_repository_history":
				dataRule["properties"] = map[string]any{"merge_request": map[string]any{"type": "integer", "minimum": 1}}
			default:
				dataRule["properties"] = map[string]any{"status": false, "assignee": false}
			}
			if name == "pin_artifact" {
				dataRule["properties"].(map[string]any)["purpose"] = map[string]any{"type": "string", "enum": []string{"manual", "rollback"}}
			}
			if name == "record_check_result" {
				dataRule["properties"].(map[string]any)["result"] = map[string]any{"type": "string", "enum": domain.StatusCatalog()["check_result"]}
			}
			if name == "record_scenario_run" {
				dataRule["properties"].(map[string]any)["result"] = map[string]any{"type": "string", "enum": domain.StatusCatalog()["scenario_result"]}
			}
			if name == "record_progress" || name == "transition_integration" {
				if dataRule["properties"] == nil {
					dataRule["properties"] = map[string]any{}
				}
				dataRule["properties"].(map[string]any)["execution_fence"] = map[string]any{"type": "integer", "minimum": 1}
			} else {
				dataRule["not"] = map[string]any{"required": []string{"execution_fence"}}
			}
			if restorationAction(name) {
				exact := map[string]any{}
				for _, field := range strings.Fields(a.required) {
					exact[field] = data[field]
				}
				exact["request_key"] = map[string]any{"type": "string", "minLength": 16, "maxLength": 128}
				dataRule = map[string]any{"type": "object", "properties": exact, "required": strings.Fields(a.required), "additionalProperties": false}
				bp := branch["properties"].(map[string]any)
				bp["actor"] = map[string]any{"type": "string", "minLength": 1, "pattern": `\S`}
				bp["product_id"] = map[string]any{"type": "string", "minLength": 1, "pattern": `\S`}
				for _, field := range []string{"id", "feature_id", "integration_id", "gate_id", "check_id", "result_id"} {
					bp[field] = false
				}
			}
			if slices.Contains(domain.WorkActions, name) {
				fields := map[string]any{}
				optional := map[string]string{"ask_question": "options recommendation context_refs blocking script why blocks verify url look_for", "propose_dependency": "accept", "decide_dependency": "approval_question_id", "request_dependency_decision": "decision", "review_feature": "reviewed", "update_feature": "completed_at"}
				for _, field := range strings.Fields(a.required + " " + optional[name]) {
					fields[field] = data[field]
				}
				switch name {
				case "ask_question":
					fields["kind"] = enum("question", "conflict", "decision", "owner_action")
					for _, field := range []string{"why", "blocks", "verify", "url", "look_for"} {
						fields[field] = map[string]any{"type": "string", "maxLength": 2048}
					}
					fields["script"] = map[string]any{"type": "string", "maxLength": 16384}
				case "set_idea_promotion":
					fields["idea_promotion"] = enum("ask_owner", "agent_allowed")
				case "propose_dependency":
					fields["type"] = enum("requires", "relates")
				case "decide_dependency":
					fields["decision"] = enum("accept", "reject")
				case "register_user_orchestrator":
					fields["harness"] = object(map[string]any{"kind": str(), "tmux_target": str(), "session_ref": str()}, "kind")
				}
				dataRule = object(fields, strings.Fields(a.required)...)
				if a.required == "" {
					delete(dataRule, "required")
				}
			}
			branch["properties"].(map[string]any)["data"] = dataRule
			variants = append(variants, branch)
		}
	}
	return map[string]any{"type": "object", "properties": props, "additionalProperties": false, "oneOf": variants}
}
