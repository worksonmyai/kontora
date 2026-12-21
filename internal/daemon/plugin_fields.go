package daemon

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

func (d *Daemon) AppliedTicketFields() pluginwire.TicketFieldCatalog {
	return d.config().TicketFields.Clone()
}

func fieldState(t *ticket.Ticket, catalog pluginwire.TicketFieldCatalog) web.TicketFieldState {
	raw, err := t.PluginFields()
	values, invalid := pluginwire.ProjectTicketFields(catalog, raw)
	return web.TicketFieldState{Fields: values, Invalid: invalid, Conflict: err != nil, FieldRevision: t.PluginFieldRevision(), SchemaRevision: catalog.Revision()}
}

func (d *Daemon) GetTicketFields(id string) (web.TicketFieldState, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	ts := d.tickets[id]
	if ts == nil {
		return web.TicketFieldState{}, web.ErrTicketNotFound
	}
	return fieldState(ts.ticket, d.config().TicketFields), nil
}

func applyFieldPatch(t *ticket.Ticket, catalog pluginwire.TicketFieldCatalog, patch web.TicketFieldPatch) error {
	if patch.SchemaRevision != catalog.Revision() {
		return fmt.Errorf("%w: ticket field schema changed; reload before editing", web.ErrInvalidState)
	}
	if len(patch.Set)+len(patch.Unset) == 0 {
		return fmt.Errorf("%w: empty field patch", web.ErrInvalidConfig)
	}
	raw, err := t.PluginFields()
	if err != nil {
		return fmt.Errorf("%w: %v", web.ErrInvalidState, err)
	}
	_, invalid := pluginwire.ProjectTicketFields(catalog, raw)
	groups := make(map[string]*ticket.PluginFieldPatch)
	keys := append(slices.Collect(maps.Keys(patch.Set)), patch.Unset...)
	slices.Sort(keys)
	for i, key := range keys {
		schema, ok := catalog[key]
		if !ok || i > 0 && keys[i-1] == key {
			return fmt.Errorf("%w: unknown or repeated ticket field %q", web.ErrInvalidConfig, key)
		}
		if slices.Contains(invalid, key) {
			return fmt.Errorf("%w: incompatible stored field %q; restore the matching declaration or migrate the data", web.ErrInvalidState, key)
		}
		instance, name, _ := strings.Cut(key, "/")
		g := groups[instance]
		if g == nil {
			g = &ticket.PluginFieldPatch{Identity: schema.Identity, Version: schema.Version, Set: make(map[string]any)}
			groups[instance] = g
		}
		if v, set := patch.Set[key]; set {
			value, err := pluginwire.ValidateTicketFieldValue(schema.Field, v)
			if err != nil {
				return fmt.Errorf("%w: %s: %v", web.ErrInvalidConfig, key, err)
			}
			g.Set[name] = value
		} else {
			g.Unset = append(g.Unset, name)
		}
	}
	if err := t.PatchPluginFieldInstances(groups); err != nil {
		return fmt.Errorf("%w: %v", web.ErrInvalidState, err)
	}
	return nil
}

func (d *Daemon) PatchTicketFields(ctx context.Context, id string, patch web.TicketFieldPatch) (web.TicketFieldState, error) {
	var state web.TicketFieldState
	release, err := d.ordinaryMutationPreflight(ctx, id)
	if err != nil {
		return state, err
	}
	defer release()
	err = d.withTicketMutationContext(ctx, func(repo app.MutationRepository) error {
		if owner := pluginWriter(ctx); owner != "" {
			if err := d.checkActiveFieldCaller(ctx); err != nil {
				return err
			}
			for _, key := range append(slices.Collect(maps.Keys(patch.Set)), patch.Unset...) {
				if !strings.HasPrefix(key, owner+"/") {
					return &pluginwire.ResourceError{Code: "denied", Message: "cannot write another package's ticket fields"}
				}
			}
		}
		st, err := repo.Get(id)
		if err != nil {
			return err
		}
		t := st.Ticket
		cfg := d.config()
		if t.IsRunning() || t.HasOwnershipMetadata() || d.claimedElsewhere(t) || d.running[id] != nil || d.executions[id] != nil {
			return fmt.Errorf("%w: cannot edit fields on a running or managed ticket", web.ErrInvalidState)
		}
		if err := checkEditableTicket(cfg, t, web.UpdateTicketRequest{}); err != nil {
			return err
		}
		if patch.FieldRevision == "" || patch.FieldRevision != t.PluginFieldRevision() {
			return fmt.Errorf("%w: ticket fields changed; reload before editing", web.ErrInvalidState)
		}
		st.GuardFile = true
		if err := applyFieldPatch(t, cfg.TicketFields, patch); err != nil {
			return err
		}
		if err := repo.Save(st); err != nil {
			return err
		}
		state = fieldState(d.tickets[id].ticket, cfg.TicketFields)
		return nil
	})
	if err != nil {
		return state, mapAppError(err)
	}
	d.broadcastTicketUpdateLocking(id)
	return state, nil
}
