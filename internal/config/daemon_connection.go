package config

import (
	"fmt"
	"io"
	"strings"

	"gopkg.in/yaml.v3"
)

// ReadDaemonConnection decodes only the address, credential and board needed
// to connect to the running local daemon. It does not validate the rest of the
// on-disk draft or load plugins. Use LoadReader to validate a config for use.
func ReadDaemonConnection(r io.Reader) (*Config, error) {
	var fields struct {
		TicketsDir string `yaml:"tickets_dir"`
		Web        struct {
			Enabled *bool  `yaml:"enabled"`
			Host    string `yaml:"host"`
			Port    int    `yaml:"port"`
			Token   string `yaml:"token"`
		} `yaml:"web"`
	}
	if err := yaml.NewDecoder(r).Decode(&fields); err != nil {
		return nil, fmt.Errorf("parsing daemon connection settings: %w", err)
	}
	cfg := &Config{TicketsDir: fields.TicketsDir, Web: Web{
		Enabled: fields.Web.Enabled, Host: fields.Web.Host, Port: fields.Web.Port, Token: fields.Web.Token,
	}}
	cfg.applyDaemonConnectionDefaults()
	if cfg.Web.Port < 1 || cfg.Web.Port > 65535 {
		return nil, fmt.Errorf("web.port must be between 1 and 65535 (or 0 for the default)")
	}
	if strings.ContainsFunc(cfg.Web.Token, func(r rune) bool { return (r < ' ' && r != '\t') || r == 0x7f }) {
		return nil, fmt.Errorf("web.token contains an invalid HTTP header character")
	}
	return cfg, nil
}

func (c *Config) applyDaemonConnectionDefaults() {
	if c.TicketsDir == "" {
		c.TicketsDir = "~/.kontora/tickets"
	}
	if c.Web.Enabled == nil {
		c.Web.Enabled = new(true)
	}
	if c.Web.Host == "" {
		c.Web.Host = "127.0.0.1"
	}
	if c.Web.Port == 0 {
		c.Web.Port = 8080
	}
}
