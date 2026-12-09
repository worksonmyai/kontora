package config

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

type BotProfile struct {
	Name    string `yaml:"name"`
	Brief   string `yaml:"brief"`
	Project string `yaml:"project,omitempty"`
	Agent   string `yaml:"agent"`
}

var botIDPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

func ValidBotID(id string) bool { return botIDPattern.MatchString(id) }

func (c *Config) validateBots() error {
	for _, id := range slices.Sorted(maps.Keys(c.Bots)) {
		p := c.Bots[id]
		if !ValidBotID(id) {
			return fmt.Errorf("bots: invalid ID %q", id)
		}
		if len(p.Name) > 200 || strings.TrimSpace(p.Name) == "" || strings.ContainsFunc(p.Name, unicode.IsControl) {
			return fmt.Errorf("bots.%s: invalid name", id)
		}
		if len(p.Brief) > 65536 || !utf8.ValidString(p.Brief) || strings.ContainsRune(p.Brief, 0) {
			return fmt.Errorf("bots.%s: invalid brief", id)
		}
		if agent, ok := c.Agents[p.Agent]; !ok || agent.Kind() == "" {
			return fmt.Errorf("bots.%s: agent %q must be a configured Claude or Pi agent", id, p.Agent)
		}
		if _, ok := c.Projects[p.Project]; p.Project != "" && !ok {
			return fmt.Errorf("bots.%s: unknown project %q", id, p.Project)
		}
	}
	return nil
}
