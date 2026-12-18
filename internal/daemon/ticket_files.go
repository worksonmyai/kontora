package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/worksonmyai/kontora/internal/attachments"
	"github.com/worksonmyai/kontora/internal/cli"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/store"
	"github.com/worksonmyai/kontora/internal/web"
)

var _ web.AttachmentService = (*Daemon)(nil)

// attachmentStore opens the primary board's private file store. The store
// is keyed by the board's resolved identity, so it never mixes boards.
func (d *Daemon) attachmentStore(cfg *config.Config) (*attachments.Store, error) {
	var identity string
	if frozen := d.storeIdentity.Load(); frozen != nil {
		identity = *frozen
	}
	if identity == "" {
		var err error
		if identity, err = config.DirectoryIdentity(cfg.TicketsDir); err != nil {
			return nil, fmt.Errorf("resolve the board for attached files: %w", err)
		}
	}
	return attachments.Open(expandTilde(cfg.AttachmentsDir), identity)
}

// ticketGeneration separates a ticket from a later one with the same ID.
func ticketGeneration(t *ticket.Ticket) string {
	if t.Created == nil {
		return ""
	}
	return t.Created.UTC().Format(time.RFC3339Nano)
}

// fileSubmission is what a client sends for a file input: the metadata it
// computed locally and, on creation, the upload that carries the bytes.
type fileSubmission struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
	MediaType string `json:"media_type"`
	Upload    string `json:"upload"`
}

func decodeFileSubmission(def config.InputDefinition, raw json.RawMessage) (ticket.FileInput, string, error) {
	var sub fileSubmission
	if err := json.Unmarshal(raw, &sub); err != nil {
		return ticket.FileInput{}, "", invalidTicketInput("input %q must be a file with name, size and sha256", def.ID)
	}
	if sub.ID != "" {
		return ticket.FileInput{}, "", invalidTicketInput("input %q: a client cannot name an attachment; upload the file instead", def.ID)
	}
	meta := attachments.Meta{Name: sub.Name, Size: sub.Size, SHA256: sub.SHA256, MediaType: sub.MediaType}
	if err := meta.Validate(); err != nil {
		return ticket.FileInput{}, "", invalidTicketInput("input %q: %v", def.ID, err)
	}
	return ticket.FileInput{Name: sub.Name, Size: sub.Size, SHA256: sub.SHA256, MediaType: sub.MediaType}, sub.Upload, nil
}

// checkTicketFileTotal refuses a ticket whose files exceed the per-ticket
// limit before any byte is uploaded.
func checkTicketFileTotal(values ticket.InputValues) error {
	var total int64
	for _, f := range values.Files() {
		total += f.Size
	}
	if total > attachments.MaxTicketBytes {
		return fmt.Errorf("%w: the ticket's files total %d bytes; the limit is %d", attachments.ErrTooLarge, total, attachments.MaxTicketBytes)
	}
	return nil
}

func fileMeta(f ticket.FileInput) attachments.Meta {
	return attachments.Meta{Name: f.Name, Size: f.Size, SHA256: f.SHA256, MediaType: f.MediaType}
}

func validFileInput(value any, published bool) bool {
	f, ok := value.(ticket.FileInput)
	return ok && fileMeta(f).Validate() == nil && (!published || f.ID != "")
}

// fileUploads returns the upload named by each file input of a request.
func fileUploads(defs []config.InputDefinition, patch map[string]json.RawMessage) (map[string]string, error) {
	var out map[string]string
	for _, def := range defs {
		raw, ok := patch[def.ID]
		if !ok || def.Type != config.InputFile || string(raw) == "null" {
			continue
		}
		_, upload, err := decodeFileSubmission(def, raw)
		if err != nil {
			return nil, err
		}
		if upload != "" {
			if out == nil {
				out = map[string]string{}
			}
			out[def.ID] = upload
		}
	}
	return out, nil
}

// publishTicketFiles moves the uploads into the store under the new ticket's
// generation. It runs before the ticket file is written, so a ticket never
// names bytes the store does not have.
func (d *Daemon) publishTicketFiles(cfg *config.Config, t *ticket.Ticket, inputs ticket.InputValues, uploads map[string]string) (ticket.InputValues, func(), error) {
	files := inputs.Files()
	if len(files) == 0 {
		return inputs, func() {}, nil
	}
	st, err := d.attachmentStore(cfg)
	if err != nil {
		return nil, nil, err
	}
	now := time.Now()
	staged := make(map[string]attachments.Staged, len(files))
	for _, id := range slices.Sorted(maps.Keys(files)) {
		upload := uploads[id]
		if upload == "" {
			return nil, nil, invalidTicketInput("input %q: upload the file before creating the ticket", id)
		}
		s, err := st.Lookup(upload, now)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: input %q: %v", web.ErrInvalidState, id, err)
		}
		if s.Meta != fileMeta(files[id]) {
			return nil, nil, fmt.Errorf("%w: input %q: the uploaded file does not match the reviewed one; preview the ticket again", web.ErrInvalidState, id)
		}
		staged[id] = s
	}
	generation := ticketGeneration(t)
	if generation == "" {
		return nil, nil, fmt.Errorf("ticket %s has no creation time to bind its files to", t.ID)
	}
	published, err := st.Publish(t.ID, generation, staged, now)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", web.ErrInvalidState, err)
	}
	out := inputs.Clone()
	for id, a := range published {
		f := files[id]
		f.ID = a.ID
		out[id] = f
	}
	return out, func() { _ = st.Remove(t.ID, generation) }, nil
}

// StageAttachment keeps uploaded bytes until a ticket creation names them.
func (d *Daemon) StageAttachment(_ context.Context, body io.Reader, meta attachments.Meta) (attachments.Staged, error) {
	st, err := d.attachmentStore(d.config())
	if err != nil {
		return attachments.Staged{}, err
	}
	if err := st.Sweep(time.Now(), d.liveTicketGeneration); err != nil {
		d.log.Warn("attachment sweep kept files it could not attribute", "err", err)
	}
	return st.Stage(body, meta, time.Now())
}

// OpenTicketAttachment returns a verified file only when the ticket on this
// board still exists, has the generation that published it and names the
// attachment in its inputs.
func (d *Daemon) OpenTicketAttachment(_ context.Context, ticketID, attachmentID string) (string, attachments.Meta, error) {
	cfg := d.config()
	if !ticket.IsSafeID(ticketID) {
		return "", attachments.Meta{}, web.ErrTicketNotFound
	}
	st, err := store.NewDiskRepo(expandTilde(cfg.TicketsDir)).GetRegular(ticketID)
	if err != nil {
		return "", attachments.Meta{}, web.ErrTicketNotFound
	}
	t := st.Ticket
	for _, f := range t.Inputs.Files() {
		if f.ID == "" || f.ID != attachmentID {
			continue
		}
		files, err := d.attachmentStore(cfg)
		if err != nil {
			return "", attachments.Meta{}, err
		}
		path, err := files.Path(t.ID, ticketGeneration(t), f.ID, fileMeta(f))
		if errors.Is(err, attachments.ErrNotFound) {
			return "", attachments.Meta{}, web.ErrTicketNotFound
		}
		return path, fileMeta(f), err
	}
	return "", attachments.Meta{}, web.ErrTicketNotFound
}

// liveTicketGeneration removes ownership only on proof: the ticket file is
// gone, or it parses with another generation. A parse or read error can be
// a manual edit or an in-place save, so it keeps the files.
func (d *Daemon) liveTicketGeneration(id, generation string) (bool, error) {
	if !ticket.IsSafeID(id) {
		return false, nil
	}
	dir := expandTilde(d.config().TicketsDir)
	if _, err := os.Lstat(filepath.Join(dir, id+".md")); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	st, err := store.NewDiskRepo(dir).GetRegular(id)
	if err != nil {
		return false, err
	}
	return ticketGeneration(st.Ticket) == generation, nil
}

// revokeTicketFiles removes every file of a deleted ticket ID, with the
// copies made for its invocations and the files captured from its results.
func (d *Daemon) revokeTicketFiles(cfg *config.Config, id string) {
	if err := cli.RemoveTicketCopies(cfg, id); err != nil {
		d.log.Warn("removing copies of a deleted ticket's files failed", "ticket", id, "err", err)
	}
	st, err := d.attachmentStore(cfg)
	if err != nil {
		return
	}
	if err := st.RemoveTicket(id); err != nil {
		d.log.Warn("removing attached files failed", "ticket", id, "err", err)
	}
}

// workflowFileInputs lists the file inputs the ticket's workflow declares.
// Template-only files are kept but never given to an agent.
func workflowFileInputs(cfg *config.Config, t *ticket.Ticket) map[string]ticket.FileInput {
	files := t.Inputs.Files()
	out := map[string]ticket.FileInput{}
	for _, def := range cfg.Pipelines[t.Pipeline].Inputs {
		if f, ok := files[def.ID]; ok && def.Type == config.InputFile {
			out[def.ID] = f
		}
	}
	return out
}

// verifyTicketFiles checks the bytes of every declared file before hooks or
// an agent touch the checkout.
func (d *Daemon) verifyTicketFiles(cfg *config.Config, t *ticket.Ticket) error {
	files := workflowFileInputs(cfg, t)
	if len(files) == 0 {
		return nil
	}
	st, err := d.attachmentStore(cfg)
	if err != nil {
		return err
	}
	for _, id := range slices.Sorted(maps.Keys(files)) {
		f := files[id]
		if f.ID == "" {
			return fmt.Errorf("file input %q was never uploaded; create the ticket again with the file", id)
		}
		if _, err := st.Path(t.ID, ticketGeneration(t), f.ID, fileMeta(f)); err != nil {
			return fmt.Errorf("file input %q (%s): %w", id, f.Name, err)
		}
	}
	return nil
}

// materializeTicketFiles gives this invocation its own verified copies,
// outside the Git checkout. Earlier invocations' copies are removed. Kontora
// never extracts or runs them.
func (d *Daemon) materializeTicketFiles(cfg *config.Config, t *ticket.Ticket) (map[string]string, error) {
	files := workflowFileInputs(cfg, t)
	if len(files) == 0 {
		return nil, nil
	}
	st, err := d.attachmentStore(cfg)
	if err != nil {
		return nil, err
	}
	base := filepath.Join(expandTilde(cfg.LogsDir), t.ID, "files")
	nonce := t.InvocationID
	if nonce == "" || !ticket.IsSafeID(nonce) {
		nonce = "copy-" + newSessionID()
	}
	if entries, err := os.ReadDir(base); err == nil {
		for _, e := range entries {
			if e.Name() != nonce {
				_ = os.RemoveAll(filepath.Join(base, e.Name()))
			}
		}
	}
	paths := make(map[string]string, len(files))
	for _, id := range slices.Sorted(maps.Keys(files)) {
		f := files[id]
		if f.ID == "" {
			return nil, fmt.Errorf("file input %q was never uploaded", id)
		}
		dst := filepath.Join(base, nonce, id, f.Name)
		if _, err := os.Lstat(dst); err == nil {
			if err := os.Remove(dst); err != nil {
				return nil, err
			}
		}
		if err := st.Materialize(t.ID, ticketGeneration(t), f.ID, fileMeta(f), dst); err != nil {
			return nil, fmt.Errorf("file input %q (%s): %w", id, f.Name, err)
		}
		paths[id] = dst
	}
	return paths, nil
}
