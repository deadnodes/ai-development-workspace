package transport

import (
	"context"
	"errors"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"releasecontrol/internal/agentguide"
	"releasecontrol/internal/plugin"
)

type pluginService interface {
	PluginCatalog() []plugin.Plugin
	ActivePlugins(context.Context) ([]plugin.Plugin, error)
	Plugins(context.Context, string) (any, error)
}

func allPlugins(service Service) []plugin.Plugin {
	if reader, ok := service.(pluginService); ok {
		return reader.PluginCatalog()
	}
	return nil
}

func activePlugins(ctx context.Context, service Service) ([]plugin.Plugin, error) {
	reader, ok := service.(pluginService)
	if !ok {
		return nil, nil
	}
	return reader.ActivePlugins(ctx)
}

func pluginGuides(active []plugin.Plugin) []agentguide.ToolEntry {
	entries := []agentguide.ToolEntry{}
	for _, p := range active {
		for _, action := range p.Actions {
			if action.Guide.Name != "" {
				entries = append(entries, action.Guide)
			}
		}
	}
	return entries
}

func pluginInstructions(base string, active []plugin.Plugin) string {
	for _, p := range active {
		if p.Guide != "" {
			base += " " + p.Guide
		}
	}
	return base
}

func registerPluginRoutes(mux routeRegistrar, service Service) {
	mux.HandleFunc("GET /api/plugins", func(w http.ResponseWriter, r *http.Request) {
		reader, ok := service.(pluginService)
		if !ok {
			write(w, http.StatusNotImplemented, map[string]string{"error": "plugin service unavailable"})
			return
		}
		value, err := reader.Plugins(r.Context(), r.URL.Query().Get("product_id"))
		respond(w, value, err)
	})
}

func registerPluginTool(server *mcp.Server, service Service) {
	mcp.AddTool(server, &mcp.Tool{Name: "list_plugins", Description: "List compiled plugins, effective switches, connection fields and authorized status for an optional Product."}, func(ctx context.Context, _ *mcp.CallToolRequest, in struct {
		ProductID string `json:"product_id,omitempty"`
	}) (*mcp.CallToolResult, any, error) {
		reader, ok := service.(pluginService)
		if !ok {
			return nil, nil, errors.New("plugin service unavailable")
		}
		value, err := reader.Plugins(ctx, in.ProductID)
		return nil, value, err
	})
}
