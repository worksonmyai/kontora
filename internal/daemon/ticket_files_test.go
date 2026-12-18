package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/attachments"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/store"
	"github.com/worksonmyai/kontora/internal/web"
)

var handoffZip = append([]byte("PK\x03\x04\x00\xff\r\n"), bytes.Repeat([]byte{0, 0xfe, 'x'}, 2048)...)

func fileMetaOf(name string, data []byte) attachments.Meta {
	sum := sha256.Sum256(data)
	return attachments.Meta{Name: name, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
}

func newFileTemplateDaemon(t *testing.T) (*testHarness, *Daemon) {
	t.Helper()
	h := newHarness(t)
	h.cfg.AttachmentsDir = t.TempDir()
	h.cfg.Pipelines["handoff"] = config.PipelineDefinition{
		Legacy: h.cfg.Pipelines["one-stage"].Legacy,
		Inputs: []config.InputDefinition{{ID: "handoff", Label: "Design handoff", Type: config.InputFile, Required: true}},
	}
	h.cfg.Stages["step1"] = config.Stage{Prompt: "Use {{ .Ticket.Inputs.handoff.Path }} ({{ .Ticket.Inputs.handoff.Name }})"}
	h.cfg.Templates = map[string]config.TicketTemplate{
		"implement-handoff": {Name: "Implement handoff", Pipeline: "handoff", Title: "Implement {{ inputs.handoff.name }}",
			Body: "Size {{ inputs.handoff.size }}, sha {{ inputs.handoff.sha256 }}"},
	}
	return h, h.newDaemon(h.cfg)
}

func fileRequest(h *testHarness, meta attachments.Meta, upload string) web.TemplateTicketRequest {
	value := map[string]any{"name": meta.Name, "size": meta.Size, "sha256": meta.SHA256}
	if upload != "" {
		value["upload"] = upload
	}
	raw, _ := json.Marshal(value)
	return web.TemplateTicketRequest{Template: "implement-handoff", Path: h.repoDir, Inputs: map[string]json.RawMessage{"handoff": raw}}
}

func createFileTicket(t *testing.T, h *testHarness, d *Daemon) (web.TicketInfo, attachments.Meta) {
	t.Helper()
	ctx := context.Background()
	meta := fileMetaOf("chat-settings.zip", handoffZip)
	preview, err := d.PreviewTemplateTicket(ctx, fileRequest(h, meta, ""))
	require.NoError(t, err)
	staged, err := d.StageAttachment(ctx, bytes.NewReader(handoffZip), meta)
	require.NoError(t, err)
	req := fileRequest(h, meta, staged.UploadID)
	req.PreviewToken = preview.PreviewToken
	created, err := d.CreateTemplateTicket(ctx, req)
	require.NoError(t, err)
	return created, meta
}

func TestFileInputPreviewUploadsNothingAndCreationPublishesVerifiedBytes(t *testing.T) {
	h, d := newFileTemplateDaemon(t)
	ctx := context.Background()
	meta := fileMetaOf("chat-settings.zip", handoffZip)
	preview, err := d.PreviewTemplateTicket(ctx, fileRequest(h, meta, ""))
	require.NoError(t, err)
	require.Equal(t, "Implement chat-settings.zip", preview.Title)
	require.Equal(t, ticket.FileInput{Name: meta.Name, Size: meta.Size, SHA256: meta.SHA256}, preview.Inputs["handoff"])
	store, err := d.attachmentStore(d.config())
	require.NoError(t, err)
	used, err := store.Usage()
	require.NoError(t, err)
	require.Zero(t, used, "a preview stores no bytes")

	req := fileRequest(h, meta, "")
	req.PreviewToken = preview.PreviewToken
	_, err = d.CreateTemplateTicket(ctx, req)
	require.ErrorContains(t, err, "upload the file before creating the ticket")
	require.Empty(t, boardTickets(t, h.tasksDir))

	created, _ := createFileTicket(t, h, d)
	stored := h.readTask(created.ID + ".md")
	file := stored.Inputs["handoff"].(ticket.FileInput)
	require.Len(t, file.ID, 32)
	require.Equal(t, meta.Name, file.Name)

	path, got, err := d.OpenTicketAttachment(ctx, created.ID, file.ID)
	require.NoError(t, err)
	require.Equal(t, meta, got)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, handoffZip, data)
	require.False(t, strings.HasPrefix(path, h.tasksDir) || strings.HasPrefix(path, h.repoDir), "files stay outside the board and checkout")
}

func TestFileInputJournalFailure(t *testing.T) {
	for _, point := range []string{"before-intent", "after-replace", "before-commit", "after-commit"} {
		t.Run(point, func(t *testing.T) {
			h, d := newFileTemplateDaemon(t)
			failTicketJournal(t, d, point, event.TicketCreated)
			ctx := t.Context()
			meta := fileMetaOf("handoff.zip", handoffZip)
			preview, err := d.PreviewTemplateTicket(ctx, fileRequest(h, meta, ""))
			require.NoError(t, err)
			staged, err := d.StageAttachment(ctx, bytes.NewReader(handoffZip), meta)
			require.NoError(t, err)
			req := fileRequest(h, meta, staged.UploadID)
			req.PreviewToken = preview.PreviewToken
			_, err = d.CreateTemplateTicket(ctx, req)
			require.ErrorContains(t, err, point)
			files := boardTickets(t, h.tasksDir)
			if point == "before-intent" {
				require.Empty(t, files)
				store, err := d.attachmentStore(d.config())
				require.NoError(t, err)
				used, err := store.Usage()
				require.NoError(t, err)
				require.Zero(t, used)
				return
			}
			require.Len(t, files, 1)
			stored := h.readTask(filepath.Base(files[0]))
			file := stored.Inputs["handoff"].(ticket.FileInput)
			path, _, err := d.OpenTicketAttachment(ctx, stored.ID, file.ID)
			require.NoError(t, err)
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, handoffZip, data)
		})
	}
}

func TestFileInputRefusesChangedOrIncompleteUploads(t *testing.T) {
	h, d := newFileTemplateDaemon(t)
	ctx := context.Background()
	meta := fileMetaOf("chat-settings.zip", handoffZip)
	_, err := d.StageAttachment(ctx, bytes.NewReader(handoffZip[:10]), meta)
	require.ErrorIs(t, err, attachments.ErrInvalid)
	_, err = d.StageAttachment(ctx, bytes.NewReader(append([]byte("x"), handoffZip[1:]...)), meta)
	require.ErrorIs(t, err, attachments.ErrCorrupt)

	preview, err := d.PreviewTemplateTicket(ctx, fileRequest(h, meta, ""))
	require.NoError(t, err)
	changed := append(append([]byte{}, handoffZip...), 'y')
	otherMeta := fileMetaOf("chat-settings.zip", changed)
	staged, err := d.StageAttachment(ctx, bytes.NewReader(changed), otherMeta)
	require.NoError(t, err)
	req := fileRequest(h, meta, staged.UploadID)
	req.PreviewToken = preview.PreviewToken
	_, err = d.CreateTemplateTicket(ctx, req)
	require.ErrorContains(t, err, "does not match the reviewed one")
	require.Empty(t, boardTickets(t, h.tasksDir))

	forged, _ := json.Marshal(map[string]any{"id": "0123456789abcdef0123456789abcdef", "name": meta.Name, "size": meta.Size, "sha256": meta.SHA256})
	_, err = d.PreviewTemplateTicket(ctx, web.TemplateTicketRequest{Template: "implement-handoff", Path: h.repoDir, Inputs: map[string]json.RawMessage{"handoff": forged}})
	require.ErrorContains(t, err, "cannot name an attachment")
	tooBig, _ := json.Marshal(map[string]any{"name": "big.zip", "size": attachments.MaxFileBytes + 1, "sha256": meta.SHA256})
	_, err = d.PreviewTemplateTicket(ctx, web.TemplateTicketRequest{Template: "implement-handoff", Path: h.repoDir, Inputs: map[string]json.RawMessage{"handoff": tooBig}})
	require.ErrorContains(t, err, "size limit")
}

func TestFileInputPreviewRefusesATicketOverTheFileLimit(t *testing.T) {
	h, _ := newFileTemplateDaemon(t)
	var defs []config.InputDefinition
	inputs := map[string]json.RawMessage{}
	for _, id := range []string{"a", "b", "c"} {
		defs = append(defs, config.InputDefinition{ID: id, Label: id, Type: config.InputFile, Required: true})
		inputs[id], _ = json.Marshal(map[string]any{"name": id + ".zip", "size": attachments.MaxFileBytes, "sha256": strings.Repeat("ab", 32)})
	}
	h.cfg.Pipelines["handoff"] = config.PipelineDefinition{Legacy: h.cfg.Pipelines["one-stage"].Legacy, Inputs: defs}
	h.cfg.Stages["step1"] = config.Stage{Prompt: "Use the files"}
	h.cfg.Templates["implement-handoff"] = config.TicketTemplate{Name: "Implement handoff", Pipeline: "handoff", Title: "Three files", Body: "Body"}
	d := h.newDaemon(h.cfg)
	_, err := d.PreviewTemplateTicket(context.Background(), web.TemplateTicketRequest{Template: "implement-handoff", Path: h.repoDir, Inputs: inputs})
	require.ErrorIs(t, err, attachments.ErrTooLarge, "the preview refuses before any upload")
	require.ErrorContains(t, err, "the ticket's files total")
}

func TestFileInputOwnershipSurvivesArchiveAndEndsAtDeletion(t *testing.T) {
	ctx := context.Background()
	for _, deletion := range []string{"daemon", "replacement"} {
		t.Run(deletion, func(t *testing.T) {
			h, d := newFileTemplateDaemon(t)
			created, _ := createFileTicket(t, h, d)
			stored := h.readTask(created.ID + ".md")
			file := stored.Inputs["handoff"].(ticket.FileInput)
			require.NoError(t, d.mutateTicket(created.ID, func(t *ticket.Ticket) error { return t.SetField("status", ticket.StatusArchived) }))
			_, _, err := d.OpenTicketAttachment(ctx, created.ID, file.ID)
			require.NoError(t, err, "archive keeps the files")

			switch deletion {
			case "daemon":
				copies := filepath.Join(h.logsDir, created.ID, "files")
				captured := filepath.Join(h.logsDir, created.ID, "results", "inv.json.files")
				require.NoError(t, os.MkdirAll(copies, 0o700))
				require.NoError(t, os.MkdirAll(captured, 0o700))
				require.NoError(t, d.DeleteTicket(created.ID))
				require.NoDirExists(t, copies, "deletion removes the invocation copies")
				require.NoDirExists(t, captured, "deletion removes captured result files")
			case "replacement":
				// Another tool removes the file and writes a ticket with the
				// same ID that copies the old reference.
				path := filepath.Join(h.tasksDir, created.ID+".md")
				raw, err := os.ReadFile(path)
				require.NoError(t, err)
				replaced := strings.Replace(string(raw), "created: "+stored.Created.UTC().Format("2006-01-02T15:04:05Z"), "created: 2099-01-01T00:00:00Z", 1)
				require.NotEqual(t, string(raw), replaced)
				require.NoError(t, os.WriteFile(path, []byte(replaced), 0o644))
			}
			_, _, err = d.OpenTicketAttachment(ctx, created.ID, file.ID)
			require.ErrorIs(t, err, web.ErrTicketNotFound)
			_, _, err = d.OpenTicketAttachment(ctx, "other-0001", file.ID)
			require.ErrorIs(t, err, web.ErrTicketNotFound)
		})
	}
}

func TestAttachmentSweepRemovesFilesOnlyWithProofOfDeletion(t *testing.T) {
	for _, tc := range []struct {
		name   string
		breakT func(t *testing.T, path string)
		kept   bool
	}{
		{name: "unparsable ticket", kept: true, breakT: func(t *testing.T, path string) {
			t.Helper()
			require.NoError(t, os.WriteFile(path, []byte("---\nid: [\n---\n"), 0o644))
		}},
		{name: "symlinked ticket", kept: true, breakT: func(t *testing.T, path string) {
			t.Helper()
			target := filepath.Join(t.TempDir(), "elsewhere.md")
			require.NoError(t, os.Rename(path, target))
			require.NoError(t, os.Symlink(target, path))
		}},
		{name: "other generation", kept: false, breakT: func(t *testing.T, path string) {
			t.Helper()
			raw, err := os.ReadFile(path)
			require.NoError(t, err)
			lines := strings.Split(string(raw), "\n")
			for i, line := range lines {
				if strings.HasPrefix(line, "created: ") {
					lines[i] = "created: 2099-01-01T00:00:00Z"
				}
			}
			require.NoError(t, os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644))
		}},
		{name: "removed ticket", kept: false, breakT: func(t *testing.T, path string) {
			t.Helper()
			require.NoError(t, os.Remove(path))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, d := newFileTemplateDaemon(t)
			created, _ := createFileTicket(t, h, d)
			stored := h.readTask(created.ID + ".md")
			file := stored.Inputs["handoff"].(ticket.FileInput)
			files, err := d.attachmentStore(d.config())
			require.NoError(t, err)
			tc.breakT(t, filepath.Join(h.tasksDir, created.ID+".md"))

			err = files.Sweep(time.Now().Add(2*attachments.PublishGrace), d.liveTicketGeneration)
			_, pathErr := files.Path(stored.ID, ticketGeneration(stored), file.ID, fileMeta(file))
			if tc.kept {
				require.ErrorContains(t, err, created.ID, "a kept generation is reported")
				require.NoError(t, pathErr)
			} else {
				require.NoError(t, err)
				require.ErrorIs(t, pathErr, attachments.ErrNotFound)
			}
		})
	}
}

func TestFileInputLaunchGetsAVerifiedCopyOrStopsBeforeHooks(t *testing.T) {
	h, d := newFileTemplateDaemon(t)
	created, meta := createFileTicket(t, h, d)
	cfg := d.config()
	stored := h.readTask(created.ID + ".md")
	require.NoError(t, d.verifyTicketFiles(cfg, stored))
	prompt, err := d.renderTicketPrompt(cfg, cfg.Stages["step1"].Prompt, stored, filepath.Join(h.tasksDir, created.ID+".md"), h.repoDir)
	require.NoError(t, err)
	copyPath := promptFilePath(t, prompt, meta.Name)
	require.True(t, strings.HasPrefix(copyPath, filepath.Join(h.logsDir, created.ID, "files")), copyPath)
	data, err := os.ReadFile(copyPath)
	require.NoError(t, err)
	require.Equal(t, handoffZip, data)
	require.NoError(t, os.WriteFile(copyPath, []byte("edited by the agent"), 0o600))

	again, err := d.renderTicketPrompt(cfg, cfg.Stages["step1"].Prompt, stored, "", h.repoDir)
	require.NoError(t, err)
	againPath := promptFilePath(t, again, meta.Name)
	data, err = os.ReadFile(againPath)
	require.NoError(t, err)
	require.Equal(t, handoffZip, data, "each invocation starts from the verified bytes")

	file := stored.Inputs["handoff"].(ticket.FileInput)
	files, err := d.attachmentStore(cfg)
	require.NoError(t, err)
	path, err := files.Path(stored.ID, ticketGeneration(stored), file.ID, fileMeta(file))
	require.NoError(t, err)
	require.NoError(t, os.Remove(path))
	require.ErrorContains(t, d.verifyTicketFiles(cfg, stored), `file input "handoff"`)
	_, err = d.renderTicketPrompt(cfg, cfg.Stages["step1"].Prompt, stored, "", h.repoDir)
	require.ErrorIs(t, err, attachments.ErrNotFound)
}

func TestFileInputsCannotBeEditedOrMoved(t *testing.T) {
	h, d := newFileTemplateDaemon(t)
	created, meta := createFileTicket(t, h, d)
	raw, _ := json.Marshal(map[string]any{"name": meta.Name, "size": meta.Size, "sha256": meta.SHA256})
	require.ErrorContains(t, d.UpdateTicket(created.ID, web.UpdateTicketRequest{Inputs: map[string]json.RawMessage{"handoff": raw}}), "attach files when you create the ticket")
	require.ErrorContains(t, d.UpdateTicket(created.ID, web.UpdateTicketRequest{Inputs: map[string]json.RawMessage{"handoff": json.RawMessage("null")}}), "cannot be removed")
	require.Contains(t, h.readTask(created.ID+".md").Inputs, "handoff")

	secondary := t.TempDir()
	_, err := store.Transfer(store.TransferRequest{SourceDir: h.tasksDir, DestinationDir: secondary, ID: created.ID, Revision: mustRevision(t, h.tasksDir, created.ID)})
	require.ErrorContains(t, err, "attached files")
	_, err = os.Stat(filepath.Join(h.tasksDir, created.ID+".md"))
	require.NoError(t, err, "the source stays in place")
}

func promptFilePath(t *testing.T, prompt, name string) string {
	t.Helper()
	path, _, ok := strings.Cut(strings.TrimPrefix(prompt, "Use "), " ("+name+")")
	require.True(t, ok, prompt)
	return path
}

func mustRevision(t *testing.T, dir, id string) string {
	t.Helper()
	revision, err := store.Revision(dir, id)
	require.NoError(t, err)
	return revision
}

func TestFileInputMissingBytesPauseBeforeHooks(t *testing.T) {
	h, _ := newFileTemplateDaemon(t)
	hookLog := filepath.Join(t.TempDir(), "hooks.log")
	h.cfg.Hooks = config.Hooks{
		config.HookWorktreeCreated: {appendHook("created", hookLog, "$KONTORA_EVENT")},
		config.HookStageStart:      {appendHook("before", hookLog, "$KONTORA_EVENT")},
	}
	d := h.newDaemon(h.cfg)
	created, _ := createFileTicket(t, h, d)
	stored := h.readTask(created.ID + ".md")
	file := stored.Inputs["handoff"].(ticket.FileInput)
	files, err := d.attachmentStore(d.config())
	require.NoError(t, err)
	path, err := files.Path(stored.ID, ticketGeneration(stored), file.ID, fileMeta(file))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte("truncated"), 0o600))

	stop := startDaemon(t, d)
	defer stop()
	require.NoError(t, d.RunTicket(created.ID))
	paused := h.waitForStatus(created.ID+".md", ticket.StatusPaused, 15*time.Second)
	require.Contains(t, paused.LastError, "attached file check failed")
	require.Empty(t, readLines(t, hookLog), "no hook runs without the verified bytes")
}

func TestSecondaryClaimRefusesAttachedFilesAndActions(t *testing.T) {
	for _, tc := range []struct {
		name, fields, want string
	}{
		{name: "attached files", want: "attached files",
			fields: "inputs:\n  handoff: {type: file, id: 0123456789abcdef0123456789abcdef, name: a.zip, size: 3, sha256: " + strings.Repeat("ab", 32) + "}\n"},
		{name: "in-place action", want: "action act-1 is running",
			fields: "action_run: {id: act-1, template: fix, agent: claude, state: running, instance: other, invocation: inv-1, repository: /r, worktree: /w, branch: b, head: h}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			d, source, path, reviewed := startClaimSettingsFixture(t, h, tc.fields)
			before, err := os.ReadFile(path)
			require.NoError(t, err)
			_, err = d.ClaimSecondaryTicket(source, reviewed.ID, web.SecondaryClaimRequest{Revision: reviewed.Revision})
			require.ErrorIs(t, err, web.ErrInvalidState)
			require.ErrorContains(t, err, tc.want)
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, before, after)
			require.NoFileExists(t, filepath.Join(h.tasksDir, reviewed.ID+".md"))
			_, err = d.GetSecondaryTicket(source, reviewed.ID)
			require.NoError(t, err, "the source board keeps the ticket")
		})
	}
}
