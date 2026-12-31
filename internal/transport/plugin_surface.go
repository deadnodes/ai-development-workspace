package transport

import (
	"context"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"releasecontrol/internal/plugin"
)

// The owned registrar leaves every handler in place and checks the effective
// installation switch before entering it.
type ownedRouteRegistrar struct {
	routeRegistrar
	service Service
}

func (mux ownedRouteRegistrar) Handle(pattern string, handler http.Handler) {
	mux.routeRegistrar.Handle(pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		owner, owned := pluginOwned(allPlugins(mux.service), "route", pattern)
		if !owned {
			handler.ServeHTTP(w, r)
			return
		}
		active, err := activePlugins(r.Context(), mux.service)
		if err != nil {
			respond(w, nil, err)
			return
		}
		if pluginActive(active, owner.ID) {
			handler.ServeHTTP(w, r)
			return
		}
		respond(w, nil, offPlugin(owner))
	}))
}

func (mux ownedRouteRegistrar) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	mux.Handle(pattern, http.HandlerFunc(handler))
}

func removedToolMiddleware(all, active []plugin.Plugin) func(mcp.MethodHandler) mcp.MethodHandler {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
			if method == "tools/call" {
				if call, ok := request.(*mcp.CallToolRequest); ok && call.Params != nil {
					if call.Params.Name == "list_pipelines" && !pluginActive(active, "builds") && !hasPipelineSource(active) && len(all) > 0 {
						message := executeValidationMessageFor("list_pipelines", call.Params.Arguments, active, all)
						if owner, owned := pluginOwned(all, "tool", "queue_build"); owned {
							if message == "" {
								message = offPlugin(owner).Error()
							}
							return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: message}}}, nil
						}
					}
					if owner, owned := pluginOwned(all, "tool", call.Params.Name); owned && !pluginActive(active, owner.ID) {
						return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: offPlugin(owner).Error()}}}, nil
					}
				}
			}
			return next(ctx, method, request)
		}
	}
}

const fullExecuteDescription = "Record one attributed engineering action atomically. Inspect the action-specific input schema. Completion means ready, not released. Check results and handoffs are historical; resolving findings requires a passing rerun for blocking gates. Use create_application, record_integration_revision, plan_composition and select_composition for environment planning. Use assemble_environment to build all selected active revisions into a disposable DEV/TEST composition and queue its asynchronous Git/build/GitOps operation; poll get_operation and resolve persisted conflicts when required. Selecting a composition sets desired intent only; it never merges, builds or deploys. Revision commits are full SHAs supplied by the caller, not yet verified by Git. Use create_github_connection/import_repository/configure_component/configure_environment to configure explicit DEV delivery. refresh_integration_git queues observation; deploy_integration queues a real build/artifact/GitOps operation. Poll get_operation; GitOps application does not imply runtime health. IDs are optional on creates; reuse returned IDs."

func executeDescription(active, all []plugin.Plugin) string {
	if !pluginActive(all, "delivery") || pluginActive(active, "delivery") {
		return fullExecuteDescription
	}
	return "Record one attributed engineering action atomically. Inspect the action-specific input schema. Completion means ready, not released. Check results and handoffs are historical; resolving findings requires a passing rerun for blocking gates. IDs are optional on creates; reuse returned IDs."
}
