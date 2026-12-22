package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/plugin/catalog"
	"github.com/worksonmyai/kontora/internal/plugin/receipt"
	"github.com/worksonmyai/kontora/internal/plugin/records"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket/store"
	"github.com/worksonmyai/kontora/internal/web"
)

// maxRecordPageBytes limits the encoded rows of one page. A page always holds
// at least one record, whose data and references have their own limits.
const maxRecordPageBytes = 1 << 20

type pluginRecordStore struct {
	// publication orders record commits with runtime replacement without
	// holding d.mu during file I/O. Commits share it. Take it before d.mu.
	publication sync.RWMutex

	mu    sync.Mutex
	store *records.Store
}

// recordStore keeps data next to the daemon lock, so daemons that share a
// board never share a writer. It is keyed by the board's resolved identity.
func (d *Daemon) recordStore() (*records.Store, error) {
	d.pluginRecords.mu.Lock()
	defer d.pluginRecords.mu.Unlock()
	if d.pluginRecords.store != nil {
		return d.pluginRecords.store, nil
	}
	var board string
	if frozen := d.storeIdentity.Load(); frozen != nil {
		board = *frozen
	}
	if board == "" {
		var err error
		if board, err = config.DirectoryIdentity(d.config().TicketsDir); err != nil {
			return nil, fmt.Errorf("resolve the board for plugin records: %w", err)
		}
	}
	s, err := records.Open(expandTilde(d.lockPath)+".plugin-records", board)
	if err != nil {
		return nil, err
	}
	d.pluginRecords.store = s
	return s, nil
}

func recordKey(b pluginwire.CollectionBinding) records.Key {
	return records.Key{Owner: b.Owner, Package: b.Package, Dataset: b.Dataset, Collection: b.Collection}
}

// checkRecordSnapshots reports every owned collection whose stored data the
// candidate cannot use. It never changes a snapshot.
func (d *Daemon) checkRecordSnapshots(specs map[string]registry.Spec) error {
	var failures error
	for _, name := range slices.Sorted(maps.Keys(specs)) {
		spec := specs[name]
		for _, local := range slices.Sorted(maps.Keys(spec.Collections)) {
			b := spec.Collections[local]
			if b.Imported {
				continue
			}
			s, err := d.recordStore()
			if err == nil {
				_, err = s.Load(recordKey(b), b.Stored)
			}
			if err != nil {
				failures = errors.Join(failures, &catalog.ScriptError{Name: name, Path: spec.Path, Err: recordCause(err)})
			}
		}
	}
	return failures
}

// recordCause adds the detail that a plugin must not see, for operators only.
func recordCause(err error) error {
	if damaged, ok := errors.AsType[*records.SnapshotError](err); ok && damaged.Err != nil {
		return fmt.Errorf("%w: %w", err, damaged.Err)
	}
	return err
}

type recordAccess struct {
	pluginwire.CollectionBinding
	tickets bool // The caller can see ticket references.
}

func recordDenied(message string) error {
	return &pluginwire.ResourceError{Code: "denied", Message: message}
}

// recordAccessLocked uses only the active generation's grants and bindings.
// Callers hold d.mu and check again at the point of publication or reply.
func (h *pluginHost) recordAccessLocked(ctx context.Context, grant, collection string, tickets bool) (recordAccess, error) {
	d := h.d
	if web.PluginPeer(ctx).Client != "" {
		return recordAccess{}, recordDenied("records are not available to peer commands")
	}
	if err := d.checkActiveFieldCaller(ctx); err != nil {
		return recordAccess{}, err
	}
	for _, p := range d.pluginRuntime.Load().Interactive() {
		if p.Name != h.name || ctx.Value(resourceInstanceKey{}) != h.name {
			continue
		}
		b, bound := p.Collections[collection]
		access := recordAccess{CollectionBinding: b, tickets: slices.Contains(p.Grants, "tickets.read")}
		if !bound || !slices.Contains(p.Grants, grant+":"+collection) ||
			grant == "records.write" && b.Imported || tickets && !access.tickets {
			break
		}
		return access, nil
	}
	return recordAccess{}, recordDenied("collection or ticket permission denied")
}

func (h *pluginHost) authorizeRecords(ctx context.Context, grant, collection string, tickets bool) (recordAccess, error) {
	if err := lockWithContext(ctx, &h.d.mu); err != nil {
		return recordAccess{}, err
	}
	defer h.d.mu.Unlock()
	return h.recordAccessLocked(ctx, grant, collection, tickets)
}

func (h *pluginHost) recordResource(ctx context.Context, def pluginwire.ResourceDefinition, input json.RawMessage) (json.RawMessage, error) {
	if err := def.ValidateRequest(input); err != nil {
		return nil, resourceFailure(err)
	}
	var result any
	var err error
	switch def.Name {
	case "records.get":
		result, err = h.getRecord(ctx, def, input)
	case "records.query":
		result, err = h.queryRecords(ctx, def, input)
	default:
		return h.changeRecord(ctx, def, input)
	}
	if err != nil {
		return nil, h.recordFailure(err)
	}
	return json.Marshal(result)
}

func (h *pluginHost) recordFailure(err error) *pluginwire.ResourceError {
	if failure, ok := errors.AsType[*pluginwire.ResourceError](err); ok {
		return failure
	}
	unavailable := &pluginwire.ResourceError{Code: "unavailable", Message: "record storage is unavailable", RetryAfter: time.Second}
	switch {
	case errors.Is(err, records.ErrPublished):
		return &pluginwire.ResourceError{Code: "uncertain", Message: "record changed, but the write may not survive a crash; read it before retrying"}
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		// The store stops honoring cancellation once it publishes.
		return &pluginwire.ResourceError{Code: "cancelled", Message: err.Error()}
	}
	h.d.log.Error("plugin records unavailable", "plugin", h.name, "err", recordCause(err))
	if damaged, ok := errors.AsType[*records.SnapshotError](err); ok {
		unavailable.Message, unavailable.RetryAfter = damaged.Error(), 0
	}
	return unavailable
}

func (h *pluginHost) changeRecord(ctx context.Context, def pluginwire.ResourceDefinition, input json.RawMessage) (json.RawMessage, error) {
	put := def.Name == "records.put"
	var req pluginwire.PutRecordRequest
	var err error
	if put {
		err = jsonv2.Unmarshal(input, &req)
	} else {
		var del pluginwire.DeleteRecordRequest
		err = jsonv2.Unmarshal(input, &del)
		req = pluginwire.PutRecordRequest{Collection: del.Collection, ID: del.ID, RequestID: del.RequestID, Revision: del.Revision}
	}
	if err != nil {
		return nil, resourceFailure(err)
	}
	tickets := len(req.Link)+len(req.Unlink) != 0
	authorize := func() (recordAccess, error) { return h.authorizeRecords(ctx, def.Grant, req.Collection, tickets) }
	access, err := authorize()
	if err != nil {
		return nil, h.recordFailure(err)
	}
	s, err := h.d.recordStore()
	if err == nil {
		err = s.Prepare()
	}
	if err != nil {
		return nil, h.recordFailure(err)
	}
	key := recordKey(access.CollectionBinding)
	opts := receiptOptions{
		replay:  func() error { _, err := authorize(); return err },
		failure: h.recordFailure,
		repeatable: func(failure *pluginwire.ResourceError) bool {
			return failure.Code == "unavailable" || failure.Code == "cancelled"
		},
	}
	return withPluginReceipt(receipt.Store{Dir: s.ReceiptDir()}, key.Scope()+":"+h.name, req.RequestID, def.Name, input, opts, func() (json.RawMessage, error) {
		change, err := h.writeRecord(ctx, s, access, req, put)
		if err != nil {
			return nil, err
		}
		return json.Marshal(change)
	})
}

func (h *pluginHost) writeRecord(ctx context.Context, s *records.Store, access recordAccess, req pluginwire.PutRecordRequest, put bool) (pluginwire.RecordChange, error) {
	d := h.d
	out := pluginwire.RecordChange{ID: req.ID}
	tickets := len(req.Link)+len(req.Unlink) != 0
	inspect := func() ([]records.TicketRef, error) {
		current, err := h.recordAccessLocked(ctx, "records.write", req.Collection, tickets)
		if err != nil {
			return nil, err
		}
		if !reflect.DeepEqual(current.CollectionBinding, access.CollectionBinding) {
			return nil, recordDenied("collection binding changed")
		}
		return d.inspectRecordLinksLocked(req.Link)
	}
	if err := lockWithContext(ctx, &d.mu); err != nil {
		return out, err
	}
	link, err := inspect()
	d.mu.Unlock()
	if err != nil {
		return out, err
	}
	// Access and tickets can change while the store prepares the new file.
	publish := func(commit func() error) error {
		d.pluginRecords.publication.RLock()
		defer d.pluginRecords.publication.RUnlock()
		if err := lockWithContext(ctx, &d.mu); err != nil {
			return err
		}
		now, err := inspect()
		d.mu.Unlock()
		if err != nil {
			return err
		}
		if !slices.Equal(now, link) {
			return recordTicketConflict(req.Link[0].ID)
		}
		return commit()
	}
	key := recordKey(access.CollectionBinding)
	if !put {
		return out, s.Delete(ctx, key, access.Stored, req.ID, req.Revision, publish)
	}
	unlink := make([]records.TicketRef, len(req.Unlink))
	for i, u := range req.Unlink {
		unlink[i] = records.TicketRef{ID: u.ID, Generation: u.Generation}
	}
	r, err := s.Put(ctx, key, access.Stored, records.Put{
		ID: req.ID, Create: req.Create, Revision: req.Revision, Data: req.Data, Link: link, Unlink: unlink,
	}, publish)
	if err != nil {
		return out, err
	}
	out.Revision = r.Revision
	return out, nil
}

func recordTicketConflict(id string) error {
	return &pluginwire.ResourceError{Code: "conflict", Message: "ticket " + id + " changed or is in transfer; inspect it again"}
}

// inspectRecordLinksLocked reads the files, because the board can lag behind
// an edit by another process. Callers hold d.mu.
func (d *Daemon) inspectRecordLinksLocked(links []pluginwire.RecordLink) ([]records.TicketRef, error) {
	disk := store.NewDiskRepo(expandTilde(d.config().TicketsDir))
	refs := make([]records.TicketRef, len(links))
	for i, l := range links {
		if err := d.checkTransferAdmissionLocked(l.ID); err != nil {
			return nil, recordTicketConflict(l.ID)
		}
		st, err := disk.GetRegular(l.ID)
		if errors.Is(err, os.ErrNotExist) {
			return nil, &pluginwire.ResourceError{Code: "not_found", Message: "ticket " + l.ID + " is not on this board"}
		}
		if err != nil || pluginTicketRevision(st.Ticket) != l.Revision {
			return nil, recordTicketConflict(l.ID)
		}
		refs[i] = records.TicketRef{ID: l.ID, Generation: ticketGeneration(st.Ticket)}
		if refs[i].Generation == "" {
			return nil, &pluginwire.ResourceError{Code: "invalid", Message: "ticket " + l.ID + " has no creation time, so a record cannot reference it"}
		}
	}
	return refs, nil
}

// recordTicketLocked returns the ticket that currently holds id. A ticket in
// transfer or without a creation time resolves no reference. Callers hold d.mu.
func (d *Daemon) recordTicketLocked(id string) (records.TicketRef, bool) {
	ts := d.tickets[id]
	if ts == nil || d.transferBlocked[id] {
		return records.TicketRef{}, false
	}
	ref := records.TicketRef{ID: id, Generation: ticketGeneration(ts.ticket)}
	return ref, ref.Generation != ""
}

func (h *pluginHost) getRecord(ctx context.Context, def pluginwire.ResourceDefinition, input json.RawMessage) (any, error) {
	var req pluginwire.GetRecordRequest
	if err := jsonv2.Unmarshal(input, &req); err != nil {
		return nil, invalidPluginRead(err.Error())
	}
	access, snapshot, err := h.loadRecords(ctx, def.Grant, req.Collection, false)
	if err != nil {
		return nil, err
	}
	r, ok := snapshot.Get(req.ID)
	if !ok {
		return nil, &pluginwire.ResourceError{Code: "not_found", Message: "record not found"}
	}
	rows, err := h.recordInfos(ctx, def.Grant, req.Collection, access, []*records.Record{r})
	if err != nil {
		return nil, err
	}
	return rows[0], nil
}

func (h *pluginHost) loadRecords(ctx context.Context, grant, collection string, tickets bool) (recordAccess, *records.Snapshot, error) {
	access, err := h.authorizeRecords(ctx, grant, collection, tickets)
	if err != nil {
		return access, nil, err
	}
	s, err := h.d.recordStore()
	if err != nil {
		return access, nil, err
	}
	snapshot, err := s.Load(recordKey(access.CollectionBinding), access.Stored)
	return access, snapshot, err
}

// recordInfos applies the caller's contract and ticket access to every row.
// It checks access again, because a reload can revoke it during the read.
func (h *pluginHost) recordInfos(ctx context.Context, grant, collection string, access recordAccess, rows []*records.Record) ([]pluginwire.RecordInfo, error) {
	out := make([]pluginwire.RecordInfo, len(rows))
	for i, r := range rows {
		data, err := r.Project(access.Read)
		if err != nil {
			return nil, err
		}
		out[i] = pluginwire.RecordInfo{ID: r.ID, Revision: r.Revision, CreatedAt: r.Created, UpdatedAt: r.Updated, Data: data}
	}
	if err := lockWithContext(ctx, &h.d.mu); err != nil {
		return nil, err
	}
	defer h.d.mu.Unlock()
	current, err := h.recordAccessLocked(ctx, grant, collection, access.tickets)
	if err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(current.CollectionBinding, access.CollectionBinding) {
		return nil, recordDenied("collection binding changed")
	}
	if !access.tickets {
		return out, nil
	}
	for i, r := range rows {
		for _, ref := range r.Tickets {
			held, ok := h.d.recordTicketLocked(ref.ID)
			out[i].Tickets = append(out[i].Tickets, pluginwire.RecordTicket{ID: ref.ID, Generation: ref.Generation, Resolved: ok && held == ref})
		}
	}
	return out, nil
}

func (h *pluginHost) queryRecords(ctx context.Context, def pluginwire.ResourceDefinition, input json.RawMessage) (any, error) {
	var req pluginwire.QueryRecordsRequest
	if err := jsonv2.Unmarshal(input, &req); err != nil {
		return nil, invalidPluginRead(err.Error())
	}
	if req.Limit == 0 {
		req.Limit = pluginwire.DefaultRecordPage
	}
	access, snapshot, err := h.loadRecords(ctx, def.Grant, req.Collection, req.Ticket != "")
	if err != nil {
		return nil, err
	}
	var ref *records.TicketRef
	if req.Ticket != "" {
		if err := lockWithContext(ctx, &h.d.mu); err != nil {
			return nil, err
		}
		current, ok := h.d.recordTicketLocked(req.Ticket)
		h.d.mu.Unlock()
		if !ok {
			return nil, &pluginwire.ResourceError{Code: "not_found", Message: "ticket is not on this board or has no creation time"}
		}
		ref = &current
	}
	matches, err := snapshot.Select(access.Read, req, ref)
	if err != nil {
		return nil, invalidPluginRead(err.Error())
	}
	cursor := h.recordCursor(access, snapshot.Revision, req, ref)
	offset, err := cursor.parse(req.Cursor, len(matches))
	if err != nil {
		return nil, err
	}
	rows, err := h.recordInfos(ctx, def.Grant, req.Collection, access, matches[offset:min(offset+req.Limit, len(matches))])
	if err != nil {
		return nil, err
	}
	page := pluginwire.RecordPage{Records: rows, Total: len(matches), Revision: snapshot.Revision}
	size := 0
	for i, row := range rows {
		data, err := json.Marshal(row)
		if err != nil {
			return nil, err
		}
		if size += len(data); size > maxRecordPageBytes && i > 0 {
			page.Records = rows[:i]
			break
		}
	}
	if next := offset + len(page.Records); next < len(matches) {
		page.Cursor = cursor.at(next)
	}
	return page, nil
}

// recordCursor holds digests, so a caller learns nothing from its contents.
// The offset is only used after the query and collection revision match.
type recordCursor struct {
	Query    string `json:"q"`
	Revision string `json:"r"`
	Offset   int    `json:"o"`
}

func (h *pluginHost) recordCursor(access recordAccess, revision string, req pluginwire.QueryRecordsRequest, ref *records.TicketRef) recordCursor {
	digest := func(v ...any) string {
		data, _ := json.Marshal(v)
		return fmt.Sprintf("%x", sha256.Sum256(data))
	}
	return recordCursor{
		Query:    digest(h.d.pluginBoard(), h.name, recordKey(access.CollectionBinding), access.Read, req.Filters, req.Sort, req.Ticket),
		Revision: digest(revision, ref),
	}
}

func (c recordCursor) at(offset int) string {
	c.Offset = offset
	data, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(data)
}

func (c recordCursor) parse(text string, total int) (int, error) {
	if text == "" {
		return 0, nil
	}
	data, err := base64.RawURLEncoding.DecodeString(text)
	var got recordCursor
	if err != nil || jsonv2.Unmarshal(data, &got, jsonv2.RejectUnknownMembers(true)) != nil || got.Query != c.Query {
		return 0, invalidPluginRead("cursor does not belong to this query")
	}
	if got.Revision != c.Revision {
		return 0, &pluginwire.ResourceError{Code: "conflict", Message: "collection changed; restart from the first page"}
	}
	if got.Offset <= 0 || got.Offset >= total {
		return 0, invalidPluginRead("cursor does not belong to this query")
	}
	return got.Offset, nil
}
