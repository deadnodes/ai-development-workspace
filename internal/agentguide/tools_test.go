package agentguide

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestRegistryActionsExist(t *testing.T) {
	if err := ValidateActionCoverage(); err != nil {
		t.Fatal(err)
	}
}

func TestSearchContextGuideKeepsIndexedSearchGuidance(t *testing.T) {
	for _, name := range []string{"search_context", "GET /api/context/search"} {
		var entry *ToolEntry
		for _, candidate := range Registry() {
			if candidate.Name == name {
				copy := candidate
				entry = &copy
				break
			}
		}
		if entry == nil || !strings.HasPrefix(entry.Purpose, "Answer why") || !strings.Contains(entry.Purpose, "indexed authored") || !strings.Contains(entry.Output, "merge_requests") || !strings.Contains(entry.Output, "matched_in") || !strings.Contains(entry.When, "excerpt") {
			t.Fatalf("missing search guidance for %s: %+v", name, entry)
		}
		limitDocumented := false
		for _, field := range entry.Inputs {
			if field.Name == "limit" && strings.Contains(field.Meaning, "min(limit, 10)") {
				limitDocumented = true
			}
		}
		if !limitDocumented {
			t.Fatalf("decision limit missing for %s", name)
		}
		if name == "search_context" && (!strings.Contains(entry.Errors[0].Meaning, "invalid feature_id") || !strings.Contains(entry.Errors[0].Meaning, "search limit must be 1..20") || !strings.Contains(entry.Authority, "historical evidence")) {
			t.Fatalf("MCP errors or authority lost: %+v", entry)
		}
		if name == "GET /api/context/search" && !strings.Contains(entry.Errors[0].Meaning, "HTTP 400") {
			t.Fatalf("HTTP error guidance lost: %+v", entry)
		}
	}
}

func TestToolGuideOversizedIndexFallsBackToNamesAndKinds(t *testing.T) {
	entries := make([]ToolEntry, 100)
	for i := range entries {
		entries[i] = ToolEntry{Name: fmt.Sprintf("tool_%03d", i), Kind: "mcp_tool", Area: "test", Purpose: strings.Repeat("purpose ", 100)}
	}
	result := toolGuideIndex(entries, "")
	raw, err := json.Marshal(result)
	if err != nil || len(raw) > 32*1024 || strings.Contains(string(raw), "purpose") {
		t.Fatalf("oversized index fallback=%s err=%v", raw, err)
	}
}

func TestToolGuideIndexAndAreasFit(t *testing.T) {
	index := ToolGuide("", "")
	raw, err := json.Marshal(index)
	if err != nil || len(raw) > 32*1024 {
		t.Fatalf("tool guide index does not fit output bound: bytes=%d err=%v", len(raw), err)
	}
	var areas map[string][]map[string]any
	if err := json.Unmarshal(raw, &areas); err != nil || len(areas) == 0 {
		t.Fatal("empty area index")
	}
	for name := range areas {
		raw, err := json.Marshal(ToolGuide("", name))
		if err != nil || len(raw) > 32*1024 {
			t.Fatalf("area %s does not fit: bytes=%d err=%v", name, len(raw), err)
		}
		var area map[string][]map[string]any
		if err := json.Unmarshal(raw, &area); err != nil || len(area[name]) != len(areas[name]) || area[name][0]["purpose"] == nil {
			t.Fatalf("area %s lost entries or purposes: %s", name, raw)
		}
	}
	if raw, _ := json.Marshal(ToolGuide("", "no-such-area")); !strings.Contains(string(raw), "unknown guide area") {
		t.Fatalf("unknown area: %s", raw)
	}
}

func TestPendingDocumentationOnlyShrinks(t *testing.T) {
	if got := len(PendingDocumentation()); got > 6 {
		t.Fatalf("pendingDocumentation grew: got %d; updated bound is 6", got)
	}
}

func TestToolGuideResolvesAliases(t *testing.T) {
	for _, name := range []string{
		"execute_action:deploy_integration",
		"mcp_tool:deploy_integration",
		"http_route:POST /api/integrations/{id}/deploy",
		"mcp_tool:create_hotfix",
		"http_route:POST /api/test-scenarios",
		"http_route:POST /api/products/{id}/candidate-dev/confirm-restoration",
		"http_route:GET /api/operations/{id}",
		"mcp_tool:request_candidate_dev_restoration",
		"http_route:POST /api/products/{id}/candidate-dev/request-restoration",
		"http_route:POST /api/products/{id}/candidate-dev/reserve",
		"http_route:POST /api/test-scenarios/revisions",
		"http_route:POST /api/release-candidates",
		"http_route:POST /api/release-candidates/{id}/promote",
		"http_route:POST /api/prod-promotions/{id}/heartbeat",
		"http_route:POST /api/reviews/sync",
		"http_route:POST /api/runtime-reports",
		"http_route:POST /api/scenario-runs",
		"http_route:POST /api/signatures",
		"http_route:POST /api/tools/{name}",
		"http_route:POST /api/workspaces/import",
		"http_route:POST /api/workspaces/match",
		"http_route:POST /api/workspaces/scan",
		"http_route:GET /api/builds",
		"http_route:GET /api/agent-kit",
		"http_route:GET /api/attention",
		"http_route:/mcp",
	} {
		if _, ok := ToolGuide(name, "").(ToolEntry); !ok {
			t.Fatalf("ToolGuide(%q) did not resolve to an entry", name)
		}
	}
}
