package pluginwire

import (
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
)

// Instance keys follow configured plugin keys, not the stricter local ID
// grammar. Permissions never match patterns, even for an entire instance.
func validTicketFieldKey(key string) bool {
	instance, name, ok := strings.Cut(key, "/")
	return ok && ValidLocalID(name) && len(instance) <= MaxLocalIDLength &&
		instance != "" && instance != "." && instance != ".." && strings.TrimSpace(instance) == instance &&
		!strings.ContainsAny(instance, "*\\\x00\r\n")
}

func ValidPermission(permission string) bool {
	switch permission {
	case "jobs.run", "tickets.note", "tickets.edit", "tickets.relations", "tickets.pause":
		return true
	case "tickets.read", "tickets.write", "tickets.run", "runs.read", "workflows.read", "workflows.release", "automations.read", "automations.run", "config.read", "state.read", "state.write", "exec:*":
		return true
	}
	kind, value, _ := strings.Cut(permission, ":")
	switch kind {
	case "tickets.fields.read", "tickets.fields.write":
		return validTicketFieldKey(value)
	case recordReadGrant, recordWriteGrant:
		return ValidLocalID(value)
	case "events.publish", "events.subscribe":
		return ValidTopic(value)
	case "provider.http", "provider.exec":
		return ValidLocalID(value)
	case "env", "credential":
		return credentialName.MatchString(value)
	case "http":
		u, err := url.Parse(value)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
			value != u.Scheme+"://"+u.Host || strings.Contains(u.Host, "*") || strings.HasSuffix(u.Host, ":") {
			return false
		}
		if port := u.Port(); port != "" {
			n, err := strconv.ParseUint(port, 10, 16)
			return err == nil && n > 0
		}
		return true
	case "exec":
		return filepath.IsAbs(value) && filepath.Clean(value) == value && value != "/" && !strings.ContainsAny(value, "*\x00\r\n")
	}
	return false
}
