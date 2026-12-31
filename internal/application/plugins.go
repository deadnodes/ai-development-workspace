package application

import (
	"context"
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

func (e pluginOffMessage) Error() string { return string(e) }
func (pluginOffMessage) Unwrap() error   { return domain.ErrValidation }

func (s *Service) ConfigurePlugins(config plugins.Config) {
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

func pluginOffError(st *domain.State, p plugin.Plugin, productID string) error {
	if !plugin.InstallationOn(st, p) {
		return pluginOffMessage(fmt.Sprintf("Plugin %q is off. An administrator can switch it on in Settings.", p.Title))
	}
	if productID != "" && !plugin.On(st, p, productID) {
		return pluginOffMessage(fmt.Sprintf("Plugin %q is off for this Product. It can be switched on in Settings.", p.Title))
	}
	return nil
}

func (s *Service) ActivePlugins(ctx context.Context) ([]plugin.Plugin, error) {
	active := []plugin.Plugin{}
	err := s.view(ctx, func(st *domain.State) error {
		for _, p := range s.plugins {
			if plugin.InstallationOn(st, p) {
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
			row := listedPlugin{ID: p.ID, Title: p.Title, About: p.About, Page: p.Page, InstallationOn: plugin.InstallationOn(st, p), CanSetInstallation: admin, CanSetProduct: canProduct, Connections: p.Connections}
			if product != nil {
				on := plugin.On(st, p, product.ID)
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
					if kinds[connection.Config.ProviderKind] {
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
						on = plugin.InstallationOn(st, p)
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
	return ok && plugin.On(st, p, productID)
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
