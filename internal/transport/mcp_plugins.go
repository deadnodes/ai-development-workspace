package transport

import (
	"context"
	"log/slog"
	"slices"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"releasecontrol/internal/plugin"
)

type mcpPluginServers struct {
	mu               sync.Mutex
	service          Service
	build            func([]plugin.Plugin) *mcp.Server
	active           []plugin.Plugin
	server           *mcp.Server
	fingerprintValue string
}

func newMCPPluginServers(service Service, initial []plugin.Plugin, server *mcp.Server, build func([]plugin.Plugin) *mcp.Server) *mcpPluginServers {
	return &mcpPluginServers{service: service, build: build, active: slices.Clone(initial), server: server, fingerprintValue: registeredToolsFingerprint(server)}
}

func (c *mcpPluginServers) serverFor(ctx context.Context) *mcp.Server {
	active, err := activePlugins(ctx, c.service)
	if err != nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		slog.Warn("plugin catalogue read failed", "error", err)
		return c.server
	}
	return c.serverForSet(active)
}

func (c *mcpPluginServers) serverForSet(active []plugin.Plugin) *mcp.Server {
	c.mu.Lock()
	defer c.mu.Unlock()
	if slices.EqualFunc(c.active, active, func(a, b plugin.Plugin) bool { return a.ID == b.ID }) {
		return c.server
	}
	c.server = c.build(active)
	c.active = slices.Clone(active)
	c.fingerprintValue = registeredToolsFingerprint(c.server)
	return c.server
}

func (c *mcpPluginServers) fingerprint() string {
	if reader, ok := c.service.(interface{ PluginSnapshot() []plugin.Plugin }); ok {
		c.serverForSet(reader.PluginSnapshot())
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.fingerprintValue
}
