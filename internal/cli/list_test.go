package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
)

func TestListEpicMetadata(t *testing.T) {
	dir := t.TempDir()
	writeTicket(t, dir, "e1.md", "---\nid: e1\nkind: epic\nepic_execution: agent\nstatus: open\nkontora: true\nchildren: [c2, c1]\nbranch: integration\nbase_branch: main\n---\n# Epic\n")
	writeTicket(t, dir, "e2.md", "---\nid: e2\nkind: epic\nstatus: open\nkontora: true\n---\n# Passive\n")
	items, err := LocalItems(&config.Config{TicketsDir: dir, DefaultAgent: "a"})
	require.NoError(t, err)
	var out bytes.Buffer
	require.NoError(t, RenderList(Listing{Items: items}, &out, ListOpts{JSON: true}))
	var rows []map[string]any
	require.NoError(t, json.Unmarshal(out.Bytes(), &rows))
	require.Len(t, rows, 2)
	assert.Equal(t, "epic", rows[0]["kind"])
	assert.Equal(t, "agent", rows[0]["epic_execution"])
	assert.Equal(t, []any{"c2", "c1"}, rows[0]["child_order"])
	assert.Equal(t, "integration", rows[0]["branch"])
	assert.Equal(t, "main", rows[0]["base_branch"])
	assert.Equal(t, []any{}, rows[1]["child_order"])
	assert.NotContains(t, rows[1], "stage")
	assert.NotContains(t, rows[1], "agent")
}

// listFixture writes one ticket per spec line of the form
// "<id> <status> [dep=<id>] [path=<path>]".
func listFixture(t *testing.T, specs ...string) *config.Config {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{
		TicketsDir:   dir,
		DefaultAgent: "claude-sonnet",
		Agents:       map[string]config.Agent{"claude-sonnet": {Binary: "claude"}},
		Projects: map[string]config.Project{
			"alpha": {Path: "/tmp/alpha"},
			"beta":  {Path: "/tmp/beta"},
		},
	}
	for i, spec := range specs {
		fields := strings.Fields(spec)
		id, status := fields[0], fields[1]
		dep, path := "[]", "/tmp/alpha"
		for _, f := range fields[2:] {
			switch {
			case strings.HasPrefix(f, "dep="):
				dep = "[" + strings.TrimPrefix(f, "dep=") + "]"
			case strings.HasPrefix(f, "path="):
				path = strings.TrimPrefix(f, "path=")
			}
		}
		// Distinct creation times keep the ready and blocked order stable.
		content := "---\nid: " + id + "\nkontora: true\nstatus: " + status +
			"\npath: " + path + "\ndeps: " + dep +
			"\ncreated: 2026-01-0" + string(rune('1'+i)) + "T00:00:00Z\n---\n# Title " + id + "\n\nbody of " + id + "\n"
		require.NoError(t, os.WriteFile(filepath.Join(dir, id+".md"), []byte(content), 0o644))
	}
	return cfg
}

func listIDs(t *testing.T, cfg *config.Config, opts ListOpts) []string {
	t.Helper()
	opts.JSON = true
	var buf bytes.Buffer
	require.NoError(t, List(cfg, &buf, opts))
	var items []ListItem
	require.NoError(t, json.Unmarshal(buf.Bytes(), &items))
	ids := make([]string, len(items))
	for i, it := range items {
		ids[i] = it.ID
	}
	return ids
}

func TestListFilters(t *testing.T) {
	specs := []string{
		"tst-run in_progress",
		"tst-ready todo",
		"tst-block todo dep=tst-open",
		"tst-open open",
		"tst-done done",
		"tst-closed closed",
		"tst-arch archived",
		"tst-beta todo path=/tmp/beta",
	}

	cases := []struct {
		name    string
		opts    ListOpts
		wantIDs []string
	}{
		{
			name:    "the default hides closed and archived",
			wantIDs: []string{"tst-run", "tst-beta", "tst-block", "tst-ready", "tst-open"},
		},
		{
			name:    "closed adds done and legacy closed but not archived",
			opts:    ListOpts{ShowClosed: true},
			wantIDs: []string{"tst-run", "tst-beta", "tst-block", "tst-ready", "tst-open", "tst-done", "tst-closed"},
		},
		{
			name:    "archived adds only archived",
			opts:    ListOpts{ShowArchived: true},
			wantIDs: []string{"tst-run", "tst-beta", "tst-block", "tst-ready", "tst-open", "tst-arch"},
		},
		{
			name:    "status selects one status",
			opts:    ListOpts{Status: "open"},
			wantIDs: []string{"tst-open"},
		},
		{
			// Naming a hidden status is asking to see it, so neither of these
			// needs its own --closed or --archived.
			name:    "status selects a closed status on its own",
			opts:    ListOpts{Status: "done"},
			wantIDs: []string{"tst-done"},
		},
		{
			name:    "status selects the legacy closed status on its own",
			opts:    ListOpts{Status: "closed"},
			wantIDs: []string{"tst-closed"},
		},
		{
			name:    "status selects archived on its own",
			opts:    ListOpts{Status: "archived"},
			wantIDs: []string{"tst-arch"},
		},
		{
			name:    "project selects by configured project",
			opts:    ListOpts{Project: "beta"},
			wantIDs: []string{"tst-beta"},
		},
		{
			name:    "path selects by repository path",
			opts:    ListOpts{Path: "/tmp/beta"},
			wantIDs: []string{"tst-beta"},
		},
		{
			name: "ready selects unblocked todo tickets in scheduler order",
			opts: ListOpts{Ready: true},
			// tst-ready was created before tst-beta.
			wantIDs: []string{"tst-ready", "tst-beta"},
		},
		{
			name:    "blocked selects the waiting todo tickets",
			opts:    ListOpts{Blocked: true},
			wantIDs: []string{"tst-block"},
		},
		{
			name:    "limit cuts the result",
			opts:    ListOpts{Ready: true, Limit: 1},
			wantIDs: []string{"tst-ready"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := listFixture(t, specs...)
			assert.Equal(t, tc.wantIDs, listIDs(t, cfg, tc.opts))
		})
	}
}

func TestListJSON(t *testing.T) {
	cfg := listFixture(t, "tst-block todo dep=tst-open", "tst-open open")

	var buf bytes.Buffer
	require.NoError(t, List(cfg, &buf, ListOpts{JSON: true, Status: "todo"}))

	var raw []map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &raw), "stdout must parse as JSON")
	require.Len(t, raw, 1)

	got := raw[0]
	assert.NotContains(t, got, "body", "a listing must not carry the ticket body")
	for _, key := range []string{"id", "title", "status", "path", "project", "deps", "links", "ready", "blockers", "created_at"} {
		assert.Contains(t, got, key)
	}
	assert.Equal(t, "tst-block", got["id"])
	assert.Equal(t, "Title tst-block", got["title"])
	assert.Equal(t, "alpha", got["project"])
	assert.Equal(t, false, got["ready"])
	assert.Equal(t, []any{"tst-open"}, got["blockers"])
	assert.Equal(t, []any{"tst-open"}, got["deps"])
	assert.Equal(t, []any{}, got["links"], "an empty relation list is an array, not null")
}

func TestListJSONEmptyIsAnArray(t *testing.T) {
	cfg := listFixture(t)

	var buf bytes.Buffer
	require.NoError(t, List(cfg, &buf, ListOpts{JSON: true}))
	assert.Equal(t, "[]\n", buf.String())
}

func TestFilterListAttention(t *testing.T) {
	for _, tc := range []struct {
		name string
		item ListItem
		want bool
	}{
		{name: "review", item: ListItem{Status: "human_review"}, want: true},
		{name: "question", item: ListItem{Status: "todo", WaitingForInput: true}, want: true},
		{name: "both", item: ListItem{Status: "human_review", WaitingForInput: true}, want: true},
		{name: "neither", item: ListItem{Status: "todo"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := FilterList([]ListItem{tc.item}, ListOpts{Attention: true})
			if tc.want {
				assert.Equal(t, []ListItem{tc.item}, got.Items)
			} else {
				assert.Empty(t, got.Items)
			}
		})
	}
}

func TestListRejectsContradictoryFilters(t *testing.T) {
	for _, tc := range []struct {
		opts ListOpts
		want string
	}{
		{ListOpts{Ready: true, Blocked: true}, "--ready and --blocked"},
		{ListOpts{Attention: true, Status: "todo"}, "--attention and --status"},
		{ListOpts{Attention: true, Ready: true}, "--attention and --ready"},
		{ListOpts{Attention: true, Blocked: true}, "--attention and --blocked"},
		{ListOpts{Attention: true, ShowClosed: true}, "--attention and --closed"},
		{ListOpts{Attention: true, ShowArchived: true}, "--attention and --archived"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			require.ErrorContains(t, tc.opts.Validate(), tc.want)
		})
	}
}

func TestListTableCarriesBlockers(t *testing.T) {
	cfg := listFixture(t, "tst-block todo dep=tst-open", "tst-open open")

	var buf bytes.Buffer
	require.NoError(t, List(cfg, &buf, ListOpts{Blocked: true}))

	out := buf.String()
	assert.Contains(t, out, "BLOCKED BY")
	assert.Contains(t, out, "tst-open")
	assert.Contains(t, out, "alpha")
	assert.Contains(t, out, "Title tst-block")
}

// A missing dependency blocks: nothing on disk says that work is finished.
func TestListBlockedByMissingDependency(t *testing.T) {
	cfg := listFixture(t, "tst-block todo dep=ghost")
	assert.Equal(t, []string{"tst-block"}, listIDs(t, cfg, ListOpts{Blocked: true}))
	assert.Empty(t, listIDs(t, cfg, ListOpts{Ready: true}))
}

// An archived dependency is closed, so it releases its dependents even though a
// default listing hides it.
func TestListArchivedDependencyIsResolved(t *testing.T) {
	cfg := listFixture(t, "tst-ready todo dep=tst-arch", "tst-arch archived")
	assert.Equal(t, []string{"tst-ready"}, listIDs(t, cfg, ListOpts{Ready: true}))
}

func TestListSecondaryDependencyStatus(t *testing.T) {
	cases := []struct {
		name      string
		primary   []string
		secondary []string
		ready     bool
	}{
		{name: "done", secondary: []string{"done"}, ready: true},
		{name: "cancelled", secondary: []string{"cancelled"}, ready: true},
		{name: "archived", secondary: []string{"archived"}, ready: true},
		{name: "legacy closed", secondary: []string{"closed"}, ready: true},
		{name: "open", secondary: []string{"open"}},
		{name: "todo", secondary: []string{"todo"}},
		{name: "in progress", secondary: []string{"in_progress"}},
		{name: "unknown", secondary: []string{"unknown"}},
		{name: "missing"},
		{name: "primary unresolved wins", primary: []string{"open"}, secondary: []string{"done"}},
		{name: "primary unknown wins", primary: []string{"unknown"}, secondary: []string{"done"}},
		{name: "primary resolved wins", primary: []string{"done"}, secondary: []string{"open"}, ready: true},
		{name: "duplicate resolved", secondary: []string{"done", "done"}},
		{name: "duplicate mixed", secondary: []string{"open", "done"}},
		{name: "three duplicates", secondary: []string{"done", "done", "done"}},
		{name: "primary wins over duplicates", primary: []string{"done"}, secondary: []string{"open", "open"}, ready: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			specs := []string{"tst-work todo dep=tst-dep"}
			for _, status := range tc.primary {
				specs = append(specs, "tst-dep "+status)
			}
			cfg := listFixture(t, specs...)
			for _, status := range tc.secondary {
				secondary := listFixture(t, "tst-dep "+status)
				cfg.SecondaryTicketsDirs = append(cfg.SecondaryTicketsDirs, config.SecondaryTicketsDir{Path: secondary.TicketsDir})
			}
			items, err := LocalItems(cfg)
			require.NoError(t, err)
			require.Len(t, items, 1+len(tc.primary), "secondary rows must not enter the listing")
			var work ListItem
			for _, item := range items {
				if item.ID == "tst-work" {
					work = item
				}
			}
			require.Equal(t, "tst-work", work.ID)
			assert.Equal(t, tc.ready, work.Ready)
			if tc.ready {
				assert.Empty(t, work.Blockers)
				assert.Equal(t, []string{"tst-work"}, listIDs(t, cfg, ListOpts{Ready: true}))
				assert.Empty(t, listIDs(t, cfg, ListOpts{Blocked: true}))
			} else {
				assert.Equal(t, []string{"tst-dep"}, work.Blockers)
				assert.Empty(t, listIDs(t, cfg, ListOpts{Ready: true}))
				assert.Equal(t, []string{"tst-work"}, listIDs(t, cfg, ListOpts{Blocked: true}))
			}
		})
	}
}

func TestListSecondaryDependenciesUseCanonicalFiles(t *testing.T) {
	cfg := listFixture(t, "tst-work todo dep=tst-dep")
	secondary := listFixture(t, "tst-dep done", "tst-secondary todo")
	cfg.SecondaryTicketsDirs = []config.SecondaryTicketsDir{{Path: secondary.TicketsDir}, {Path: t.TempDir()}}
	writeTicket(t, secondary.TicketsDir, "tst-dep 2.md", "---\nid: tst-dep\nstatus: open\n---\n# Conflict\n")
	writeTicket(t, cfg.SecondaryTicketsDirs[1].Path, "wrong-name.md", "---\nid: tst-dep\nstatus: open\n---\n# Wrong name\n")
	assert.Equal(t, []string{"tst-work"}, listIDs(t, cfg, ListOpts{Ready: true}))
	assert.Equal(t, []string{"tst-work"}, listIDs(t, cfg, ListOpts{ShowClosed: true, ShowArchived: true}))

	require.NoError(t, os.Remove(filepath.Join(secondary.TicketsDir, "tst-dep.md")))
	assert.Equal(t, []string{"tst-work"}, listIDs(t, cfg, ListOpts{Blocked: true}))
	assert.Empty(t, listIDs(t, cfg, ListOpts{Ready: true}))
}

func TestListSecondaryFolderUnavailable(t *testing.T) {
	for _, mode := range []string{"missing", "not a directory", "unreadable"} {
		t.Run(mode, func(t *testing.T) {
			cfg := listFixture(t, "tst-work todo dep=tst-dep")
			path := filepath.Join(t.TempDir(), "secondary")
			switch mode {
			case "not a directory":
				require.NoError(t, os.WriteFile(path, []byte("unchanged"), 0o600))
			case "unreadable":
				require.NoError(t, os.Mkdir(path, 0o700))
				writeTicket(t, path, "tst-dep.md", "---\nid: tst-dep\nstatus: done\n---\n# Dependency\n")
				require.NoError(t, os.Chmod(path, 0))
				t.Cleanup(func() { _ = os.Chmod(path, 0o700) })
				if _, err := os.ReadDir(path); err == nil {
					t.Skip("the current user can read directories without permission bits")
				}
			}
			cfg.SecondaryTicketsDirs = []config.SecondaryTicketsDir{{Path: path}}
			assert.Equal(t, []string{"tst-work"}, listIDs(t, cfg, ListOpts{Blocked: true}))
			assert.Empty(t, listIDs(t, cfg, ListOpts{Ready: true}))
			if mode == "missing" {
				assert.NoDirExists(t, path)
			}
		})
	}
}

func TestListSecondaryAliases(t *testing.T) {
	for _, tc := range []struct {
		name      string
		secondary bool
		duplicate bool
	}{
		{name: "primary only"},
		{name: "primary and secondary", secondary: true},
		{name: "duplicate secondary", secondary: true, duplicate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := listFixture(t, "tst-work todo")
			cfg.SecondaryTicketsDirs = []config.SecondaryTicketsDir{{Path: cfg.TicketsDir}, {Path: cfg.TicketsDir}}
			if tc.secondary {
				secondary := config.SecondaryTicketsDir{Path: listFixture(t, "tst-secondary todo").TicketsDir}
				cfg.SecondaryTicketsDirs = append(cfg.SecondaryTicketsDirs, secondary)
				if tc.duplicate {
					cfg.SecondaryTicketsDirs = append(cfg.SecondaryTicketsDirs, secondary)
				}
			}
			items, err := LocalItems(cfg)
			if tc.duplicate {
				require.ErrorContains(t, err, "secondary_tickets_dirs[3]")
				assert.ErrorContains(t, err, "aliases secondary_tickets_dirs[2]")
				return
			}
			require.NoError(t, err)
			require.Len(t, items, 1)
			assert.Equal(t, "tst-work", items[0].ID)
		})
	}
}
