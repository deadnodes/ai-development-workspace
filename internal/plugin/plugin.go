// Package plugin defines the compiled-in extension contract shared by core and plugins.
package plugin

import (
	"context"
	"fmt"
	"time"

	"releasecontrol/internal/agentguide"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
)

type Plugin struct {
	ID, Title, About string
	Page             string
	InUse            func(*domain.State) bool
	Needs            []string
	Owns             Owns
	Busy             func(*domain.State, string) string
	Connections      []ConnectionKind
	Actions          []Action
	Jobs             []Job
	Pipelines        *PipelineSource
	Guide            string
}

// Owns names code that remains in its current package until a later move.
type Owns struct {
	Commands []string
	Tools    []string
	Routes   []string
	Skills   []string
	Statuses []string
}

type List []Plugin

func (ps List) ByID(id string) (Plugin, bool) {
	for _, p := range ps {
		if p.ID == id {
			return p, true
		}
	}
	return Plugin{}, false
}

// On uses one dependency rule for installation and Product surfaces.
func (ps List) On(st *domain.State, p Plugin, productID string) bool {
	if !ownChoice(st, p) {
		return false
	}
	if productID != "" {
		for _, choice := range st.PluginChoices {
			if choice.PluginID == p.ID && choice.ProductID == productID && !choice.Enabled {
				return false
			}
		}
	}
	for _, id := range p.Needs {
		needed, ok := ps.ByID(id)
		if !ok || !ps.On(st, needed, productID) {
			return false
		}
	}
	return true
}

func (ps List) StoppedBy(st *domain.State, p Plugin, productID string) string {
	for _, id := range p.Needs {
		needed, ok := ps.ByID(id)
		if !ok || !ps.On(st, needed, productID) {
			if ok {
				return needed.Title
			}
			return id
		}
	}
	return ""
}

type Field struct {
	Name     string `json:"name"`
	Label    string `json:"label"`
	Type     string `json:"type,omitempty"`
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
	Git    *GitRules                                                 `json:"-"`
}

type GitRules struct {
	ValidName func(delivery.Connection, string) bool
	WebURL    func(delivery.Connection, string, string) string
	// GitHub history follows when its client reads author and merger identity.
	MergeRequestRows bool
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

func ownChoice(st *domain.State, p Plugin) bool {
	for _, choice := range st.PluginChoices {
		if choice.PluginID == p.ID && choice.ProductID == "" {
			return choice.Enabled
		}
	}
	return p.InUse != nil && p.InUse(st)
}

func OffText(p Plugin) string {
	message := fmt.Sprintf("Plugin %q is off. An administrator can switch it on in Settings.", p.Title)
	for _, need := range p.Needs {
		message += fmt.Sprintf(" It needs %q.", need)
	}
	return message
}

func ProductOffText(p Plugin) string {
	message := fmt.Sprintf("Plugin %q is off for this Product. It can be switched on in Settings.", p.Title)
	for _, need := range p.Needs {
		message += fmt.Sprintf(" It needs %q.", need)
	}
	return message
}
