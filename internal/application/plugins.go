package application

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"releasecontrol/internal/auth"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugin"
	"releasecontrol/internal/plugins"
)

type pluginJobStatus struct {
	Name      string     `json:"name"`
	LastRun   *time.Time `json:"last_run,omitempty"`
	LastError string     `json:"last_error,omitempty"`
	Running   bool       `json:"running"`
}

type pluginRuntime struct {
	mu     sync.Mutex
	jobs   map[string]pluginJobStatus
	active []plugin.Plugin
}

func (r *pluginRuntime) update(key string, change func(*pluginJobStatus)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	status := r.jobs[key]
	change(&status)
	r.jobs[key] = status
}

type pluginOffMessage string

var ErrPluginOff = errors.New("plugin is off")

func (e pluginOffMessage) Error() string      { return string(e) }
func (pluginOffMessage) Unwrap() error        { return domain.ErrValidation }
func (pluginOffMessage) Is(target error) bool { return target == ErrPluginOff }

func (s *Service) ConfigurePlugins(config plugins.Config) {
	if config.GitHub == nil {
		config.GitHub = s.provider
	}
	s.plugins = plugins.All(config)
}

// PluginCatalog is the compiled plugin table used by this service.
func (s *Service) PluginCatalog() []plugin.Plugin { return s.plugins }

func (s *Service) pluginByID(id string) (plugin.Plugin, bool) {
	for _, p := range s.plugins {
		if p.ID == id {
			return p, true
		}
	}
	return plugin.Plugin{}, false
}

func (s *Service) pluginForAction(action string) (plugin.Plugin, plugin.Action, bool) {
	for _, p := range s.plugins {
		for _, a := range p.Actions {
			if a.Name == action {
				return p, a, true
			}
		}
	}
	return plugin.Plugin{}, plugin.Action{}, false
}

func (s *Service) pluginForConnectionKind(kind string) (plugin.Plugin, plugin.ConnectionKind, bool) {
	for _, p := range s.plugins {
		for _, c := range p.Connections {
			if c.Kind == kind {
				return p, c, true
			}
		}
	}
	return plugin.Plugin{}, plugin.ConnectionKind{}, false
}

func (s *Service) pluginOffError(st *domain.State, p plugin.Plugin, productID string) error {
	all := plugin.List(s.plugins)
	if !all.On(st, p, "") {
		return pluginOffMessage(plugin.OffText(p))
	}
	if productID != "" && !all.On(st, p, productID) {
		return pluginOffMessage(plugin.ProductOffText(p))
	}
	return nil
}

func (s *Service) requirePlugin(st *domain.State, pluginID, productID string) error {
	p, ok := s.pluginByID(pluginID)
	if !ok {
		return nil
	}
	return s.pluginOffError(st, p, productID)
}

func (s *Service) commandPluginError(st *domain.State, c domain.Command) error {
	p, owned := s.pluginForCommand(c.Action)
	if !owned {
		return nil
	}
	productID := commandProduct(st, c)
	if err := s.pluginOffError(st, p, productID); err != nil {
		return err
	}
	if productID == "" {
		for _, product := range st.Products {
			if !plugin.List(s.plugins).On(st, p, product.ID) {
				return invalid("product_id, feature_id or integration_id required")
			}
		}
	}
	return nil
}

func (s *Service) preflightPlugin(ctx context.Context, pluginID, productID string) error {
	if _, ok := s.pluginByID(pluginID); !ok {
		return nil
	}
	return s.view(ctx, func(st *domain.State) error {
		if err := requireProductRead(ctx, st, productID); err != nil {
			return err
		}
		return s.requirePlugin(st, pluginID, productID)
	})
}

func (s *Service) pluginEnabledFor(ctx context.Context, pluginID, productID string) bool {
	if _, ok := s.pluginByID(pluginID); !ok {
		return true
	}
	on := false
	_ = s.view(ctx, func(st *domain.State) error { on = s.Enabled(st, pluginID, productID); return nil })
	return on
}

func (s *Service) pluginForCommand(name string) (plugin.Plugin, bool) {
	for _, p := range s.plugins {
		if slices.Contains(p.Owns.Commands, name) {
			return p, true
		}
	}
	return plugin.Plugin{}, false
}

func (s *Service) pluginForSkill(name string) (plugin.Plugin, bool) {
	for _, p := range s.plugins {
		if slices.Contains(p.Owns.Skills, name) {
			return p, true
		}
	}
	return plugin.Plugin{}, false
}

func (s *Service) pluginNeeds(p plugin.Plugin, id string) bool {
	for _, need := range p.Needs {
		if need == id {
			return true
		}
	}
	return false
}

func (s *Service) ActivePlugins(ctx context.Context) ([]plugin.Plugin, error) {
	active := []plugin.Plugin{}
	err := s.view(ctx, func(st *domain.State) error {
		for _, p := range s.plugins {
			if plugin.List(s.plugins).On(st, p, "") {
				active = append(active, p)
			}
		}
		return nil
	})
	if err == nil {
		s.pluginRuntime.mu.Lock()
		s.pluginRuntime.active = slices.Clone(active)
		s.pluginRuntime.mu.Unlock()
	}
	return active, err
}

func (s *Service) PluginSnapshot() []plugin.Plugin {
	s.pluginRuntime.mu.Lock()
	defer s.pluginRuntime.mu.Unlock()
	return slices.Clone(s.pluginRuntime.active)
}

func (s *Service) Plugins(ctx context.Context, productID string) (any, error) {
	if err := authorize(ctx, "read", ""); err != nil {
		return nil, err
	}
	type connectionInfo struct {
		ID        string     `json:"id"`
		Name      string     `json:"name"`
		URL       string     `json:"url"`
		Connected bool       `json:"connected"`
		LastTest  *time.Time `json:"last_test,omitempty"`
		LastError string     `json:"last_error,omitempty"`
	}
	type listedPlugin struct {
		ID                  string                  `json:"id"`
		Title               string                  `json:"title"`
		About               string                  `json:"about"`
		Page                string                  `json:"page,omitempty"`
		InstallationOn      bool                    `json:"installation_on"`
		ProductOn           *bool                   `json:"product_on,omitempty"`
		CanSetInstallation  bool                    `json:"can_set_installation"`
		CanSetProduct       bool                    `json:"can_set_product"`
		Connections         []plugin.ConnectionKind `json:"connection_kinds"`
		Jobs                []pluginJobStatus       `json:"jobs,omitempty"`
		Needs               []string                `json:"needs,omitempty"`
		StoppedBy           string                  `json:"stopped_by,omitempty"`
		Commands            []string                `json:"commands"`
		ExistingConnections []connectionInfo        `json:"existing_connections,omitempty"`
	}
	var out []listedPlugin
	err := s.view(ctx, func(st *domain.State) error {
		var product *domain.Product
		if productID != "" {
			product = productByID(*st, productID)
			if product == nil || !productVisibleTo(ctx, product) {
				return missing("product", productID)
			}
			if err := authorize(ctx, "read", productID); err != nil {
				return err
			}
		}
		principal, authenticated := auth.FromContext(ctx)
		admin := !authenticated || instanceAdmin(principal)
		canProduct := product != nil && maySetProductVisibility(ctx, product)
		out = make([]listedPlugin, 0, len(s.plugins))
		for _, p := range s.plugins {
			all := plugin.List(s.plugins)
			row := listedPlugin{ID: p.ID, Title: p.Title, About: p.About, Page: p.Page, InstallationOn: all.On(st, p, ""), CanSetInstallation: admin, CanSetProduct: canProduct, Connections: p.Connections, Commands: append([]string(nil), p.Owns.Commands...)}
			for _, action := range p.Actions {
				row.Commands = append(row.Commands, action.Name)
			}
			for _, need := range p.Needs {
				if dependency, ok := all.ByID(need); ok {
					row.Needs = append(row.Needs, dependency.Title)
				}
			}
			row.StoppedBy = all.StoppedBy(st, p, productID)
			if product != nil {
				on := all.On(st, p, product.ID)
				row.ProductOn = &on
			}
			if admin {
				s.pluginRuntime.mu.Lock()
				for _, job := range p.Jobs {
					key := p.ID + "/" + job.Name
					status := s.pluginRuntime.jobs[key]
					status.Name = job.Name
					row.Jobs = append(row.Jobs, status)
				}
				s.pluginRuntime.mu.Unlock()
				kinds := map[string]bool{}
				for _, kind := range p.Connections {
					kinds[kind.Kind] = true
				}
				for _, connection := range st.GitHubConnections {
					if kinds[connection.Config.Kind()] {
						row.ExistingConnections = append(row.ExistingConnections, connectionInfo{connection.ID, connection.Name, connection.Config.APIURL, connection.Connected, copyTime(connection.LastTestedAt), connection.LastError})
					}
				}
			}
			out = append(out, row)
		}
		return nil
	})
	return out, err
}

// RunPluginJobs starts an independent loop per configured job and stops with ctx.
func (s *Service) RunPluginJobs(ctx context.Context) {
	var loops sync.WaitGroup
	for _, p := range s.plugins {
		for _, job := range p.Jobs {
			if job.Interval <= 0 {
				continue
			}
			loops.Add(1)
			go func(p plugin.Plugin, job plugin.Job) {
				defer loops.Done()
				ticker := time.NewTicker(job.Interval)
				defer ticker.Stop()
				for {
					if ctx.Err() != nil {
						return
					}
					on := false
					err := s.view(ctx, func(st *domain.State) error {
						on = plugin.List(s.plugins).On(st, p, "")
						return nil
					})
					if err != nil {
						slog.Warn("plugin job state read failed", "plugin", p.ID, "job", job.Name, "error", err)
					} else if on {
						s.runPluginJob(ctx, p, job)
					}
					select {
					case <-ctx.Done():
						return
					case <-ticker.C:
					}
				}
			}(p, job)
		}
	}
	loops.Wait()
}

func (s *Service) runPluginJob(ctx context.Context, p plugin.Plugin, job plugin.Job) {
	key := p.ID + "/" + job.Name
	started := time.Now().UTC()
	s.pluginRuntime.update(key, func(status *pluginJobStatus) {
		status.Name, status.LastRun, status.Running = job.Name, &started, true
	})
	jobCtx, cancel := context.WithTimeout(ctx, job.Timeout)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		var err error
		defer func() {
			if recovered := recover(); recovered != nil {
				err = fmt.Errorf("panic: %v", recovered)
			}
			s.pluginRuntime.update(key, func(status *pluginJobStatus) { status.Running = false })
			done <- err
		}()
		err = job.Run(jobCtx, s)
	}()
	var err error
	timedOut := false
	select {
	case err = <-done:
	case <-jobCtx.Done():
		err = jobCtx.Err()
		timedOut = true
	}
	if ctx.Err() == nil {
		s.pluginRuntime.update(key, func(status *pluginJobStatus) {
			status.LastError = ""
			if err != nil {
				status.LastError = err.Error()
			}
		})
	}
	if err != nil && ctx.Err() == nil {
		slog.Warn("plugin job failed", "plugin", p.ID, "job", job.Name, "error", err)
	}
	if timedOut {
		select {
		case <-done:
			// The job may ignore cancellation; its loop must not start it again.
		case <-ctx.Done():
			return
		}
	}
}

func (s *Service) View(ctx context.Context, fn func(*domain.State) error) error {
	return s.view(ctx, fn)
}

func (s *Service) UpdateScoped(ctx context.Context, scope domain.StateMutationScope, change func(*domain.State) error) error {
	if scoped, ok := s.store.(interface {
		UpdateScoped(context.Context, domain.StateMutationScope, func(*domain.State) error) error
	}); ok {
		return scoped.UpdateScoped(ctx, scope, change)
	}
	return invalid("scoped plugin update unavailable")
}

func (s *Service) Enabled(st *domain.State, pluginID, productID string) bool {
	p, ok := s.pluginByID(pluginID)
	if !ok {
		return true
	}
	return plugin.List(s.plugins).On(st, p, productID)
}

func (s *Service) GrantedConnection(st *domain.State, id, productID string) (*domain.GitHubConnection, error) {
	return scopedConnection(st, id, productID)
}

func (s *Service) Repository(st *domain.State, id, productID string) bool {
	r := repositoryByID(st, id)
	return r != nil && r.ProductID == productID && repositoryAttached(st, id)
}

var _ plugin.Host = (*Service)(nil)

func createConnectionWithGrant(st *domain.State, c domain.Command, m domain.Meta, name string, config delivery.Connection) (domain.GitHubConnection, error) {
	if c.ProductID != "" && !productExists(st, c.ProductID) {
		return domain.GitHubConnection{}, missing("product", c.ProductID)
	}
	config.ID = m.ID
	connection := domain.GitHubConnection{Meta: m, Name: name, Config: config}
	connection.ProductID = ""
	if c.ProductID != "" {
		grantMeta := m
		grantMeta.ID = id()
		st.ConnectionGrants = append(st.ConnectionGrants, domain.ConnectionGrant{Meta: grantMeta, ConnectionID: connection.ID})
	}
	st.GitHubConnections = append(st.GitHubConnections, connection)
	return connection, nil
}
