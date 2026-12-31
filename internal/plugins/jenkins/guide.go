package jenkins

import "releasecontrol/internal/agentguide"

var connectionGuide = agentguide.ToolEntry{
	Name: "create_jenkins_connection", Kind: "execute_action", Area: "delivery",
	Purpose: "Register a read-only Jenkins connection.", When: "Use a mounted user:API-token file and optional custom CA PEM.",
	Inputs:  []agentguide.Field{{Name: "action", Type: "string", Required: true, Meaning: "create_jenkins_connection"}, {Name: "data", Type: "object", Required: true, Meaning: "name, base_url, token_ref and optional ca_ref"}, {Name: "product_id", Type: "string", Meaning: "Optional initial Product grant"}},
	Output:  "Instance Jenkins connection; only GET observations are supported.",
	Errors:  []agentguide.ErrorInfo{{Code: "VALIDATION", Meaning: "Requires safe HTTPS URL and file references."}},
	Example: `{"action":"create_jenkins_connection","data":{"name":"CI","base_url":"https://jenkins.example","token_ref":"file:/run/secrets/jenkins"}}`,
	Related: []string{"grant_connection", "watch_jenkins_job"}, Authority: "Read-only; never triggers, stops or edits Jenkins jobs.",
}

var watchGuide = agentguide.ToolEntry{
	Name: "watch_jenkins_job", Kind: "execute_action", Area: "delivery",
	Purpose: "Poll a product-scoped Jenkins job history.", When: "Use only after granting its Jenkins connection to the Product.",
	Inputs:  []agentguide.Field{{Name: "product_id", Type: "string", Required: true, Meaning: "Product scope"}, {Name: "connection_id", Type: "string", Required: true, Meaning: "Granted Jenkins connection"}, {Name: "job_path", Type: "string", Required: true, Meaning: "Jenkins full name, e.g. folder/app"}, {Name: "repository_id", Type: "string", Meaning: "Product repository"}, {Name: "image_parameter", Type: "string", Meaning: "Build parameter containing image ref"}},
	Output:  "Persisted watched job; builds appear in Jenkins pipeline source.",
	Errors:  []agentguide.ErrorInfo{{Code: "VALIDATION", Meaning: "Invalid path, ungranted connection, duplicate watch or cross-product repository."}},
	Example: `{"action":"watch_jenkins_job","product_id":"PRODUCT","data":{"connection_id":"CONNECTION","job_path":"folder/app"}}`,
	Related: []string{"list_pipelines"}, Authority: "Read-only polling; no Jenkins writes.",
}

var unwatchGuide = agentguide.ToolEntry{
	Name: "unwatch_jenkins_job", Kind: "execute_action", Area: "delivery",
	Purpose: "Stop observing a watched Jenkins job and remove its stored build observations.", When: "Use for a job belonging to this Product.",
	Inputs:  []agentguide.Field{{Name: "product_id", Type: "string", Required: true, Meaning: "Product scope"}, {Name: "job_id", Type: "string", Required: true, Meaning: "Watched Jenkins job ID"}},
	Output:  "Job and its build history removed from the active store.",
	Errors:  []agentguide.ErrorInfo{{Code: "NOT_FOUND", Meaning: "Verify the watched job ID and Product."}},
	Example: `{"action":"unwatch_jenkins_job","product_id":"PRODUCT","data":{"job_id":"JOB"}}`,
	Related: []string{"watch_jenkins_job"}, Authority: "Stops polling and removes local observations; does not change Jenkins.",
}
