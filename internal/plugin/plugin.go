// Package plugin defines the compiled-in extension contract shared by core and plugins.
package plugin

import (
	"context"
	"time"

	"releasecontrol/internal/agentguide"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
)

type Plugin struct {
	ID, Title, About string
	Page             string
	InUse            func(*domain.State) bool
	Connections      []ConnectionKind
	Actions          []Action
	Jobs             []Job
	Pipelines        *PipelineSource
	Guide            string
}

type Field struct {
	Name     string `json:"name"`
	Label    string `json:"label"`
	Required bool   `json:"required"`
	Hint     string `json:"hint,omitempty"`
}

type ConnectionClient interface {
	TestConnection(context.Context, delivery.Connection) error
}

type ConnectionKind struct {
	Kind   string                                                    `json:"kind"`
	Title  string                                                    `json:"title"`
	Action string                                                    `json:"action"`
	Fields []Field                                                   `json:"fields"`
	Config func(map[string]any) (string, delivery.Connection, error) `json:"-"`
	Client ConnectionClient                                          `json:"-"`
}

type Action struct {
	Name               string
	Scope              string
	Required           []string
	Properties         map[string]any
	Guide              agentguide.ToolEntry
	MutableCollections []string
	AppendCollections  []string
	Apply              func(context.Context, Host, *domain.State, domain.Command, domain.Meta) (any, error)
}

type Job struct {
	Name     string
	Interval time.Duration
	Timeout  time.Duration
	Run      func(context.Context, Host) error
}

type PipelineSource struct {
	Name string
	List func(*domain.State, domain.ListPipelinesRequest) (domain.PipelinePage, error)
}

// Host exposes only the core operations currently needed by a plugin.
type Host interface {
	View(context.Context, func(*domain.State) error) error
	UpdateScoped(context.Context, domain.StateMutationScope, func(*domain.State) error) error
	Enabled(*domain.State, string, string) bool
	GrantedConnection(*domain.State, string, string) (*domain.GitHubConnection, error)
	Repository(*domain.State, string, string) bool
}

// InstallationOn returns an explicit installation choice, or the plugin default.
func InstallationOn(st *domain.State, p Plugin) bool {
	for _, choice := range st.PluginChoices {
		if choice.PluginID == p.ID && choice.ProductID == "" {
			return choice.Enabled
		}
	}
	return p.InUse != nil && p.InUse(st)
}

// On also applies a Product's explicit off choice. Product choices cannot
// override an installation off choice.
func On(st *domain.State, p Plugin, productID string) bool {
	if !InstallationOn(st, p) {
		return false
	}
	if productID != "" {
		for _, choice := range st.PluginChoices {
			if choice.PluginID == p.ID && choice.ProductID == productID && !choice.Enabled {
				return false
			}
		}
	}
	return true
}
