package transport_test

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/transport"
)

func TestExecuteMCPValidationNamesActionAndField(t *testing.T) {
	service := &boundaryService{commands: make(chan domain.Command, 4), queries: make(chan [2]string, 2)}
	server := httptest.NewServer(transport.New(service, transport.Options{}))
	defer server.Close()
	ctx := context.Background()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "validation-test", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.URL + "/mcp"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	call := func(arguments map[string]any) *mcp.CallToolResult {
		t.Helper()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "execute", Arguments: arguments})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	message := func(result *mcp.CallToolResult) string {
		t.Helper()
		if !result.IsError || len(result.Content) == 0 {
			t.Fatalf("expected tool validation error: %+v", result)
		}
		return result.Content[0].(*mcp.TextContent).Text
	}
	if got := message(call(map[string]any{"action": "move_feature", "feature_id": "f", "product_id": "p", "data": map[string]any{}})); !strings.Contains(got, `move_feature: validating /properties/data: required: missing properties: ["dry_run"]`) {
		t.Fatalf("missing field error = %q", got)
	}
	if got := message(call(map[string]any{"action": "move_feature", "feature_id": "f", "product_id": "p", "data": map[string]any{"dry_run": "yes"}})); !strings.Contains(got, `/properties/data/properties/dry_run: type: yes has type "string", want "boolean"`) {
		t.Fatalf("wrong type error = %q", got)
	}
	if got := message(call(map[string]any{"action": "review_feature", "feature_id": "f", "data": map[string]any{"surprise": "secret-value"}})); !strings.Contains(got, `/properties/data: unexpected additional properties ["surprise"]`) || strings.Contains(got, "secret-value") {
		t.Fatalf("unknown field error = %q", got)
	}
	if got := message(call(map[string]any{"action": "unknown_action", "data": map[string]any{}})); got != `unknown action "unknown_action"` {
		t.Fatalf("unknown action error = %q", got)
	}
	valid := call(map[string]any{"action": "create_feature", "product_id": "p", "data": map[string]any{"title": "Feature", "problem": "Problem", "goal": "Goal"}})
	if valid.IsError {
		t.Fatalf("valid command rejected: %+v", valid)
	}
}
