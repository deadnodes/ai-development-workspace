package application

import (
	"context"
	"strings"
	"time"

	"releasecontrol/internal/auth"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugin"
)

func (s *Service) executePluginChoice(ctx context.Context, c domain.Command) (any, error) {
	if c.Action == "set_plugin" && c.ProductID != "" || c.Action == "set_product_plugin" && c.ProductID == "" {
		return nil, invalid("invalid plugin choice scope")
	}
	var input struct {
		PluginID string `json:"plugin_id"`
		Enabled  *bool  `json:"enabled"`
	}
	var out domain.PluginChoice
	err := s.store.Update(ctx, func(st *domain.State) error {
		if c.Action == "set_product_plugin" {
			product := productByID(*st, c.ProductID)
			if product == nil || !productVisibleTo(ctx, product) {
				return missing("product", c.ProductID)
			}
			if !maySetProductVisibility(ctx, product) {
				return auth.ErrForbidden
			}
		}
		if err := decodeWritable(c.Data, &input, "plugin_id", "enabled"); err != nil {
			return err
		}
		if strings.TrimSpace(input.PluginID) == "" || input.Enabled == nil {
			return invalid("plugin_id and enabled required")
		}
		p, known := s.pluginByID(input.PluginID)
		if !known {
			return invalid("unknown plugin %q", input.PluginID)
		}
		if c.Action == "set_product_plugin" {
			if *input.Enabled && !plugin.List(s.plugins).On(st, p, "") {
				return invalid("Plugin %q is off for the installation. An administrator can switch it on in Settings.", p.Title)
			}
		}
		if !*input.Enabled {
			for _, candidate := range s.plugins {
				if candidate.ID != p.ID && (!s.Enabled(st, candidate.ID, c.ProductID) || !s.pluginNeeds(candidate, p.ID)) {
					continue
				}
				if candidate.Busy != nil {
					if running := candidate.Busy(st, c.ProductID); running != "" {
						return invalid("Plugin %q cannot be switched off: %s is running.", p.Title, running)
					}
				}
			}
		}
		at := time.Now().UTC()
		for i := range st.PluginChoices {
			choice := &st.PluginChoices[i]
			if choice.PluginID == input.PluginID && choice.ProductID == c.ProductID {
				choice.Enabled, choice.Actor, choice.UpdatedAt = *input.Enabled, c.Actor, at
				out = *choice
				break
			}
		}
		if out.ID == "" {
			out = domain.PluginChoice{Meta: domain.Meta{ID: id(), ProductID: c.ProductID, Actor: c.Actor, CreatedAt: at, UpdatedAt: at}, PluginID: input.PluginID, Enabled: *input.Enabled}
			st.PluginChoices = append(st.PluginChoices, out)
		}
		st.Events = append(st.Events, domain.Event{ID: id(), Action: c.Action, Actor: c.Actor, At: at, EntityID: out.ID, ProductID: c.ProductID, Data: c})
		return nil
	})
	if err == nil {
		// The choice is stored; every request reads the set again if this read fails.
		_, _ = s.ActivePlugins(ctx)
	}
	return out, err
}
