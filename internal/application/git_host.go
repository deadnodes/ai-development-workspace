package application

import (
	"strings"

	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugin"
)

// composeSources completes the refusal of a host without delivery.SourceProvider.
const composeSources = "compose sources"

const publishChecks = "publish checks"

// connectionKind finds the plugin of a connection. An unknown kind is an error
// and never another host.
func (s *Service) connectionKind(c delivery.Connection) (plugin.Plugin, plugin.ConnectionKind, error) {
	p, kind, ok := s.pluginForConnectionKind(c.Kind())
	if !ok {
		return p, kind, invalid("unknown connection kind %q", c.Kind())
	}
	return p, kind, nil
}

// connectionClient is the only place that picks a client for a connection.
func (s *Service) connectionClient(c delivery.Connection) (plugin.ConnectionClient, string, error) {
	_, kind, err := s.connectionKind(c)
	if err != nil {
		return nil, "", err
	}
	client := kind.Client
	if client == nil && kind.Kind == delivery.DefaultHostKind && s.provider != nil {
		client = s.provider
	}
	if client == nil {
		return nil, kind.Title, invalid("%s provider not configured", kind.Title)
	}
	return client, kind.Title, nil
}

// hostPart returns one optional part of the connection's client. what completes
// the refusal "<Host> connections cannot ...".
func hostPart[T any](s *Service, c delivery.Connection, what string) (T, error) {
	var none T
	client, title, err := s.connectionClient(c)
	if err != nil {
		return none, err
	}
	part, ok := client.(T)
	if !ok {
		return none, invalid("%s connections cannot %s", title, what)
	}
	return part, nil
}

func (s *Service) gitHost(c delivery.Connection) (delivery.GitHost, error) {
	return hostPart[delivery.GitHost](s, c, "read repositories")
}

// hasGitHost says whether any git client exists at all.
func (s *Service) hasGitHost() bool {
	if s.provider != nil {
		return true
	}
	for _, p := range s.plugins {
		for _, kind := range p.Connections {
			if _, ok := kind.Client.(delivery.GitHost); ok {
				return true
			}
		}
	}
	return false
}

// hostOff is the plugin-off error for a connection used by a Product. An
// unknown kind is left to the client lookup.
func (s *Service) hostOff(st *domain.State, c delivery.Connection, productID string) error {
	p, _, err := s.connectionKind(c)
	if err != nil {
		return nil
	}
	return s.pluginOffError(st, p, productID)
}

// operationHostOff refuses an operation before its first request when one of
// its hosts is off. REFRESH_GIT may cover several hosts and checks each itself.
func (s *Service) operationHostOff(st *domain.State, op domain.ExternalOperation) error {
	connections := op.Connections()
	if op.Kind == "REFRESH_REPOSITORY_GIT" {
		if binding := repositoryBinding(st, op.RepositoryID); binding != nil {
			if c := connection(st, binding.ConnectionID); c != nil {
				connections = append(connections, c.Config)
			}
		}
	}
	// Candidate Dev work reads the connections of its environment mapping.
	if strings.HasPrefix(op.Kind, "DEV_") {
		for _, binding := range st.EnvironmentBindings {
			if binding.ProductID == op.ProductID && binding.EnvironmentID == op.EnvironmentID {
				if c := connection(st, binding.ConnectionID); c != nil {
					connections = append(connections, c.Config)
				}
			}
		}
	}
	for _, c := range connections {
		if err := s.hostOff(st, c, op.ProductID); err != nil {
			return err
		}
	}
	return nil
}
