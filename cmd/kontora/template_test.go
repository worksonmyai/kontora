package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type templateParityFixture struct {
	Config  json.RawMessage            `json:"config"`
	Values  map[string]json.RawMessage `json:"values"`
	Request json.RawMessage            `json:"request"`
}

func readTemplateParityFixture(t *testing.T) templateParityFixture {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "internal", "web", "testdata", "template_request_parity.json"))
	require.NoError(t, err)
	var fixture templateParityFixture
	require.NoError(t, json.Unmarshal(data, &fixture))
	return fixture
}

type templateDaemonStub struct {
	mu       *sync.Mutex
	previews []string
	creates  []string
	// createStatus overrides the create response for stale-preview tests.
	createStatus int
	noTemplates  bool
}

func (s *templateDaemonStub) server(t *testing.T, fixture templateParityFixture) *httptest.Server {
	s.mu = &sync.Mutex{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		defer s.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/config":
			_, _ = w.Write(fixture.Config)
		case s.noTemplates && strings.HasPrefix(r.URL.Path, "/api/templates/"):
			http.NotFound(w, r)
		case r.Method == http.MethodPost && r.URL.Path == "/api/templates/preview":
			s.previews = append(s.previews, string(body))
			_, _ = w.Write([]byte(`{"template":"implement-handoff","title":"Implement Chat settings","body":"  def handler():\n      return 1\n","pipeline":"handoff","status":"open","path":"/srv/astra-l","host":"daemon-host","board":"/srv/tickets","config_revision":7,"inputs":{},"pushes":true,"warnings":["handoff can push"],"blockers":[],"preview_token":"tok-1"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/templates/create":
			s.creates = append(s.creates, string(body))
			if s.createStatus != 0 {
				w.WriteHeader(s.createStatus)
				_, _ = w.Write([]byte(`{"error":"the board, configuration, inputs or target changed after the preview; preview the ticket again"}`))
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"ast-q1w2","status":"open"}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func parityInputArgs(t *testing.T, fixture templateParityFixture) []string {
	t.Helper()
	example := filepath.Join(t.TempDir(), "example.txt")
	var text string
	require.NoError(t, json.Unmarshal(fixture.Values["example"], &text))
	require.NoError(t, os.WriteFile(example, []byte(text), 0o600))
	return []string{"--path", "/srv/astra-l", "--status", "open",
		"--input", "feature=Chat settings", "--input-file", "example=" + example, "--input", "source=kon-abcd",
		"--input", "design=https://example.com/design", "--input", "dry_run=false", "--input", "priority=high"}
}

func TestTemplateCommandsUseTheDaemon(t *testing.T) {
	fixture := readTemplateParityFixture(t)
	stub := &templateDaemonStub{}
	srv := stub.server(t, fixture)

	out, err := runCLI(t, nil, "template", "list", "--url", srv.URL)
	require.NoError(t, err, out)
	assert.Contains(t, out, "implement-handoff")
	assert.Contains(t, out, "Build a feature from a design handoff.")

	out, err = runCLI(t, nil, "template", "show", "--url", srv.URL, "--json", "implement-handoff")
	require.NoError(t, err, out)
	var detail struct {
		ID             string                `json:"id"`
		WorkflowInputs []struct{ ID string } `json:"workflow_inputs"`
		TemplateInputs []struct{ ID string } `json:"template_inputs"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &detail))
	assert.Equal(t, "implement-handoff", detail.ID)
	assert.Len(t, detail.WorkflowInputs, 2)
	assert.Len(t, detail.TemplateInputs, 4)

	out, err = runCLI(t, nil, append([]string{"template", "preview", "--url", srv.URL}, append(parityInputArgs(t, fixture), "implement-handoff")...)...)
	require.NoError(t, err, out)
	assert.Contains(t, out, "Machine:  daemon-host")
	assert.Contains(t, out, "Warning:  handoff can push")
	assert.Contains(t, out, "# Implement Chat settings")
	require.Len(t, stub.previews, 1)
	assert.JSONEq(t, string(fixture.Request), stub.previews[0], "the CLI and the browser send the same request")
	assert.Empty(t, stub.creates)

	stdout, stderr, err := runCLISeparated(t, nil, nil, append([]string{"new", "--url", srv.URL, "--template", "implement-handoff", "--quiet"}, parityInputArgs(t, fixture)...)...)
	require.NoError(t, err, stderr)
	assert.Equal(t, "ast-q1w2\n", stdout)
	require.Len(t, stub.creates, 1)
	var created map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(stub.creates[0]), &created))
	assert.JSONEq(t, `"tok-1"`, string(created["preview_token"]))
	delete(created, "preview_token")
	withoutToken, _ := json.Marshal(created)
	assert.JSONEq(t, string(fixture.Request), string(withoutToken))
}

func TestTemplateCreationRefusals(t *testing.T) {
	fixture := readTemplateParityFixture(t)
	for _, tc := range []struct {
		name     string
		args     []string
		stub     templateDaemonStub
		want     string
		previews int
		creates  int
	}{
		{name: "duplicate input", args: []string{"--input", "feature=a", "--input", "feature=b"}, want: `input "feature" is given more than once`},
		{name: "unknown input", args: []string{"--input", "colour=blue"}, want: `unknown input "colour"; template implement-handoff accepts: dry_run, priority, feature`},
		{name: "bad boolean", args: []string{"--input", "dry_run=maybe"}, want: `input "dry_run" must be true or false`},
		{name: "bad choice", args: []string{"--input", "priority=urgent"}, want: `must be one of low, high`},
		{name: "title", args: []string{"--input", "feature=a", "My title"}, want: "remove a title"},
		{name: "workflow override", args: []string{"--pipeline", "other"}, want: "remove --pipeline"},
		{name: "old daemon", args: []string{"--input", "feature=a"}, stub: templateDaemonStub{noTemplates: true}, want: "does not support template preview"},
		{name: "stale preview", args: []string{"--input", "feature=a"}, stub: templateDaemonStub{createStatus: http.StatusConflict}, want: "changed after the preview", previews: 1, creates: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := tc.stub
			srv := stub.server(t, fixture)
			args := append([]string{"new", "--url", srv.URL, "--path", "/srv/astra-l", "--template", "implement-handoff"}, tc.args...)
			out, err := runCLI(t, nil, args...)
			require.Error(t, err, out)
			assert.Contains(t, out, tc.want)
			assert.Len(t, stub.previews, tc.previews)
			assert.Len(t, stub.creates, tc.creates, "no automatic retry or fallback")
		})
	}
	out, err := runCLI(t, nil, "new", "--url", "http://127.0.0.1:1", "--path", "/srv", "--input", "feature=a", "Title")
	require.Error(t, err)
	assert.Contains(t, out, "--input, --input-file and --file need --template")
}

func TestTemplateFileInputsUploadOnlyOnCreation(t *testing.T) {
	data := append([]byte("PK\x03\x04\x00\xff\r\n"), make([]byte, 4096)...)
	dir := t.TempDir()
	path := filepath.Join(dir, "chat-settings.zip")
	require.NoError(t, os.WriteFile(path, data, 0o600))
	link := filepath.Join(dir, "link.zip")
	require.NoError(t, os.Symlink(path, link))
	config := `{"templates":[{"id":"handoff","name":"Handoff","pipeline":"build","title":"Build","body":"","inputs":[{"id":"design","label":"Design","type":"file","required":true}]}],"pipeline_infos":[{"name":"build","stages":["build"],"inputs":[]}]}`
	var mu sync.Mutex
	var order []string
	var uploaded []byte
	var bodies []map[string]json.RawMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		order = append(order, r.Method+" "+r.URL.Path)
		switch r.URL.Path {
		case "/api/config":
			_, _ = w.Write([]byte(config))
		case "/api/attachments":
			assert.Equal(t, "application/octet-stream", r.Header.Get("Content-Type"))
			assert.Equal(t, "chat-settings.zip", r.URL.Query().Get("name"))
			uploaded = body
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"upload_id":"0123456789abcdef0123456789abcdef"}`))
		case "/api/templates/preview", "/api/templates/create":
			var req map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(body, &req))
			bodies = append(bodies, req)
			if r.URL.Path == "/api/templates/create" {
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id":"ast-file"}`))
				return
			}
			_, _ = w.Write([]byte(`{"title":"Build","body":"","pipeline":"build","status":"open","inputs":{},"warnings":[],"blockers":[],"preview_token":"tok"}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	// The handler runs on server goroutines; read and reset its records under the lock.
	seen := func() ([]string, []map[string]json.RawMessage, []byte) {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(order), slices.Clone(bodies), slices.Clone(uploaded)
	}
	reset := func() {
		mu.Lock()
		defer mu.Unlock()
		order, bodies = nil, nil
	}

	out, err := runCLI(t, nil, "template", "preview", "--url", srv.URL, "--path", "/srv", "--file", "design="+path, "handoff")
	require.NoError(t, err, out)
	gotOrder, gotBodies, _ := seen()
	assert.Equal(t, []string{"GET /api/config", "POST /api/templates/preview"}, gotOrder, "a preview sends no bytes")
	var preview map[string]any
	require.NoError(t, json.Unmarshal(gotBodies[0]["inputs"], &preview))
	sum := sha256.Sum256(data)
	assert.Equal(t, map[string]any{"design": map[string]any{"name": "chat-settings.zip", "size": float64(len(data)), "sha256": hex.EncodeToString(sum[:])}}, preview)

	reset()
	stdout, stderr, err := runCLISeparated(t, nil, nil, "new", "--url", srv.URL, "--path", "/srv", "--template", "handoff", "--file", "design="+path, "--quiet")
	require.NoError(t, err, stderr)
	assert.Equal(t, "ast-file\n", stdout)
	gotOrder, gotBodies, gotUploaded := seen()
	assert.Equal(t, []string{"GET /api/config", "POST /api/templates/preview", "POST /api/attachments", "POST /api/templates/create"}, gotOrder)
	assert.Equal(t, data, gotUploaded)
	assert.Contains(t, string(gotBodies[1]["inputs"]), `"upload":"0123456789abcdef0123456789abcdef"`)

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--file", "design=" + link}, "not a regular file"},
		{[]string{"--input", "design=x"}, `input "design" is a file; use --file design=PATH`},
		{[]string{"--file", "design=" + filepath.Join(dir, "missing.zip")}, "no such file"},
	} {
		reset()
		out, err := runCLI(t, nil, append([]string{"new", "--url", srv.URL, "--path", "/srv", "--template", "handoff"}, tc.args...)...)
		require.Error(t, err, out)
		assert.Contains(t, out, tc.want)
		gotOrder, _, _ := seen()
		assert.NotContains(t, gotOrder, "POST /api/attachments")
	}
}
