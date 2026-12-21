package automation

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/worksonmyai/kontora/internal/event"
)

// InspectRecovery reads only the existing snapshot. A missing scope is normal;
// a scope directory without its snapshot is not evidence of an empty store.
func InspectRecovery(root, scope, name string) ([]Run, []event.Event, error) {
	dir, err := snapshotDirectory(root, scope)
	if err != nil {
		return nil, nil, err
	}
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if !info.IsDir() {
		return nil, nil, fmt.Errorf("invalid automation scope directory %s", dir)
	}
	data, info, err := readSnapshot(filepath.Join(dir, "state.json"))
	if err != nil {
		return nil, nil, err
	}
	if int64(len(data)) != info.Size() {
		return nil, nil, fmt.Errorf("automation snapshot changed during inspection: %s", dir)
	}
	var st snapshot
	if err := decodeSnapshot(data, &st); err != nil {
		return nil, nil, fmt.Errorf("automation snapshot %s: %w", dir, err)
	}
	if st.Scope != scope {
		return nil, nil, fmt.Errorf("automation snapshot scope mismatch in %s", dir)
	}
	var runs []Run
	for _, r := range st.Runs {
		if r.Phase != "terminal" {
			runs = append(runs, r)
		}
	}
	sortRunsNewest(runs)
	var pending []event.Event
	for _, p := range st.Pending {
		matched := false
		for _, route := range p.Routes {
			owner, err := route.PluginOwner()
			if err != nil {
				return nil, nil, fmt.Errorf("completion %s: %w", p.Event.ID, err)
			}
			matched = matched || owner == name
		}
		if matched {
			pending = append(pending, p.Event)
		}
	}
	return runs, pending, nil
}
