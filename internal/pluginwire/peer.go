package pluginwire

import (
	"errors"
	"slices"
	"strings"
)

const PeerPluginProtocol = 1

type PeerPackage struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Status  string `json:"status"`
}

type PeerCatalog struct {
	Protocol       int                 `json:"protocol"`
	Connected      bool                `json:"connected"` // Set by the operator's proxy, not the owner.
	Operations     []string            `json:"operations"`
	Features       []string            `json:"features"`
	Packages       []PeerPackage       `json:"packages"`
	Board          string              `json:"board"`
	Revision       string              `json:"revision"`
	TargetRevision string              `json:"target_revision,omitempty"`
	Commands       []CommandDescriptor `json:"commands"`
	Views          []ViewDescriptor    `json:"views"`
}

// A true value limits the feature to peers with command access.
type ViewFeatures map[string]bool

func PeerViewFeatures() ViewFeatures { return ViewFeatures{viewControls: false} }

func (supported ViewFeatures) Negotiate(header string, commands bool) []string {
	features := []string{}
	for name := range strings.SplitSeq(header, ",") {
		name = strings.TrimSpace(name)
		if executable, ok := supported[name]; ok && (!executable || commands) && !slices.Contains(features, name) {
			features = append(features, name)
		}
	}
	return features
}

func TicketView(kind string) bool {
	switch kind {
	case "card_badge", "ticket_panel", "ticket_tab", "workflow_evidence":
		return true
	}
	return false
}

// Owner-only features must not be stripped to make a view look compatible.
func peerView(v ViewDescriptor) bool {
	return TicketView(v.Kind) && v.Query == nil && !v.Toolbar &&
		!slices.Contains(v.Features, "review_report") &&
		!slices.Contains(v.Features, "rich_views") &&
		!slices.Contains(v.Features, "view_queries")
}

func NewPeerCatalog(local PluginCatalog, commands bool, features []string) PeerCatalog {
	out := PeerCatalog{
		Protocol: PeerPluginProtocol, Operations: []string{"catalog", "view", "events"},
		Features: append([]string{}, features...), Packages: append([]PeerPackage{}, local.Packages...),
		Board: local.Board, Revision: local.Revision,
		Commands: []CommandDescriptor{}, Views: []ViewDescriptor{},
	}
	// Peer protocol 1 has no local report selection or inspection binding.
	reportCommands := make(map[string]bool)
	for _, id := range local.ReportCommands {
		reportCommands[id] = true
	}
	for _, v := range local.Views {
		if slices.Contains(v.Features, "review_report") {
			for _, id := range v.Commands {
				reportCommands[id] = true
			}
		}
	}
	if commands {
		out.Operations = append(out.Operations, "run", "requests")
		out.TargetRevision = local.TargetRevision
	}
	launchers := make(map[string]bool)
	allowed := make(map[string]bool)
	for _, c := range local.Commands {
		if c.Job != "" {
			launchers[c.ID] = true
		} else if commands && c.Scope == "ticket" && !reportCommands[c.ID] {
			allowed[c.ID] = true
			out.Commands = append(out.Commands, c)
		}
	}
	for _, v := range local.Views {
		if peerView(v) && !slices.ContainsFunc(v.Commands, func(id string) bool { return launchers[id] }) {
			v.Features = slices.DeleteFunc(slices.Clone(v.Features), func(name string) bool { return !slices.Contains(features, name) })
			v.Commands = slices.DeleteFunc(slices.Clone(v.Commands), func(id string) bool { return !allowed[id] })
			out.Views = append(out.Views, v)
		}
	}
	return out
}

func (catalog PeerCatalog) View(id string) (ViewDescriptor, bool) {
	for _, v := range catalog.Views {
		if v.ID == id && peerView(v) {
			return v, true
		}
	}
	return ViewDescriptor{}, false
}

// FilterView copies an owner-validated, bound response. Never resolve a target
// from the remaining tree or substitute a newer revision from the catalog.
func (catalog PeerCatalog) FilterView(desc ViewDescriptor, model ViewResponse) (ViewResponse, error) {
	view, ok := catalog.View(desc.ID)
	if !ok || view.Kind != desc.Kind || model.Page != nil {
		return ViewResponse{}, errors.New("unsupported peer view")
	}
	allowed := viewTicketCommands(view, catalog.Commands)
	extended := slices.Contains(view.Features, viewControls)
	var out ViewResponse
	var filter func([]Component) ([]Component, error)
	filter = func(items []Component) ([]Component, error) {
		result := make([]Component, 0, len(items))
		for _, c := range items {
			switch c.Type {
			case "text", "badge", "stat", "key_value", "table", "ticket_list", "progress", "link":
				if c.Command != "" {
					return nil, errors.New("unexpected peer view command")
				}
			case "chart":
				if !extended || c.Command != "" {
					return nil, errors.New("unsupported peer chart")
				}
			case "button", "form":
				if !extended && (c.Row != 0 || c.Preset != nil || c.Choices != nil || c.DisabledReason != "") {
					continue
				}
				if c.Command == "" {
					return nil, errors.New("missing peer view command")
				}
			default:
				return nil, errors.New("unsupported peer view component")
			}
			if c.Command != "" {
				if !allowed[c.Command] || !slices.Contains(desc.Commands, c.Command) {
					continue
				}
				if c.Ticket == "" || model.TargetRevisions[c.Ticket] == "" {
					return nil, errors.New("missing peer view binding")
				}
				if out.TargetRevisions == nil {
					out.TargetRevisions = make(map[string]string)
				}
				out.TargetRevisions[c.Ticket] = model.TargetRevisions[c.Ticket]
			}
			c.Columns = slices.Clone(c.Columns)
			c.Rows = slices.Clone(c.Rows)
			for i, row := range c.Rows {
				c.Rows[i] = slices.Clone(row)
			}
			c.Tickets = slices.Clone(c.Tickets)
			if !extended {
				c.Actions, c.Searchable, c.Sortable, c.PageSize = nil, false, false, 0
			} else if c.Actions != nil {
				actions, err := filter(c.Actions)
				if err != nil {
					return nil, err
				}
				c.Actions = actions
			}
			if c.Children != nil {
				children, err := filter(c.Children)
				if err != nil {
					return nil, err
				}
				c.Children = children
			}
			result = append(result, c)
		}
		return result, nil
	}
	components, err := filter(model.Components)
	if err != nil {
		return ViewResponse{}, err
	}
	out.Components = components
	return out, nil
}
