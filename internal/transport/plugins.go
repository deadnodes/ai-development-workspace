package transport

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"releasecontrol/internal/agentguide"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugin"
)

type pluginService interface {
	PluginCatalog() []plugin.Plugin
	ActivePlugins(context.Context) ([]plugin.Plugin, error)
	Plugins(context.Context, string) (any, error)
}

type transportPluginOff string

func (e transportPluginOff) Error() string { return string(e) }
func (transportPluginOff) Unwrap() error   { return domain.ErrValidation }

func offPlugin(p plugin.Plugin) error {
	return transportPluginOff(plugin.OffText(p))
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

func commandPluginOff(ctx context.Context, service Service, action string) error {
	var owner plugin.Plugin
	for _, p := range allPlugins(service) {
		if slices.Contains(p.Owns.Commands, action) || slices.ContainsFunc(p.Actions, func(a plugin.Action) bool { return a.Name == action }) {
			owner = p
			break
		}
	}
	if owner.ID == "" {
		return nil
	}
	active, err := activePlugins(ctx, service)
	if err != nil {
		return err
	}
	if !pluginActive(active, owner.ID) {
		return offPlugin(owner)
	}
	return nil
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

func pluginInstructions(base string, active, all []plugin.Plugin) string {
	if _, configured := pluginOwned(all, "tool", "queue_build"); configured {
		base = agentguide.VisibleInstructions(base, slices.ContainsFunc(active, func(p plugin.Plugin) bool { return p.ID == "builds" }), slices.ContainsFunc(active, func(p plugin.Plugin) bool { return p.ID == "delivery" }))
	}
	for _, p := range active {
		if p.Guide != "" {
			base += " " + p.Guide
		}
	}
	return base
}

func pluginOwned(all []plugin.Plugin, kind, name string) (plugin.Plugin, bool) {
	for _, p := range all {
		var names []string
		switch kind {
		case "tool":
			names = p.Owns.Tools
		case "command":
			names = p.Owns.Commands
		case "route":
			names = p.Owns.Routes
		case "skill":
			names = p.Owns.Skills
		case "status":
			names = p.Owns.Statuses
		}
		if slices.Contains(names, name) {
			return p, true
		}
	}
	return plugin.Plugin{}, false
}

func pluginActive(active []plugin.Plugin, id string) bool {
	return slices.ContainsFunc(active, func(p plugin.Plugin) bool { return p.ID == id })
}

func blockedGuides(all, active []plugin.Plugin) map[string]bool {
	blocked := map[string]bool{}
	for _, p := range all {
		if pluginActive(active, p.ID) {
			continue
		}
		for _, name := range p.Owns.Tools {
			blocked["mcp_tool:"+name] = true
		}
		for _, name := range p.Owns.Commands {
			blocked["execute_action:"+name] = true
		}
		for _, name := range p.Owns.Routes {
			blocked["http_route:"+name] = true
		}
	}
	if _, configured := pluginOwned(all, "tool", "queue_build"); configured && !pluginActive(active, "builds") && !hasPipelineSource(active) {
		blocked["mcp_tool:list_pipelines"] = true
		blocked["http_route:GET /api/pipelines"] = true
	}
	return blocked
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
