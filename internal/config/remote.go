package config

import (
	"cmp"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

const TailnetHTTP = "tailnet-http"

var (
	tailnetIPv4 = netip.MustParsePrefix("100.64.0.0/10")
	tailnetIPv6 = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
)

func IsTailnetAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	return tailnetIPv4.Contains(ip) || tailnetIPv6.Contains(ip)
}

func validRemoteTransport(transport string) bool {
	return transport == "" || transport == "https" || transport == TailnetHTTP
}

type RemoteServer struct {
	Transport string `yaml:"transport,omitempty"`
	Name      string `yaml:"name"`
	ID        string `yaml:"id,omitempty"`
	URL       string `yaml:"url"`
	TokenFile string `yaml:"token_file"`
	Color     string `yaml:"color,omitempty"`
}

func (s RemoteServer) BoardID() string { return cmp.Or(s.ID, s.Name) }

type RemoteAccess struct {
	ID      string         `yaml:"id"`
	Clients []RemoteClient `yaml:"clients,omitempty"`
}

type RemoteClient struct {
	Transport      string `yaml:"transport,omitempty"`
	Name           string `yaml:"name"`
	TokenFile      string `yaml:"token_file"`
	PluginAccess   string `yaml:"plugin_access,omitempty"`
	TicketTransfer string `yaml:"ticket_transfer,omitempty"`
}

func (c RemoteClient) EffectivePluginAccess() string { return cmp.Or(c.PluginAccess, "off") }

func validateRemoteYAML(servers, access *yaml.Node) error {
	if err := validateRemoteListYAML("remote_servers", servers); err != nil {
		return err
	}
	if access.IsZero() {
		return nil
	}
	var fields struct{ ID, Clients yaml.Node }
	if access.Decode(&fields) != nil {
		return errors.New("remote_access must be a mapping with an id and optional clients")
	}
	if id := unalias(&fields.ID); id.Kind != yaml.ScalarNode || id.ShortTag() != "!!str" || id.Value == "" {
		return errors.New("remote_access.id must be a nonempty string")
	}
	return validateRemoteListYAML("remote_access.clients", &fields.Clients)
}

func validateRemoteListYAML(section string, node *yaml.Node) error {
	if node.IsZero() {
		return nil
	}
	var entries []map[string]yaml.Node
	if node.Decode(&entries) != nil || entries == nil {
		return fmt.Errorf("%s must be a list of mappings", section)
	}
	for i, entry := range entries {
		if entry == nil {
			return fmt.Errorf("%s[%d] must be a mapping", section, i)
		}
		for key, field := range entry {
			value := unalias(&field)
			if value.Kind != yaml.ScalarNode || value.ShortTag() != "!!str" {
				return fmt.Errorf("%s[%d].%s must be a string", section, i, key)
			}
			if (key == "plugin_access" || key == "ticket_transfer" || key == "transport") && value.Value == "" {
				return fmt.Errorf("%s[%d].%s must not be empty", section, i, key)
			}
		}
	}
	return nil
}

var boardIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

func (access RemoteAccess) Validate(pocketID bool) error {
	if (access.ID != "" || access.Clients != nil) && !boardIDPattern.MatchString(access.ID) {
		return fmt.Errorf("remote_access.id must match %s", boardIDPattern)
	}
	clients := make(map[string]bool)
	for i, client := range access.Clients {
		if err := validateRemotePeer(client.Name, client.TokenFile, clients); err != nil {
			return fmt.Errorf("remote_access.clients[%d]: %w", i, err)
		}
		if !validRemoteTransport(client.Transport) {
			return fmt.Errorf("remote_access.clients[%d].transport must be https or tailnet-http", i)
		}
		if pocketID && client.Transport == TailnetHTTP {
			return fmt.Errorf("remote_access.clients[%d].transport cannot be tailnet-http with pocket_id", i)
		}
		switch client.TicketTransfer {
		case "", "off", "move":
		default:
			return fmt.Errorf("remote_access.clients[%d].ticket_transfer must be off or move", i)
		}
		switch client.EffectivePluginAccess() {
		case "off", "views", "commands":
		default:
			return fmt.Errorf("remote_access.clients[%d].plugin_access must be off, views, or commands", i)
		}
	}
	return nil
}

func (c *Config) validateRemoteConnections() error {
	if err := c.RemoteAccess.Validate(c.PocketIDConfigPath != ""); err != nil {
		return err
	}
	servers := make(map[string]bool)
	ids := make(map[string]bool)
	for i, server := range c.RemoteServers {
		if err := validateRemotePeer(server.Name, server.TokenFile, servers); err != nil {
			return fmt.Errorf("remote_servers[%d]: %w", i, err)
		}
		id := server.BoardID()
		switch {
		case !boardIDPattern.MatchString(id):
			return fmt.Errorf("remote_servers[%d]: set id to a board ID matching %s", i, boardIDPattern)
		case id == c.RemoteAccess.ID:
			return fmt.Errorf("remote_servers[%d]: cannot connect to this board (remote_access.id)", i)
		case ids[id]:
			return fmt.Errorf("remote_servers[%d]: duplicate board ID", i)
		}
		ids[id] = true
		if !validRemoteTransport(server.Transport) {
			return fmt.Errorf("remote_servers[%d].transport must be https or tailnet-http", i)
		}
		if !validRemoteURL(server.URL, server.Transport) {
			if server.Transport == TailnetHTTP {
				return fmt.Errorf("remote_servers[%d].url must be an HTTP origin with a Tailscale IP address for transport: tailnet-http", i)
			}
			return fmt.Errorf("remote_servers[%d].url must be an HTTPS origin without credentials, path, query or fragment (HTTP requires loopback or a Tailscale IP with transport: tailnet-http)", i)
		}
		if err := validateInstanceColor(server.Color); err != nil {
			return fmt.Errorf("remote_servers[%d].color: %w", i, err)
		}
	}
	return nil
}

func validateRemotePeer(name, path string, names map[string]bool) error {
	if name == "" || strings.TrimSpace(name) != name || strings.ContainsFunc(name, unicode.IsControl) || strings.ContainsAny(name, "\u2028\u2029") {
		return errors.New("name must be a single line without surrounding whitespace")
	}
	key := strings.ToLower(name)
	if names[key] {
		return errors.New("duplicate name")
	}
	names[key] = true
	if !validTokenFilePath(path) || strings.ContainsAny(path, "\r\n") {
		return errors.New("token_file must be an absolute or ~/ path")
	}
	return nil
}

func validRemoteURL(raw, transport string) bool {
	u, err := url.Parse(raw)
	if err != nil || raw != u.Scheme+"://"+u.Host {
		return false
	}
	host := u.Hostname()
	ip, err := netip.ParseAddr(host)
	if err != nil && (len(host) > 253 || !hostnamePattern.MatchString(host)) {
		return false
	}
	loopbackHTTP := u.Scheme == "http" && (strings.EqualFold(host, "localhost") || ip.IsLoopback())
	if transport == TailnetHTTP {
		if u.Scheme != "http" || !IsTailnetAddr(ip) {
			return false
		}
	} else if u.Scheme != "https" && !loopbackHTTP {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		return err == nil && n > 0 && u.Host == net.JoinHostPort(host, port)
	}
	if ip.Is6() {
		return u.Host == "["+host+"]"
	}
	return u.Host == host
}
