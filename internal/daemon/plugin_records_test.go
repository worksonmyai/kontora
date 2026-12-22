package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/plugin/receipt"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const (
	recordIssueFields  = `{name='title',type='string',required=true},{name='status',type='string'},{name='rank',type='int'}`
	recordExportFields = `{name='status',type='string'},{name='rank',type='int'}`
	recordOwnerGrants  = "records.read:issues, records.write:issues, tickets.read, state.read, state.write"
	recordReaderGrants = "records.read:tracked, tickets.read"
)

// recordHarness runs a tracker that owns "issues" and a reader that imports it
// as "tracked". Their commands forward one host call and return its result.
type recordHarness struct {
	*reloadHarness
	d    *Daemon
	stop func()
	dir  string
	n    int
}

type recordSetup struct {
	version                          int
	extraField                       string
	dataset, owner, reader, readBind string
}

func newRecordHarness(t *testing.T) *recordHarness {
	h := &recordHarness{reloadHarness: newReloadHarness(t), dir: t.TempDir()}
	h.start(t, recordSetup{})
	t.Cleanup(func() { h.stop() })
	return h
}

func (h *recordHarness) config(t *testing.T, s recordSetup) string {
	t.Helper()
	if s.version == 0 {
		s.version = 1
	}
	if s.dataset == "" {
		s.dataset = "work"
	}
	if s.owner == "" {
		s.owner = recordOwnerGrants
	}
	if s.reader == "" {
		s.reader = recordReaderGrants
	}
	const call = `commands={{id='peer',label='Peer',scope='ticket',result={{name='code',type='string'}},run=function()
  local ok, result = pcall(k.records.get, {collection='issues', id='a'})
  return {code=ok and 'ok' or result.code}
end},{id='call',label='Call',scope='board',run=function(input)
  local ok, result = pcall(k[input.module][input.method], input.request)
  if ok then return {result=result} end
  return {code=result.code, message=result.message}
end}}}`
	write := func(name, script string) string {
		// A new path per version keeps the running package's source intact.
		path := filepath.Join(h.dir, fmt.Sprintf("%s-%d-%d.lua", name, s.version, len(s.extraField)))
		require.NoError(t, os.WriteFile(path, []byte("local k = require('kontora')\nreturn k.plugin{"+script+call), 0o600))
		return path
	}
	tracker := write("tracker", fmt.Sprintf(`name='issue-tracker',api_version=2,state_version=1,required_features={'collections','commands','state_store'},
 permissions={'records.read:issues','records.write:issues','tickets.read','state.read','state.write'},
 collections={{id='issues',version=%d,fields={%s%s},exports={{version=1,fields={%s}}}}},`, s.version, recordIssueFields, s.extraField, recordExportFields))
	reader := write("reader", fmt.Sprintf(`name='reader',api_version=2,required_features={'collections','commands'},
 permissions={'records.read:tracked','tickets.read','state.read'},
 collection_reads={tracked={version=1,fields={%s}}},`, recordExportFields))
	bind := "collection_reads: {tracked: tracker/issues}, "
	if s.readBind == "none" {
		bind = ""
	}
	return h.yaml(configOpts{extra: fmt.Sprintf(`plugins_dir: %q
plugins:
  tracker: {package: %q, datasets: {issues: %s}, grants: [%s]}
  reader: {package: %q, %sgrants: [%s]}
`, h.dir, tracker, s.dataset, s.owner, reader, bind, s.reader)})
}

// start builds a new daemon over the same board and lock path.
func (h *recordHarness) start(t *testing.T, s recordSetup) {
	t.Helper()
	h.startYAML(t, h.config(t, s))
}

func (h *recordHarness) startYAML(t *testing.T, text string) {
	t.Helper()
	if h.stop != nil {
		h.stop()
	}
	h.d = h.newDaemonWithConfig(t, text)
	stop, err := h.d.startPlugins(t.Context(), h.d.config(), h.d.startupPlugins)
	require.NoError(t, err)
	h.d.startupPlugins = nil
	h.stop = stop
}

func (h *recordHarness) reload(t *testing.T, s recordSetup) error {
	t.Helper()
	h.writeConfig(t, h.config(t, s))
	return h.d.reloadConfig()
}

type recordReply struct {
	Code    string          `json:"code"`
	Message string          `json:"message"`
	Result  json.RawMessage `json:"result"`
}

func (h *recordHarness) invoke(t *testing.T, plugin, op, request string) recordReply {
	t.Helper()
	r := h.d.pluginRuntime.Load()
	var generation string
	for _, p := range r.Interactive() {
		if p.Name == plugin {
			generation = p.Generation
		}
	}
	module, method, _ := strings.Cut(op, ".")
	out, err := r.Invoke(t.Context(), "command", plugin+"/call", generation, func(context.Context, pluginwire.PluginContext) (json.RawMessage, error) {
		return json.RawMessage(fmt.Sprintf(`{"module":%q,"method":%q,"request":%s}`, module, method, request)), nil
	})
	require.NoError(t, err)
	var reply recordReply
	require.NoError(t, json.Unmarshal(out, &reply))
	return reply
}

func (h *recordHarness) fails(t *testing.T, plugin, op, request, code string) string {
	t.Helper()
	reply := h.invoke(t, plugin, op, request)
	require.Equal(t, code, reply.Code, "%s %s: %s %s", op, request, reply.Message, reply.Result)
	return reply.Message
}

func ok[T any](t *testing.T, h *recordHarness, plugin, op, request string) T {
	t.Helper()
	reply := h.invoke(t, plugin, op, request)
	require.Empty(t, reply.Code, reply.Message)
	var out T
	require.NoError(t, json.Unmarshal(reply.Result, &out))
	return out
}

// put creates the record if revision is empty and returns its new revision.
func (h *recordHarness) put(t *testing.T, id, revision, data, extra string) string {
	t.Helper()
	h.n++
	return ok[pluginwire.RecordChange](t, h, "tracker", "records.put", recordPut(id, fmt.Sprintf("put-%d", h.n), revision, data, extra)).Revision
}

func recordPut(id, request, revision, data, extra string) string {
	intent := `"create":true`
	if revision != "" {
		intent = fmt.Sprintf(`"revision":%q`, revision)
	}
	if extra != "" {
		extra = "," + extra
	}
	return fmt.Sprintf(`{"collection":"issues","id":%q,"request_id":%q,%s,"data":%s%s}`, id, request, intent, data, extra)
}

func (h *recordHarness) query(t *testing.T, plugin, options string) pluginwire.RecordPage {
	t.Helper()
	collection := "issues"
	if plugin == "reader" {
		collection = "tracked"
	}
	return ok[pluginwire.RecordPage](t, h, plugin, "records.query", fmt.Sprintf(`{"collection":%q%s}`, collection, options))
}

func recordIDs(page pluginwire.RecordPage) string {
	ids := make([]string, len(page.Records))
	for i, r := range page.Records {
		ids[i] = r.ID
	}
	return strings.Join(ids, " ")
}

func (h *recordHarness) snapshotFiles(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(h.lockPath + ".plugin-records/*/*.json")
	require.NoError(t, err)
	return files
}

func (h *recordHarness) link(id string) string {
	return fmt.Sprintf(`{"id":%q,"source":"primary","revision":%q}`, id, pluginTicketRevision(h.readTask(id+".md")))
}

const issueOne = `{"title":"One","status":"open","rank":1}`

func TestPluginRecordOwnership(t *testing.T) {
	h := newRecordHarness(t)
	const id = "acme/app#7 ../x"
	first := h.put(t, id, "", issueOne, "")

	got := ok[pluginwire.RecordInfo](t, h, "reader", "records.get", fmt.Sprintf(`{"collection":"tracked","id":%q}`, id))
	require.JSONEq(t, `{"status":"open","rank":1}`, string(got.Data), "the export omits title")
	require.Equal(t, first, got.Revision)
	h.fails(t, "reader", "records.put", strings.Replace(recordPut("b", "w", "", `{"status":"open"}`, ""), "issues", "tracked", 1), "denied")
	h.fails(t, "reader", "records.get", `{"collection":"issues","id":"a"}`, "denied")
	h.fails(t, "reader", "records.get", `{"collection":"tracker/issues","id":"a"}`, "invalid")
	require.Contains(t, h.fails(t, "reader", "records.query", `{"collection":"tracked","sort":{"key":"title"}}`, "invalid"), `"title"`)

	for name, data := range map[string]string{
		"unknown": `{"title":"x","state":1}`, "type": `{"title":"x","rank":"1"}`, "missing": `{}`,
	} {
		h.fails(t, "tracker", "records.put", recordPut(id, name, first, data, ""), "invalid")
	}
	second := h.put(t, id, first, `{"title":"Two","status":"open"}`, "")
	h.fails(t, "tracker", "records.put", recordPut(id, "stale", first, issueOne, ""), "conflict")
	del := func(request, revision string) string {
		return fmt.Sprintf(`{"collection":"issues","id":%q,"request_id":%q,"revision":%q}`, id, request, revision)
	}
	change := ok[pluginwire.RecordChange](t, h, "tracker", "records.delete", del("gone", second))
	require.Equal(t, pluginwire.RecordChange{ID: id}, change)
	h.fails(t, "tracker", "records.get", fmt.Sprintf(`{"collection":"issues","id":%q}`, id), "not_found")
	third := h.put(t, id, "", `{"title":"Two","status":"open"}`, "")
	require.NotEqual(t, second, third)
	h.fails(t, "tracker", "records.delete", del("old", second), "conflict")
	h.fails(t, "tracker", "records.put", recordPut(id, "old-put", second, issueOne, ""), "conflict")

	// Private state and ticket access do not stand in for a collection grant.
	require.NoError(t, h.reload(t, recordSetup{owner: "records.write:issues, state.read, tickets.read", reader: "tickets.read, state.read", readBind: "none"}))
	h.fails(t, "tracker", "records.get", fmt.Sprintf(`{"collection":"issues","id":%q}`, id), "denied")
	h.fails(t, "reader", "records.query", `{"collection":"tracked"}`, "denied")

	// Another dataset starts empty. The old one returns with its binding.
	require.NoError(t, h.reload(t, recordSetup{dataset: "home"}))
	require.Empty(t, h.query(t, "reader", "").Records)
	h.fails(t, "tracker", "records.put", recordPut(id, "home", third, issueOne, ""), "conflict")
	require.NoError(t, h.reload(t, recordSetup{}))
	require.Equal(t, third, h.query(t, "reader", "").Records[0].Revision)
	for _, file := range h.snapshotFiles(t) {
		require.NotContains(t, file, "acme")
	}
}

func TestPluginRecordReceipts(t *testing.T) {
	h := newRecordHarness(t)
	request := recordPut("a", "one", "", issueOne, "")
	saved := ok[pluginwire.RecordChange](t, h, "tracker", "records.put", request)
	require.Equal(t, saved, ok[pluginwire.RecordChange](t, h, "tracker", "records.put", request))
	h.fails(t, "tracker", "records.put", recordPut("a", "one", "", `{"title":"Other"}`, ""), "conflict")

	h.start(t, recordSetup{})
	require.Equal(t, saved, ok[pluginwire.RecordChange](t, h, "tracker", "records.put", request), "the outcome survives a restart")

	// Another dataset has its own receipts, and a lost grant hides them.
	require.NoError(t, h.reload(t, recordSetup{dataset: "home"}))
	require.NotEqual(t, saved, ok[pluginwire.RecordChange](t, h, "tracker", "records.put", request))
	require.NoError(t, h.reload(t, recordSetup{owner: "records.read:issues, tickets.read"}))
	reply := h.invoke(t, "tracker", "records.put", request)
	require.Equal(t, "denied", reply.Code)
	require.Empty(t, reply.Result)
	require.NoError(t, h.reload(t, recordSetup{}))

	// The daemon published the record but stopped before it saved the outcome.
	lost := recordPut("b", "lost", "", issueOne, "")
	published := ok[pluginwire.RecordChange](t, h, "tracker", "records.put", lost)
	s, err := h.d.recordStore()
	require.NoError(t, err)
	key := recordKey(h.d.pluginRuntime.Load().Interactive()[1].Collections["issues"])
	require.Equal(t, "tracker", key.Owner)
	pending, err := receipt.Store{Dir: s.ReceiptDir()}.Lookup(key.Scope()+":tracker", "lost")
	require.NoError(t, err)
	pending.Finished, pending.Result = time.Time{}, nil
	unfinished, err := json.Marshal(pending)
	require.NoError(t, err)
	files, err := filepath.Glob(filepath.Join(s.ReceiptDir(), "*.json"))
	require.NoError(t, err)
	for _, file := range files {
		data, err := os.ReadFile(file)
		require.NoError(t, err)
		if strings.Contains(string(data), `"request_id":"lost"`) {
			require.NoError(t, os.WriteFile(file, unfinished, 0o600))
		}
	}
	h.start(t, recordSetup{})
	h.fails(t, "tracker", "records.put", lost, "uncertain")
	got := ok[pluginwire.RecordInfo](t, h, "tracker", "records.get", `{"collection":"issues","id":"b"}`)
	require.Equal(t, published.Revision, got.Revision, "reading the external ID settles the request")
}

func TestPluginRecordStorageFailure(t *testing.T) {
	h := newRecordHarness(t)
	revision := h.put(t, "a", "", issueOne, "")
	s, err := h.d.recordStore()
	require.NoError(t, err)
	snapshot := h.snapshotFiles(t)[0]
	moved := s.ReceiptDir() + ".moved"
	for _, tc := range []struct {
		name           string
		damage, repair func() error
	}{
		{
			"snapshot",
			func() error { return os.Chmod(snapshot, 0o644) },
			func() error { return os.Chmod(snapshot, 0o600) },
		},
		{
			"receipts",
			func() error {
				return errors.Join(os.Rename(s.ReceiptDir(), moved), os.WriteFile(s.ReceiptDir(), nil, 0o600))
			},
			func() error { return errors.Join(os.Remove(s.ReceiptDir()), os.Rename(moved, s.ReceiptDir())) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := recordPut("a", tc.name, revision, issueOne, "")
			require.NoError(t, tc.damage())
			message := h.fails(t, "tracker", "records.put", request, "unavailable")
			require.NotContains(t, message, filepath.Dir(h.lockPath))
			require.NoError(t, tc.repair())
			saved := ok[pluginwire.RecordChange](t, h, "tracker", "records.put", request)
			require.Equal(t, saved, ok[pluginwire.RecordChange](t, h, "tracker", "records.put", request))
			revision = saved.Revision
		})
	}
	// Other failures stay final.
	stale := recordPut("a", "stale", "older", issueOne, "")
	h.fails(t, "tracker", "records.put", stale, "conflict")
	receipts, err := filepath.Glob(filepath.Join(s.ReceiptDir(), "*.json"))
	require.NoError(t, err)
	require.Len(t, receipts, 4)
}

func TestPluginRecordTickets(t *testing.T) {
	h := newRecordHarness(t)
	seed := func(id, created string) {
		text := h.taskMD(id, "open", "one-stage")
		if created != "" {
			text = strings.Replace(text, "created: 2026-01-01T00:00:00Z\n", created, 1)
		}
		seedPluginEventTicket(h.testHarness, h.d, id, text)
	}
	seed("tst-one", "")
	seed("tst-two", "")
	seed("tst-undated", "\n")
	before := h.readTask("tst-one.md")
	revision := h.put(t, "a", "", issueOne, `"link":[`+h.link("tst-one")+`,`+h.link("tst-two")+`]`)
	h.put(t, "b", "", issueOne, "")
	require.Equal(t, before, h.readTask("tst-one.md"), "links stay out of the ticket file")
	for _, id := range []string{"tst-one", "tst-two"} {
		for _, plugin := range []string{"tracker", "reader"} {
			page := h.query(t, plugin, fmt.Sprintf(`,"ticket":%q`, id))
			require.Equal(t, "a", recordIDs(page))
			require.Equal(t, 1, page.Total)
			require.Len(t, page.Records[0].Tickets, 2)
			require.True(t, page.Records[0].Tickets[0].Resolved)
		}
	}
	generation := ticketGeneration(before)
	update := func(request, extra string) string { return recordPut("a", request, revision, issueOne, extra) }
	h.d.transferBlocked = map[string]bool{"tst-two": true}
	for _, tc := range []struct{ name, extra, code string }{
		{"stale", `"link":[{"id":"tst-one","source":"primary","revision":"old"}]`, "conflict"},
		{"secondary", `"link":[{"id":"tst-one","source":"team","revision":"r"}]`, "denied"},
		{"undated", `"link":[` + h.link("tst-undated") + `]`, "invalid"},
		{"transfer", `"link":[` + h.link("tst-two") + `]`, "conflict"},
		{"missing", `"link":[{"id":"tst-none","source":"primary","revision":"r"}]`, "not_found"},
		{"partial", `"link":[` + h.link("tst-one") + `,{"id":"tst-two","source":"primary","revision":"old"}]`, "conflict"},
		{"not linked", `"unlink":[{"id":"tst-one","generation":"other"}]`, "invalid"},
	} {
		h.fails(t, "tracker", "records.put", update(tc.name, tc.extra), tc.code)
	}
	resolved := func() string {
		var out []string
		for _, ref := range ok[pluginwire.RecordInfo](t, h, "reader", "records.get", `{"collection":"tracked","id":"a"}`).Tickets {
			out = append(out, fmt.Sprintf("%s=%t", ref.ID, ref.Resolved))
		}
		return strings.Join(out, " ")
	}
	require.Equal(t, "tst-one=true tst-two=false", resolved())
	h.d.transferBlocked = nil
	require.Equal(t, "tst-one=true tst-two=true", resolved())

	// Archive and restore keep the ticket's creation time.
	archived := strings.Replace(h.taskMD("tst-one", "archived", "one-stage"), "status: archived", "status: archived\narchived_from: open", 1)
	seedPluginEventTicket(h.testHarness, h.d, "tst-one", archived)
	require.Equal(t, "a", recordIDs(h.query(t, "reader", `,"ticket":"tst-one"`)))
	seed("tst-one", "")
	require.Equal(t, "a", recordIDs(h.query(t, "reader", `,"ticket":"tst-one"`)))

	// A new ticket with the same ID inherits nothing.
	seed("tst-one", "created: 2026-02-02T00:00:00Z\n")
	require.Equal(t, "tst-one=false tst-two=true", resolved())
	require.Empty(t, h.query(t, "reader", `,"ticket":"tst-one"`).Records)
	revision = ok[pluginwire.RecordChange](t, h, "tracker", "records.put", update("remove", fmt.Sprintf(`"unlink":[{"id":"tst-one","generation":%q}]`, generation))).Revision
	require.Equal(t, "tst-two=true", resolved())
	require.Equal(t, "a", recordIDs(h.query(t, "reader", `,"ticket":"tst-two"`)))

	require.NoError(t, h.reload(t, recordSetup{owner: "records.read:issues, records.write:issues", reader: "records.read:tracked"}))
	require.Empty(t, resolved())
	h.fails(t, "reader", "records.query", `{"collection":"tracked","ticket":"tst-two"}`, "denied")
	h.fails(t, "tracker", "records.put", update("no-tickets", `"link":[`+h.link("tst-two")+`]`), "denied")
	h.put(t, "a", revision, `{"title":"Changed"}`, "")
	require.NoError(t, h.reload(t, recordSetup{}))
	require.Equal(t, "tst-two=true", resolved(), "an update without ticket access keeps the references")
}

func TestPluginRecordPaging(t *testing.T) {
	h := newRecordHarness(t)
	for id, rank := range map[string]string{"d": "10", "b": "9", "c": "9", "a": "null"} {
		data := fmt.Sprintf(`{"title":"x","status":"open","rank":%s}`, rank)
		h.put(t, id, "", strings.Replace(data, `,"rank":null`, "", 1), "")
	}
	h.put(t, "closed", "", `{"title":"x","status":"closed","rank":1}`, "")
	const query = `,"filters":[{"key":"status","equals":"open"}],"sort":{"key":"rank"},"limit":%d`
	first := h.query(t, "reader", fmt.Sprintf(query, 3))
	require.Equal(t, "b c d", recordIDs(first))
	require.Equal(t, 4, first.Total)
	next := fmt.Sprintf(query+`,"cursor":%q`, 3, first.Cursor)
	last := h.query(t, "reader", next)
	require.Equal(t, "a", recordIDs(last))
	require.Empty(t, last.Cursor)

	h.fails(t, "reader", "records.query", fmt.Sprintf(`{"collection":"tracked","cursor":%q}`, first.Cursor), "invalid")
	h.fails(t, "tracker", "records.query", `{"collection":"issues"`+next+`}`, "invalid")
	h.fails(t, "reader", "records.query", `{"collection":"tracked","cursor":"AAAA"}`, "invalid")
	h.put(t, "e", "", issueOne, "")
	h.fails(t, "reader", "records.query", `{"collection":"tracked"`+next+`}`, "conflict")

	// Large rows end a page early, and the cursor continues from there.
	large := `{"title":"` + strings.Repeat("x", 30<<10) + `","status":"large"}`
	for i := range 40 {
		h.put(t, fmt.Sprintf("large-%02d", i), "", large, "")
	}
	const wide = `,"filters":[{"key":"status","equals":"large"}],"limit":100`
	seen, cursor := 0, ""
	for pages := 1; ; pages++ {
		page := h.query(t, "tracker", wide+cursor)
		require.NotEmpty(t, page.Records)
		require.Equal(t, 40, page.Total)
		seen += len(page.Records)
		if page.Cursor == "" {
			require.Greater(t, pages, 1)
			break
		}
		cursor = fmt.Sprintf(`,"cursor":%q`, page.Cursor)
	}
	require.Equal(t, 40, seen)
}

func TestPluginRecordReload(t *testing.T) {
	h := newRecordHarness(t)
	h.put(t, "a", "", issueOne, "")
	const url = `,{name='url',type='string'}`
	before := h.d.config()
	for _, tc := range []struct {
		name, want string
		setup      recordSetup
	}{
		{"required field", "stored contract version 1 is incompatible with declared version 2", recordSetup{version: 2, extraField: `,{name='url',type='string',required=true}`}},
		{"no new version", "stored contract version 1 is incompatible with declared version 1", recordSetup{extraField: url}},
	} {
		err := h.reload(t, tc.setup)
		require.ErrorContains(t, err, tc.want, tc.name)
		require.ErrorContains(t, err, "collection tracker/issues", tc.name)
		require.Same(t, before, h.d.config())
		require.Equal(t, "a", recordIDs(h.query(t, "reader", "")), "the previous package keeps running")
	}
	upgraded := recordSetup{version: 2, extraField: url}
	require.NoError(t, h.reload(t, upgraded))
	h.put(t, "b", "", `{"title":"Two","url":"u"}`, "")
	require.Equal(t, "a b", recordIDs(h.query(t, "reader", "")))
	require.ErrorContains(t, h.reload(t, recordSetup{}), "stored contract version 2 is incompatible with declared version 1")

	files := h.snapshotFiles(t)
	require.Len(t, files, 1)
	good, err := os.ReadFile(files[0])
	require.NoError(t, err)
	bad := []byte(`{"format":1,"board":"private-value"`)
	require.NoError(t, os.WriteFile(files[0], bad, 0o600))
	require.ErrorContains(t, h.reload(t, recordSetup{version: 2, extraField: url, reader: "records.read:tracked"}), "snapshot is corrupt")
	h.start(t, upgraded)
	require.Contains(t, h.logBuf.String(), "plugin records unavailable")
	for _, call := range [][3]string{
		{"tracker", "records.put", recordPut("c", "corrupt", "", issueOne, "")},
		{"reader", "records.query", `{"collection":"tracked"}`},
	} {
		message := h.fails(t, call[0], call[1], call[2], "unavailable")
		require.Equal(t, "collection tracker/issues: snapshot is corrupt", message)
	}
	data, err := os.ReadFile(files[0])
	require.NoError(t, err)
	require.Equal(t, bad, data)
	require.NoError(t, os.WriteFile(files[0], good, 0o600))
	require.Equal(t, "a b", recordIDs(h.query(t, "reader", "")), "a restored file works without a restart")
}

func TestPluginRecordPeerCommand(t *testing.T) {
	h := newRecordHarness(t)
	h.put(t, "a", "", issueOne, "")
	seedPluginEventTicket(h.testHarness, h.d, "tst-one", h.taskMD("tst-one", "open", "one-stage"))
	catalog, err := h.d.PluginCatalog(t.Context(), "tst-one")
	require.NoError(t, err)
	req := pluginwire.CommandRequest{
		Command: "tracker/peer", Board: catalog.Board, Source: "primary", Ticket: "tst-one",
		Revision: catalog.Revision, TargetRevision: catalog.TargetRevision, RequestID: "local",
	}
	local, err := h.d.RunPlugin(t.Context(), req)
	require.NoError(t, err)
	require.JSONEq(t, `{"code":"ok"}`, string(local.Result))
	req.RequestID = "peer"
	response := runPeerPluginCommand(t, startPluginCommandPeer(t, h.d), "first", req)
	require.JSONEq(t, `{"code":"denied"}`, string(response.Result))
}

// capturedRecordHost keeps an approved call to replay it after a reload. It
// ignores cancellation, as a callback can before it notices its retirement.
type capturedRecordHost struct {
	*pluginHost
	ctx   context.Context
	input json.RawMessage
}

func (h *capturedRecordHost) Resource(ctx context.Context, _ string, input json.RawMessage) (json.RawMessage, error) {
	h.ctx, h.input = context.WithoutCancel(ctx), input
	return json.RawMessage(`{"id":"captured"}`), nil
}

// newCapturedRecordHarness lets a test repeat a tracker call outside its callback.
func newCapturedRecordHarness(t *testing.T) (*recordHarness, *capturedRecordHost) {
	t.Helper()
	h := &recordHarness{reloadHarness: newReloadHarness(t), dir: t.TempDir()}
	h.d = h.newDaemonWithConfig(t, h.config(t, recordSetup{}))
	runtime := h.d.startupPlugins["tracker"].Runtime
	stop, err := h.d.startPlugins(t.Context(), h.d.config(), h.d.startupPlugins)
	require.NoError(t, err)
	h.d.startupPlugins, h.stop = nil, stop
	t.Cleanup(stop)
	h.put(t, "seed", "", issueOne, "")
	host := &capturedRecordHost{pluginHost: &pluginHost{d: h.d, name: "tracker"}}
	runtime.SetHost(host)
	return h, host
}

func (h *recordHarness) waitForTemporarySnapshot(t *testing.T) {
	t.Helper()
	require.Eventually(t, func() bool {
		temporary, _ := filepath.Glob(h.lockPath + ".plugin-records/*/.records-*")
		return len(temporary) == 1
	}, 20*time.Second, time.Millisecond)
}

func TestPluginRecordCancelled(t *testing.T) {
	h, host := newCapturedRecordHarness(t)
	s, err := h.d.recordStore()
	require.NoError(t, err)
	for _, tc := range []struct {
		name, retry string
		removable   bool
	}{
		{"receipt removed", "", true},
		{"receipt not removed", "uncertain", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h.invoke(t, "tracker", "records.put", recordPut(tc.name, tc.name, "", issueOne, ""))
			ctx, cancel := context.WithCancel(host.ctx)
			defer cancel()
			wrote := make(chan error, 1)
			h.d.pluginRecords.publication.Lock()
			go func() {
				_, err := host.pluginHost.Resource(ctx, "records.put", host.input)
				wrote <- err
			}()
			h.waitForTemporarySnapshot(t)
			if !tc.removable {
				require.NoError(t, os.Rename(s.ReceiptDir(), s.ReceiptDir()+".moved"))
			}
			cancel()
			h.d.pluginRecords.publication.Unlock()
			requirePluginWriteError(t, <-wrote, "cancelled")
			if !tc.removable {
				require.NoError(t, os.Rename(s.ReceiptDir()+".moved", s.ReceiptDir()))
			}
			_, err := host.pluginHost.Resource(host.ctx, "records.put", host.input)
			if tc.retry == "" {
				require.NoError(t, err)
			} else {
				requirePluginWriteError(t, err, tc.retry)
			}
		})
	}
	require.Equal(t, "receipt removed seed", recordIDs(h.query(t, "reader", "")))
}

func TestPluginRecordRevocation(t *testing.T) {
	h, host := newCapturedRecordHarness(t)
	h.invoke(t, "tracker", "records.put", recordPut("saved", "saved", "", issueOne, ""))
	saved, savedInput := host.ctx, host.input
	_, err := host.pluginHost.Resource(saved, "records.put", savedInput)
	require.NoError(t, err)
	h.invoke(t, "tracker", "records.put", recordPut("late", "late", "", issueOne, ""))
	late, lateInput := host.ctx, host.input

	// Queue a reload that revokes the grant, then let the write reach its
	// publication check behind that reload.
	h.d.pluginRecords.publication.RLock()
	h.writeConfig(t, h.config(t, recordSetup{owner: "records.read:issues, tickets.read"}))
	reloaded, wrote := make(chan error, 1), make(chan error, 1)
	go func() { reloaded <- h.d.reloadConfig() }()
	require.Eventually(t, func() bool {
		if h.d.pluginRecords.publication.TryRLock() {
			h.d.pluginRecords.publication.RUnlock()
			return false
		}
		return true
	}, 20*time.Second, time.Millisecond)
	go func() {
		_, err := host.pluginHost.Resource(late, "records.put", lateInput)
		wrote <- err
	}()
	h.waitForTemporarySnapshot(t)
	h.d.pluginRecords.publication.RUnlock()
	require.NoError(t, <-reloaded)
	requirePluginWriteError(t, <-wrote, "denied")
	result, err := host.pluginHost.Resource(saved, "records.put", savedInput)
	requirePluginWriteError(t, err, "denied")
	require.Nil(t, result)
	require.Equal(t, "saved seed", recordIDs(h.query(t, "reader", "")))
}

func TestPluginRecordExamples(t *testing.T) {
	h := &recordHarness{reloadHarness: newReloadHarness(t)}
	example := func(name string) string {
		path, err := filepath.Abs("../../docs/examples/plugins/" + name)
		require.NoError(t, err)
		return path
	}
	config := func(trackerGrants, reader string) string {
		tracker := ""
		if trackerGrants != "" {
			tracker = fmt.Sprintf("  tracker: {package: %q, datasets: {issues: acme}, grants: [%s]}\n", example("tracker"), trackerGrants)
		}
		return h.yaml(configOpts{extra: "plugins:\n" + tracker + fmt.Sprintf("  reader: {package: %q%s}\n", example("triage-reader"), reader)})
	}
	const (
		full    = "'records.read:issues', 'records.write:issues', tickets.read"
		reading = ", collection_reads: {issues: tracker/issues}, grants: ['records.read:issues', tickets.read]"
	)
	seed := func() {
		for _, id := range []string{"tst-one", "tst-two"} {
			seedPluginEventTicket(h.testHarness, h.d, id, h.taskMD(id, "open", "one-stage"))
		}
	}
	run := func(id, request, args string) (string, error) {
		t.Helper()
		r := h.d.pluginRuntime.Load()
		name, _, _ := strings.Cut(id, "/")
		var generation string
		for _, p := range r.Interactive() {
			if p.Name == name {
				generation = p.Generation
			}
		}
		out, err := r.Invoke(t.Context(), "command", id, generation, func(context.Context, pluginwire.PluginContext) (json.RawMessage, error) {
			return json.RawMessage(fmt.Sprintf(`{"request_id":%q,"args":%s}`, request, args)), nil
		})
		return string(out), err
	}
	next := func(args, want string) {
		t.Helper()
		out, err := run("reader/next", "", args)
		require.NoError(t, err)
		require.JSONEq(t, want, out)
	}
	h.startYAML(t, config(full, reading))
	t.Cleanup(func() { h.stop() })
	seed()
	const issue = `{"id":"acme/app#7","title":"Login fails","status":"open","rank":10,"ticket":"tst-one","related":"tst-two"}`
	out, err := run("tracker/publish", "first", issue)
	require.NoError(t, err)
	require.JSONEq(t, `{"id":"acme/app#7","created":true}`, out)
	_, err = run("tracker/publish", "second", `{"id":"acme/app#8","title":"Slow page","status":"open","rank":9}`)
	require.NoError(t, err)
	const only, both = `{"total":1,"id":"acme/app#7","title":"Login fails"}`, `{"total":2,"id":"acme/app#8","title":"Slow page"}`

	h.startYAML(t, config(full, reading))
	seed()
	next(`{"ticket":"tst-one"}`, only)
	next(`{"ticket":"tst-two"}`, only)
	next(`{}`, both)

	// The caller never saw the first response. A new request reads the issue
	// and updates it instead of creating another.
	out, err = run("tracker/publish", "retry", issue)
	require.NoError(t, err)
	require.JSONEq(t, `{"id":"acme/app#7","created":false}`, out)
	next(`{}`, both)

	reload := func(text string) error {
		h.writeConfig(t, text)
		return h.d.reloadConfig()
	}
	require.NoError(t, reload(config("'records.read:issues', tickets.read", reading)))
	_, err = run("tracker/publish", "revoked", issue)
	require.ErrorContains(t, err, "denied")
	next(`{}`, both)

	require.ErrorContains(t, reload(config("", reading)), `plugin "tracker" is not configured`)
	next(`{}`, both)
	require.NoError(t, reload(config("", ", grants: [tickets.read]")))
	_, err = run("reader/next", "", `{}`)
	require.ErrorContains(t, err, "denied")
	require.NoError(t, reload(config(full, reading)))
	next(`{"ticket":"tst-two"}`, only)
	next(`{}`, both)
}
