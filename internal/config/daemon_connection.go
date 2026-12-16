package config

import (
	"fmt"
	"io"
	"net/netip"

	"gopkg.in/yaml.v3"
)

// ReadDaemonConnection decodes only the address, credential and board needed
// to connect to the running local daemon. It does not validate the rest of the
// on-disk draft or load plugins. Use LoadReader to validate a config for use.
func ReadDaemonConnection(r io.Reader) (*Config, error) {
	var fields struct {
		TicketsDir string `yaml:"tickets_dir"`
		Web        struct {
			Enabled     *bool        `yaml:"enabled"`
			Host        string       `yaml:"host"`
			ListenHosts []netip.Addr `yaml:"listen_hosts"`
			Port        int          `yaml:"port"`
			Token       yaml.Node    `yaml:"token"`
		} `yaml:"web"`
	}
	var doc yaml.Node
	if err := yaml.NewDecoder(r).Decode(&doc); err != nil {
		return nil, fmt.Errorf("parsing daemon connection settings: %w", err)
	}
	if err := projectDaemonConnection(&doc).Decode(&fields); err != nil {
		return nil, fmt.Errorf("parsing daemon connection settings: %w", err)
	}
	var token WebTokenSource
	if err := token.UnmarshalYAML(&fields.Web.Token); err != nil {
		return nil, err
	}
	cfg := &Config{TicketsDir: fields.TicketsDir, Web: Web{
		Enabled: fields.Web.Enabled, Host: fields.Web.Host, ListenHosts: fields.Web.ListenHosts, Port: fields.Web.Port, Token: token,
	}}
	cfg.applyDaemonConnectionDefaults()
	if err := cfg.Web.ValidateConnection(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (w Web) ValidateConnection() error {
	if w.Port < 0 || w.Port > 65535 {
		return fmt.Errorf("web.port must be between 1 and 65535 (or 0 for the default)")
	}
	if w.ListenHosts != nil {
		if w.Host != "" {
			return fmt.Errorf("set either web.host or web.listen_hosts, not both")
		}
		if len(w.ListenHosts) == 0 {
			return fmt.Errorf("web.listen_hosts needs at least one IP address")
		}
		seen := make(map[netip.Addr]bool, len(w.ListenHosts))
		for _, ip := range w.ListenHosts {
			if !ip.IsValid() || ip.IsUnspecified() || ip.IsMulticast() || ip.Is4In6() || ip.Zone() != "" {
				return fmt.Errorf("web.listen_hosts needs a specific IPv4 or IPv6 address without a zone, got %q", ip)
			}
			if seen[ip] {
				return fmt.Errorf("duplicate address %q in web.listen_hosts", ip)
			}
			seen[ip] = true
		}
	}
	return validateWebTokenHeader(w.Token.Literal, "web.token")
}

func (w Web) BindHosts() []string {
	if len(w.ListenHosts) == 0 {
		return []string{w.Host}
	}
	hosts := make([]string, len(w.ListenHosts))
	for i, ip := range w.ListenHosts {
		hosts[i] = ip.String()
	}
	return hosts
}

func (w Web) LocalClientHost() string {
	for _, ip := range w.ListenHosts {
		if ip.IsLoopback() {
			return ip.String()
		}
	}
	if len(w.ListenHosts) > 0 {
		// Let the client reject automatic discovery and give an explicit URL.
		return w.ListenHosts[0].String()
	}
	return w.Host
}

// YAML decoding rejects duplicate keys even for fields the destination ignores.
// Project the mappings first so only connection keys and their merges are checked.
func projectDaemonConnection(root *yaml.Node) *yaml.Node {
	type projection struct {
		node *yaml.Node
		web  bool
	}
	seen := make(map[projection]*yaml.Node)
	var project func(*yaml.Node, bool) *yaml.Node
	project = func(node *yaml.Node, web bool) *yaml.Node {
		key := projection{node, web}
		if projected := seen[key]; projected != nil {
			return projected
		}
		out := *node
		out.Content = nil
		seen[key] = &out
		switch node.Kind {
		case yaml.ScalarNode:
		case yaml.DocumentNode, yaml.SequenceNode:
			for _, child := range node.Content {
				out.Content = append(out.Content, project(child, web))
			}
		case yaml.AliasNode:
			out.Alias = project(node.Alias, web)
		case yaml.MappingNode:
			for i := 0; i < len(node.Content); i += 2 {
				field, value := node.Content[i], node.Content[i+1]
				if field.Kind == yaml.ScalarNode && field.ShortTag() == "!!merge" && field.Value == "<<" {
					out.Content = append(out.Content, field, project(value, web))
					continue
				}
				var name string
				if unalias(field).Kind != yaml.ScalarNode || field.Decode(&name) != nil {
					continue
				}
				switch {
				case !web && name == "web":
					value = project(value, true)
				case !web && name == "tickets_dir":
				case web && (name == "enabled" || name == "host" || name == "listen_hosts" || name == "port" || name == "token"):
				default:
					continue
				}
				out.Content = append(out.Content, field, value)
			}
		}
		return &out
	}
	return project(root, false)
}

func (c *Config) applyDaemonConnectionDefaults() {
	if c.TicketsDir == "" {
		c.TicketsDir = "~/.kontora/tickets"
	}
	if c.Web.Enabled == nil {
		c.Web.Enabled = new(true)
	}
	if c.Web.Host == "" && c.Web.ListenHosts == nil {
		c.Web.Host = "127.0.0.1"
	}
	if c.Web.Port == 0 {
		c.Web.Port = 8080
	}
}
