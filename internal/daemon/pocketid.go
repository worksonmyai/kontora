package daemon

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func (d *Daemon) prepareWebAuth(ctx context.Context, cfg *config.Config, tasksDir string) (*web.PocketID, error) {
	if d.pocketIDConfigPath == "" {
		return nil, discoverControlAuthority(tasksDir)
	}
	host, err := pocketIDBoardHost(cfg.Web)
	if err != nil {
		return nil, err
	}
	if err := checkPocketIDAuthority(tasksDir); err != nil {
		return nil, err
	}
	path := d.pocketIDConfigPath
	if !filepath.IsAbs(path) {
		if d.configPath == "" {
			return nil, errors.New("a relative pocket_id path requires a main config file")
		}
		dir, _ := filepath.Split(d.configPath)
		base, err := config.DirectoryIdentity(dir + ".")
		if err != nil {
			return nil, errors.New("cannot resolve pocket_id relative to the main config file")
		}
		path = strings.TrimSuffix(base, string(filepath.Separator)) + string(filepath.Separator) + path
	}
	credentials, err := config.LoadPocketID(path)
	if err != nil {
		return nil, err
	}
	return web.NewPocketID(ctx, credentials, host)
}

func checkPocketIDAuthority(dir string) error {
	err := ticket.CheckBoardControl(dir)
	switch {
	case errors.Is(err, ticket.ErrManaged):
		return fmt.Errorf("cannot use Pocket ID with restricted authority: %w", err)
	case err != nil:
		return fmt.Errorf("cannot verify Pocket ID board authority: %w", err)
	default:
		return nil
	}
}

func (d *Daemon) validatePocketIDMutation(cur, next *config.Config) error {
	if next.PocketIDConfigPath != cur.PocketIDConfigPath {
		return errors.New("change pocket_id in the config file while the daemon is stopped")
	}
	if d.pocketIDConfigPath == "" {
		return nil
	}
	nextHost, err := pocketIDBoardHost(next.Web)
	if err != nil {
		return err
	}
	curHost, err := pocketIDBoardHost(cur.Web)
	if err != nil {
		return err
	}
	if nextHost != curHost {
		return errors.New("cannot change the Pocket ID board hostname in web.allowed_hosts while the daemon is running")
	}
	if err := checkPocketIDAuthority(cur.TicketsDir); err != nil {
		return err
	}
	// Resolve symlinks before joining the control path, as startup does.
	// Save and reload must not create the proposed board directory.
	dir, err := config.DirectoryIdentity(next.TicketsDir)
	if err != nil {
		return fmt.Errorf("cannot verify Pocket ID board authority: resolving tickets dir: %w", err)
	}
	if dir == cur.TicketsDir {
		return nil
	}
	return checkPocketIDAuthority(dir)
}

func pocketIDBoardHost(w config.Web) (string, error) {
	if w.Enabled == nil || !*w.Enabled {
		return "", errors.New("enable web.enabled to use Pocket ID")
	}
	if w.BBOrigin != "" {
		return "", errors.New("cannot use Pocket ID with web.bb_origin")
	}
	if w.TrustLoopback {
		return "", errors.New("cannot use Pocket ID with web.trust_loopback")
	}
	if len(w.AllowedHosts) == 1 && validPocketIDBoardHost(w.AllowedHosts[0]) {
		return strings.ToLower(w.AllowedHosts[0]), nil
	}
	return "", errors.New("set exactly one DNS hostname in web.allowed_hosts for Pocket ID (no scheme, port, path, wildcard, or loopback host)")
}

// Require a bare DNS hostname, not a URL or IP literal. In particular a
// browser can interpret dotted/short decimal or hexadecimal names as IPv4.
func validPocketIDBoardHost(host string) bool {
	lower := strings.ToLower(host)
	if len(host) > 253 || lower == "localhost" || strings.HasSuffix(lower, ".localhost") {
		return false
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' ||
			strings.ContainsFunc(label, func(r rune) bool {
				return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-'
			}) {
			return false
		}
	}
	last := strings.ToLower(labels[len(labels)-1])
	if hex, ok := strings.CutPrefix(last, "0x"); ok && !strings.ContainsFunc(hex, func(r rune) bool {
		return (r < 'a' || r > 'f') && (r < '0' || r > '9')
	}) {
		return false
	}
	return strings.ContainsFunc(last, func(r rune) bool { return 'a' <= r && r <= 'z' })
}
