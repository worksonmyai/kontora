package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func proseTestConfig(t *testing.T, board, webFields string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	data := fmt.Appendf(nil, "tickets_dir: %q\nlogs_dir: %q\nweb: {%s}\nagents:\n  fixture: {binary: unused}\n", board, t.TempDir(), webFields)
	require.NoError(t, os.WriteFile(path, data, 0o600))
	return path
}

func TestCLIUpdateProseOffline(t *testing.T) {
	board := t.TempDir()
	config := proseTestConfig(t, board, "enabled: false")
	const id = "edited"
	const old = "# Old\r\n\r\nDescription\n\n## Notes\n\n**2026-08-08**\n\nold note\n## Later\nkeep  \r\n"
	path := filepath.Join(board, id+".md")
	require.NoError(t, os.WriteFile(path, []byte("---\nid: "+id+"\nstatus: open\n---\n"+old), 0o600))
	read := func() *ticket.Ticket {
		t.Helper()
		current, err := ticket.ParseFile(path)
		require.NoError(t, err)
		return current
	}

	output, err := runCLI(t, nil, "view", id, "--config", config, "--json")
	require.NoError(t, err, output)
	var reviewed web.TicketInfo
	require.NoError(t, json.Unmarshal([]byte(output), &reviewed), output)
	assert.Equal(t, old, reviewed.Body)
	assert.Equal(t, fmt.Sprintf("%x", sha256.Sum256([]byte(old))), reviewed.BodyHash)

	output, err = runCLI(t, nil, "note", "--config", config, id, "intervening note")
	require.NoError(t, err, output)
	noted := read()
	_, tail := ticket.SplitDescription(noted.Body)
	require.Contains(t, tail, "intervening note")

	out, diagnostics, err := runCLISeparated(t, nil, strings.NewReader("# Stale edit\n"), "update", id,
		"--config", config, "--body-file", "-", "--expected-body-hash", reviewed.BodyHash)
	require.Error(t, err, diagnostics)
	assert.Empty(t, out)
	assert.Contains(t, diagnostics, "ticket body changed")
	assert.Equal(t, noted.Body, read().Body)

	const edited = "# Edited\r\n\r\nUpdated description.  \r\n"
	file := filepath.Join(t.TempDir(), "description.md")
	require.NoError(t, os.WriteFile(file, []byte(edited), 0o600))
	output, err = runCLI(t, nil, "update", id, "--config", config, "--description-file", file)
	require.NoError(t, err, output)
	assert.Contains(t, output, id+" updated")
	assert.Equal(t, edited+tail, read().Body)

	out, diagnostics, err = runCLISeparated(t, nil, strings.NewReader(""), "update", id,
		"--config", config, "--body-file", "-", "--expected-body-hash", ticket.BodyHash(edited+tail))
	require.NoError(t, err, diagnostics)
	assert.JSONEq(t, fmt.Sprintf(`{"id":%q,"body_hash":%q}`, id, ticket.BodyHash("")), out)
	assert.Empty(t, read().Body)
}

func TestCLIUpdateDescriptionRequiresExactDetail(t *testing.T) {
	for _, tc := range []struct {
		name, detail, failure string
	}{
		{name: "supported", detail: `{"id":"archived","description":"# Old\n","description_tail":"## Notes\n"}`},
		{name: "no exact detail route", failure: "cannot verify description-only updates"},
		{name: "older detail shape", detail: `{"id":"archived","body":"# Old\n## Notes\n"}`, failure: "did not confirm description-only support"},
		{name: "differing ticket ID", detail: `{"id":"different","description":"# Old\n","description_tail":""}`, failure: `did not return ticket "archived"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var details, writes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/tickets":
					fmt.Fprint(w, `{"tickets":[{"id":"archived"},{"id":"archived-other"}]}`)
				case "GET /api/tickets/archived":
					fmt.Fprint(w, `{"tickets":[]}`)
				case "GET /api/ticket/archived":
					details.Add(1)
					if tc.detail == "" {
						http.NotFound(w, r)
						return
					}
					fmt.Fprint(w, tc.detail)
				case "PUT /api/tickets/archived":
					assert.EqualValues(t, 1, details.Load())
					writes.Add(1)
					var req web.UpdateTicketRequest
					assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
					assert.Equal(t, new("# New\n"), req.Description)
					assert.Nil(t, req.Body)
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(srv.Close)
			out, diagnostics, err := runCLISeparated(t, nil, strings.NewReader("# New\n"), "update", "archived", "--url", srv.URL, "--description-file", "-")
			assert.EqualValues(t, 1, details.Load())
			if tc.failure != "" {
				require.Error(t, err, diagnostics)
				assert.Contains(t, diagnostics, tc.failure)
				assert.Zero(t, writes.Load())
				return
			}
			require.NoError(t, err, diagnostics)
			assert.Contains(t, out, "archived updated")
			assert.EqualValues(t, 1, writes.Load())
		})
	}
}

func TestCLIUpdateGuardedDoesNotFallBack(t *testing.T) {
	const old = "# Reviewed\n"
	const body = "# New body\r\n"
	saved := fmt.Sprintf(`{"id":"subject","body_hash":%q}`, ticket.BodyHash(body))
	for _, tc := range []struct {
		name, response, failure string
		code                    int
	}{
		{name: "saved", code: 200, response: saved},
		{name: "stale", code: 409, response: `{"error":"ticket body changed"}`, failure: "ticket body changed"},
		{name: "older daemon", code: 404, failure: "does not support guarded body replacement"},
		{name: "older response", code: 200, response: `{"id":"subject","body":"# New body"}`, failure: "did not confirm the saved body hash"},
		{name: "redirect to legacy route", code: 307, failure: "redirects are disabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var guarded, legacy atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/tickets/subject":
					fmt.Fprint(w, `{"id":"subject"}`)
				case "PUT /api/tickets/subject/body":
					guarded.Add(1)
					var req web.TicketBodyReplacementRequest
					assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
					assert.Equal(t, new(body), req.Body)
					assert.Equal(t, ticket.BodyHash(old), req.ExpectedBodyHash)
					if tc.code == http.StatusTemporaryRedirect {
						w.Header().Set("Location", "/api/tickets/subject")
					}
					w.WriteHeader(tc.code)
					fmt.Fprint(w, tc.response)
				case "PUT /api/tickets/subject":
					legacy.Add(1)
					fmt.Fprint(w, `{"id":"subject"}`)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(srv.Close)
			out, diagnostics, err := runCLISeparated(t, nil, strings.NewReader(body), "update", "subject", "--url", srv.URL,
				"--body-file", "-", "--expected-body-hash", ticket.BodyHash(old))
			assert.EqualValues(t, 1, guarded.Load())
			assert.Zero(t, legacy.Load())
			if tc.failure != "" {
				require.Error(t, err, diagnostics)
				assert.Contains(t, diagnostics, tc.failure)
				assert.Empty(t, out)
				return
			}
			require.NoError(t, err, diagnostics)
			assert.JSONEq(t, saved, out)
		})
	}
}

func TestCLIUpdateProseRequiresVerifiedLiveBoard(t *testing.T) {
	for _, mode := range []string{"verified", "wrong board", "disabled API", "live refusal", "live non-loopback", "offline non-loopback"} {
		t.Run(mode, func(t *testing.T) {
			board := t.TempDir()
			const original = "---\nid: subject\nstatus: open\n---\n# Reviewed\n"
			path := filepath.Join(board, "subject.md")
			require.NoError(t, os.WriteFile(path, []byte(original), 0o600))
			advertised := board
			if mode == "wrong board" {
				advertised = t.TempDir()
			}
			var probes, writes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/config":
					probes.Add(1)
					_ = json.NewEncoder(w).Encode(web.ConfigInfo{TicketsDir: advertised})
				case "GET /api/tickets":
					fmt.Fprint(w, `{"tickets":[{"id":"subject"}]}`)
				case "PUT /api/tickets/subject/body":
					writes.Add(1)
					if mode == "live refusal" {
						w.WriteHeader(http.StatusConflict)
						fmt.Fprint(w, `{"error":"ticket body changed"}`)
						return
					}
					_ = json.NewEncoder(w).Encode(web.TicketBodyReplacement{ID: "subject", BodyHash: ticket.BodyHash("# New\n")})
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(srv.Close)
			webFields := fmt.Sprintf("port: %d", srv.Listener.Addr().(*net.TCPAddr).Port)
			switch mode {
			case "disabled API":
				webFields = "enabled: false"
			case "live non-loopback", "offline non-loopback":
				webFields += `, host: "192.0.2.1"`
			}
			config := proseTestConfig(t, board, webFields)
			if mode != "offline non-loopback" {
				lock, err := os.Create(filepath.Join(filepath.Dir(config), "lock"))
				require.NoError(t, err)
				t.Cleanup(func() { _ = lock.Close() })
				require.NoError(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
			}

			out, diagnostics, err := runCLISeparated(t, nil, strings.NewReader("# New\n"), "update", "subject", "--config", config,
				"--body-file", "-", "--expected-body-hash", ticket.BodyHash("# Reviewed\n"))
			data, readErr := os.ReadFile(path)
			require.NoError(t, readErr)
			if mode != "offline non-loopback" {
				assert.Equal(t, original, string(data), "a live daemon's disk file must not be changed directly")
			}
			switch mode {
			case "verified":
				require.NoError(t, err, diagnostics)
				assert.JSONEq(t, fmt.Sprintf(`{"id":"subject","body_hash":%q}`, ticket.BodyHash("# New\n")), out)
				assert.EqualValues(t, 1, probes.Load())
				assert.EqualValues(t, 1, writes.Load())
			case "wrong board":
				require.Error(t, err, diagnostics)
				assert.Contains(t, diagnostics, "does not match requested board")
				assert.EqualValues(t, 1, probes.Load())
				assert.Zero(t, writes.Load())
			case "disabled API":
				require.Error(t, err, diagnostics)
				assert.Contains(t, diagnostics, "daemon lock")
				assert.Zero(t, probes.Load())
				assert.Zero(t, writes.Load())
			case "live refusal":
				require.Error(t, err, diagnostics)
				assert.Contains(t, diagnostics, "ticket body changed")
				assert.EqualValues(t, 1, probes.Load())
				assert.EqualValues(t, 1, writes.Load())
			case "live non-loopback":
				require.Error(t, err, diagnostics)
				assert.Contains(t, diagnostics, `web.host "192.0.2.1"`)
				assert.Zero(t, probes.Load())
				assert.Zero(t, writes.Load())
			case "offline non-loopback":
				require.NoError(t, err, diagnostics)
				assert.JSONEq(t, fmt.Sprintf(`{"id":"subject","body_hash":%q}`, ticket.BodyHash("# New\n")), out)
				assert.Contains(t, string(data), "# New\n")
				assert.Zero(t, probes.Load())
				assert.Zero(t, writes.Load())
			}
		})
	}
}

func TestCLIUpdateProseRefusesInvalidExactFileOnLiveBoard(t *testing.T) {
	board := t.TempDir()
	const longerFile = "---\nid: subject-longer\nstatus: open\n---\n# Reviewed\n"
	path := filepath.Join(board, "subject-longer.md")
	require.NoError(t, os.WriteFile(path, []byte(longerFile), 0o600))
	var writes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/config":
			_ = json.NewEncoder(w).Encode(web.ConfigInfo{TicketsDir: board})
		case "GET /api/tickets/subject":
			http.NotFound(w, r)
		case "GET /api/tickets":
			fmt.Fprint(w, `{"tickets":[{"id":"subject-longer"}]}`)
		case "GET /api/ticket/subject-longer":
			fmt.Fprint(w, `{"id":"subject-longer","description":"# Reviewed\n","description_tail":""}`)
		case "PUT /api/tickets/subject-longer", "PUT /api/tickets/subject-longer/body":
			writes.Add(1)
			_ = json.NewEncoder(w).Encode(web.TicketBodyReplacement{ID: "subject-longer", BodyHash: ticket.BodyHash("# New\n")})
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	config := proseTestConfig(t, t.TempDir(), fmt.Sprintf("port: %d", srv.Listener.Addr().(*net.TCPAddr).Port))
	lock, err := os.Create(filepath.Join(filepath.Dir(config), "lock"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = lock.Close() })
	require.NoError(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))

	for _, tc := range []struct{ name, data, want string }{
		{"malformed", "---\nid: [\n---\n# Broken\n", "parsing frontmatter YAML"},
		{"wrong ID", "---\nid: other\nstatus: open\n---\n# Wrong\n", `has id "other", want "subject"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exactPath := filepath.Join(board, "subject.md")
			require.NoError(t, os.WriteFile(exactPath, []byte(tc.data), 0o600))
			for _, flags := range [][]string{
				{"--body-file", "-"},
				{"--description-file", "-"},
				{"--body-file", "-", "--expected-body-hash", ticket.BodyHash("# Reviewed\n")},
			} {
				args := append([]string{"update", "subject", "--config", config, "--tickets-dir", board}, flags...)
				out, diagnostics, err := runCLISeparated(t, nil, strings.NewReader("# New\n"), args...)
				require.Error(t, err, diagnostics)
				assert.Empty(t, out)
				assert.Contains(t, diagnostics, exactPath)
				assert.Contains(t, diagnostics, tc.want)
				assert.Zero(t, writes.Load())
			}
		})
	}
}

func TestCLIUpdateProseRejectsConflictingFlagsBeforeRequests(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	for _, tc := range []struct {
		flags []string
		want  string
	}{
		{[]string{"--expected-body-hash", ticket.BodyHash("")}, "requires --body-file"},
		{[]string{"--body-file", "-", "--expected-body-hash="}, "lowercase SHA-256"},
		{[]string{"--description-file", "-", "--body-file", "-"}, "cannot be combined with --body-file"},
		{[]string{"--body-file", "-", "--expected-body-hash", ticket.BodyHash(""), "--agent="}, "cannot be combined with frontmatter updates"},
		{[]string{"--description-file", "-"}, "must not contain a ## Notes heading"},
	} {
		out, diagnostics, err := runCLISeparated(t, nil, strings.NewReader("# Title\n## Notes\n"), append([]string{"update", "subject", "--url", srv.URL}, tc.flags...)...)
		require.Error(t, err, diagnostics)
		assert.Empty(t, out)
		assert.Contains(t, diagnostics, tc.want)
		assert.Zero(t, requests.Load())
	}
}
