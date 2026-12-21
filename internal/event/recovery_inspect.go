package event

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"strings"
)

// PluginOwner returns the instance portion of a saved subscription. Never
// infer ownership from the package identity: instances can share a package.
func (r Route) PluginOwner() (string, error) {
	owner, id, ok := strings.CutLast(r.Subscription, "/")
	if !ok || owner == "" || id == "" || strings.ContainsAny(r.Subscription, " \t\r\n") || strings.TrimSpace(r.Identity) == "" {
		return "", fmt.Errorf("invalid subscription %q", r.Subscription)
	}
	return owner, nil
}

// InspectUnresolved reads committed records without performing any startup
// recovery. Only the daemon can decide the outcome of an interrupted replace.
func InspectUnresolved(dir, name string) ([]Delivery, error) {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("plugin journal must be a private directory: %s", dir)
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	j := Journal{dir: dir}
	var out []Delivery
	for _, f := range files {
		if strings.HasPrefix(f.Name(), ".pending-") && f.Type().IsRegular() {
			continue
		}
		r, err := j.read(f, func(data []byte, dst any) error { return json.Unmarshal(data, dst, json.RejectUnknownMembers(true)) })
		if err != nil {
			return nil, err
		}
		j.sequence = r.Sequence
		if r.Intent != nil {
			return nil, fmt.Errorf("unresolved replacement intent %s for event %s", f.Name(), r.Deliveries[0].Event.ID)
		}
		for _, d := range r.Deliveries {
			owner, err := d.PluginOwner()
			if err != nil {
				return nil, fmt.Errorf("event %s: %w", d.Event.ID, err)
			}
			if d.Attempts < 0 || d.ResolvedAt.IsZero() != (d.Resolution == "") || d.Resolution != "" && d.State != "cancelled" {
				return nil, fmt.Errorf("invalid delivery state for event %s", d.Event.ID)
			}
			if owner == name && d.State != "acked" && d.State != "cancelled" {
				out = append(out, d)
			}
		}
	}
	return out, nil
}
