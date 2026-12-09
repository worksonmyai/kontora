package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

// A prepared action is side-effect free until apply. The caller authorizes the
// exact action and args, and supplies a durable request ID for receipt-aware calls.
type botBoardAction struct {
	read     bool
	ticketID string
	apply    func(context.Context, string) (any, error)
}

type botBoardTool struct {
	example string
	prepare func(*Daemon, string, json.RawMessage) (botBoardAction, error)
}

func (d *Daemon) prepareBotBoardAction(action string, args json.RawMessage) (botBoardAction, error) {
	tool, ok := botBoardTools[action]
	if !ok {
		return botBoardAction{}, fmt.Errorf("%w: unknown board action %q", web.ErrInvalidBot, action)
	}
	prepared, err := tool.prepare(d, action, args)
	if err != nil {
		return botBoardAction{}, fmt.Errorf("%w: %s: %v", web.ErrInvalidBot, action, err)
	}
	return prepared, nil
}

// botBoardToolHelp documents the board-action argument object, not the common
// tool envelope. Generate it from the same catalog used for dispatch.
func botBoardToolHelp() string {
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(botBoardTools)) {
		fmt.Fprintf(&b, "%s %s\n", name, botBoardTools[name].example)
	}
	return b.String()
}

func botTool[A, R any](read bool, example string, run func(*Daemon, context.Context, string, A) (R, error)) botBoardTool {
	return botBoardTool{example: example, prepare: func(d *Daemon, action string, raw json.RawMessage) (botBoardAction, error) {
		var args A
		if err := decodeBotBoardArgs(raw, action == "automation.run", &args); err != nil {
			return botBoardAction{}, err
		}
		var id string
		if target, ok := any(args).(interface{ botTargetTicket() string }); ok {
			id = target.botTargetTicket()
			if !botValidTicketID(id) {
				return botBoardAction{}, errors.New("id must be a ticket ID")
			}
		}
		switch validatable := any(args).(type) {
		case interface{ validateBotArgs() error }:
			if err := validatable.validateBotArgs(); err != nil {
				return botBoardAction{}, err
			}
		case interface{ Validate() error }:
			if err := validatable.Validate(); err != nil {
				return botBoardAction{}, err
			}
		}
		return botBoardAction{read: read, ticketID: id, apply: func(ctx context.Context, requestID string) (any, error) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return run(d, ctx, requestID, args)
		}}, nil
	}}
}

func decodeBotBoardArgs(raw json.RawMessage, allowInput bool, dst any) error {
	raw = bytes.Trim(raw, " \t\r\n")
	if len(raw) == 0 || raw[0] != '{' || len(raw) > 512<<10 {
		return errors.New("args must be a JSON object of at most 512 KiB")
	}
	// v2 checks exact member names and rejects duplicates (including in nested
	// objects). Unlike ordinary Go JSON decoding, do not treat null as omitted.
	dec := jsontext.NewDecoder(bytes.NewReader(raw))
	for {
		tok, err := dec.ReadToken()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if tok.Kind() == 'n' {
			p := string(dec.StackPointer())
			if !allowInput || (p != "/input" && !strings.HasPrefix(p, "/input/")) {
				return fmt.Errorf("%s must not be null", p)
			}
		}
	}
	return jsonv2.Unmarshal(raw, dst, jsonv2.RejectUnknownMembers(true))
}

func botRead[A, R any](example string, run func(*Daemon, A) (R, error)) botBoardTool {
	return botTool(true, example, func(d *Daemon, _ context.Context, _ string, a A) (R, error) { return run(d, a) })
}

func botReadContext[A, R any](example string, run func(*Daemon, context.Context, A) (R, error)) botBoardTool {
	return botTool(true, example, func(d *Daemon, ctx context.Context, _ string, a A) (R, error) { return run(d, ctx, a) })
}

func botWriteContext[A any](example string, run func(*Daemon, context.Context, A) error) botBoardTool {
	return botTool(false, example, func(d *Daemon, ctx context.Context, _ string, a A) (any, error) { return nil, run(d, ctx, a) })
}

func botTicketRead[R any](run func(*Daemon, string) (R, error)) botBoardTool {
	return botRead(botTicketExample, func(d *Daemon, a botTicketArgs) (R, error) { return run(d, a.ID) })
}

func botTicketWriteContext(run func(*Daemon, context.Context, string) error) botBoardTool {
	return botWriteContext(botTicketExample, func(d *Daemon, ctx context.Context, a botTicketArgs) error { return run(d, ctx, a.ID) })
}

const (
	botTicketExample     = `{"id":"kon-abcd"}`
	botAutomationID      = `"id":"aut-0123456789abcdef0123456789abcdef"`
	botAutomationExample = `{` + botAutomationID + `}`
	botAutomationRev     = `{` + botAutomationID + `,"revision":1}`
	botAutomationDef     = `"definition":{"name":"Daily check","prompt":"Summarize open items","path":"~/project","agent":"pi","schedule":"0 9 * * *","bot_id":"scout"}`
)

var botBoardTools = map[string]botBoardTool{
	"ticket.list": botRead(`{"include_hidden":false,"source":"primary"}`, func(d *Daemon, a botTicketListArgs) ([]web.TicketInfo, error) {
		if a.Source != "" && a.Source != "primary" {
			return d.ListSecondaryTickets(a.Source)
		}
		return d.ListTickets(web.ListTicketsOptions{IncludeHidden: a.IncludeHidden}), nil
	}),
	"ticket.get": botRead(botTicketExample, func(d *Daemon, a botTicketGetArgs) (web.TicketInfo, error) {
		if a.Source != "" && a.Source != "primary" {
			return d.GetSecondaryTicket(a.Source, a.ID)
		}
		return d.GetTicket(a.ID)
	}),
	"ticket.sources": botRead(`{}`, func(d *Daemon, _ struct{}) ([]web.TicketSourceInfo, error) {
		return d.ListTicketSources(), nil
	}),
	"ticket.lookup": botReadContext(`{"mode":"search","scope":"all","query":"review","limit":20}`, (*Daemon).LookupTickets),
	"ticket.query": botReadContext(`{"view":"desktop","windows":[{"column":"open","limit":20}]}`, func(d *Daemon, ctx context.Context, a web.BoardQueryRequest) (web.BoardQueryResponse, error) {
		result := d.QueryBoard(ctx, a)
		if err := ctx.Err(); err != nil {
			return web.BoardQueryResponse{}, err
		}
		if result.Stale {
			return web.BoardQueryResponse{}, fmt.Errorf("%w: board query changed; start without a continuation token", web.ErrBotConflict)
		}
		return result, nil
	}),
	"ticket.archived": botReadContext(`{"text":"review","limit":20}`, (*Daemon).QueryArchive),
	"ticket.archive-count": botReadContext(`{}`, func(d *Daemon, ctx context.Context, _ struct{}) (int, error) {
		return d.ArchiveCount(ctx)
	}),
	"ticket.board-activity": botRead(`{}`, func(d *Daemon, _ struct{}) (web.BoardActivity, error) {
		return d.BoardActivity(), nil
	}),
	"ticket.cost":    botTicketRead((*Daemon).GetTicketCost),
	"ticket.chain":   botTicketRead((*Daemon).GetChain),
	"ticket.changes": botTicketRead((*Daemon).GetChanges),
	"ticket.logs": botRead(`{"id":"kon-abcd","stage":"implement","run":0}`, func(d *Daemon, a botTicketLogsArgs) (string, error) {
		return d.GetLogs(web.LogQuery{ID: a.ID, Stage: a.Stage, Run: a.Run, StageOnly: a.StageOnly})
	}),
	"ticket.activity": botRead(`{"id":"kon-abcd","stage":"implement","run":0,"log_tail_bytes":8192}`, func(d *Daemon, a botTicketActivityArgs) (web.ActivityInfo, error) {
		return d.GetActivity(web.ActivityQuery{ID: a.ID, Stage: a.Stage, Run: a.Run, After: a.After, LogTailBytes: a.LogTailBytes})
	}),
	"ticket.create": botTool(false, `{"title":"Review queue","path":"~/project","status":"open","body":"Details"}`, func(d *Daemon, ctx context.Context, _ string, a botTicketCreateArgs) (web.TicketInfo, error) {
		req := a.CreateTicketRequest
		if err := web.ValidateCreateTicketRequest(ctx, &req); err != nil {
			return web.TicketInfo{}, err
		}
		return d.createTicket(ctx, req)
	}),
	"ticket.queue":   botTicketWriteContext((*Daemon).runTicketRequest),
	"ticket.pause":   botTicketWriteContext((*Daemon).pauseTicketRequest),
	"ticket.retry":   botTicketWriteContext((*Daemon).retryTicket),
	"ticket.restore": botTicketWriteContext((*Daemon).restoreTicket),
	"ticket.delete":  botTicketWriteContext((*Daemon).deleteTicket),
	"ticket.edit": botWriteContext(`{"id":"kon-abcd","description":"New description","agent":"pi"}`, func(d *Daemon, ctx context.Context, a botTicketEditArgs) error {
		req := a.UpdateTicketRequest
		for _, field := range []struct {
			target **string
			label  string
		}{{&req.Branch, "branch"}, {&req.BaseBranch, "base branch"}} {
			if *field.target != nil {
				branch, err := web.ValidateTicketBranch(ctx, **field.target, field.label)
				if err != nil {
					return err
				}
				*field.target = &branch
			}
		}
		return d.updateTicket(ctx, a.ID, req)
	}),
	"ticket.note": botWriteContext(`{"id":"kon-abcd","text":"Ready for review","parent":"note-id"}`, func(d *Daemon, ctx context.Context, a botTicketNoteArgs) error {
		return d.addNote(ctx, a.ID, web.AddNoteRequest{Text: a.Text, Parent: a.Parent, Author: botOperationActor(ctx)})
	}),
	"ticket.edit-note": botWriteContext(`{"id":"kon-abcd","note_id":"note-id","text":"Updated note"}`, func(d *Daemon, ctx context.Context, a botTicketEditNoteArgs) error {
		return d.editNote(ctx, a.ID, a.NoteID, a.Text)
	}),
	"ticket.delete-note": botWriteContext(`{"id":"kon-abcd","note_id":"note-id"}`, func(d *Daemon, ctx context.Context, a botTicketNoteIDArgs) error {
		return d.deleteNote(ctx, a.ID, a.NoteID)
	}),
	"ticket.react": botWriteContext(`{"id":"kon-abcd","note_id":"note-id","emoji":"👍","on":true}`, (*Daemon).setBotReaction),
	"ticket.summary": botWriteContext(`{"id":"kon-abcd","text":"Work completed"}`, func(d *Daemon, ctx context.Context, a botTicketTextArgs) error {
		return d.setSummary(ctx, a.ID, a.Text)
	}),
	"ticket.move": botWriteContext(`{"id":"kon-abcd","status":"human_review"}`, func(d *Daemon, ctx context.Context, a botTicketMoveArgs) error {
		return d.moveTicket(ctx, a.ID, a.Status)
	}),
	"ticket.archive": botWriteContext(`{"id":"kon-abcd","note":"Superseded"}`, func(d *Daemon, ctx context.Context, a botTicketArchiveArgs) error {
		return d.archiveTicket(ctx, a.ID, a.Note)
	}),
	"ticket.init": botWriteContext(`{"id":"kon-abcd","path":"~/project","pipeline":"default","status":"open"}`, func(d *Daemon, ctx context.Context, a botTicketInitArgs) error {
		req := a.InitTicketRequest
		branch, err := web.ValidateTicketBranch(ctx, req.Branch, "branch")
		if err != nil {
			return err
		}
		req.Branch = branch
		return d.initTicket(ctx, a.ID, req)
	}),
	"ticket.schedule": botWriteContext(`{"id":"kon-abcd","scheduled_at":"2035-01-02T09:00:00Z"}`, func(d *Daemon, ctx context.Context, a botTicketScheduleArgs) error {
		// Scheduling takes d.mu directly, not the board mutation lock.
		unlock, err := d.lockBotMutation(ctx)
		if err != nil {
			return err
		}
		defer unlock()
		return d.scheduleTicket(ctx, a.ID, a.ScheduleTicketRequest)
	}),
	"ticket.skip": botTool(false, `{"id":"kon-abcd","expected_pipeline_kind":"graph"}`, func(d *Daemon, ctx context.Context, _ string, a botTicketSkipArgs) (web.TicketInfo, error) {
		return d.changeTicketStage(ctx, a.ID, nil, a.ExpectedKind)
	}),
	"ticket.set-stage": botTool(false, `{"id":"kon-abcd","stage":"review","expected_pipeline_kind":"graph"}`, func(d *Daemon, ctx context.Context, _ string, a botTicketStageArgs) (web.TicketInfo, error) {
		return d.changeTicketStage(ctx, a.ID, &a.Stage, a.ExpectedKind)
	}),
	"ticket.add-dependency": botWriteContext(`{"id":"kon-abcd","related":["kon-efgh"]}`, func(d *Daemon, ctx context.Context, a botTicketDependencyArgs) error {
		return d.changeDependency(ctx, a.ID, a.Related[0], true)
	}),
	"ticket.remove-dependency": botWriteContext(`{"id":"kon-abcd","related":["kon-efgh"]}`, func(d *Daemon, ctx context.Context, a botTicketDependencyArgs) error {
		return d.changeDependency(ctx, a.ID, a.Related[0], false)
	}),
	"ticket.link": botWriteContext(`{"id":"kon-abcd","related":["kon-efgh"]}`, func(d *Daemon, ctx context.Context, a botTicketRelatedArgs) error {
		return d.changeLinks(ctx, a.ID, a.Related, true)
	}),
	"ticket.unlink": botWriteContext(`{"id":"kon-abcd","related":["kon-efgh"]}`, func(d *Daemon, ctx context.Context, a botTicketRelatedArgs) error {
		return d.changeLinks(ctx, a.ID, a.Related, false)
	}),
	"ticket.set-parent": botWriteContext(`{"id":"kon-abcd","parent":"kon-epic"}`, func(d *Daemon, ctx context.Context, a botTicketParentArgs) error {
		return d.setParent(ctx, a.ID, a.Parent)
	}),
	"ticket.clear-parent": botTicketWriteContext((*Daemon).clearParent),
	"ticket.set-child-order": botWriteContext(`{"id":"kon-epic","children":["kon-abcd"]}`, func(d *Daemon, ctx context.Context, a botTicketChildrenArgs) error {
		return d.setChildOrder(ctx, a.ID, a.Children)
	}),
	"ticket.plannotator-review":   botTicketWriteContext((*Daemon).startPlannotatorReview),
	"ticket.plannotator-annotate": botTicketWriteContext((*Daemon).startPlannotatorAnnotate),

	"workflow.restart": botTicketWriteContext((*Daemon).workflowRestart),
	"workflow.restart-preview": botReadContext(`{"id":"kon-abcd","node":"review"}`, func(d *Daemon, ctx context.Context, a botWorkflowNodeArgs) (web.WorkflowRestartPreview, error) {
		return d.workflowRestartPreview(ctx, a.ID, a.Node)
	}),
	"workflow.restart-from": botTool(false, `{"id":"kon-abcd","node":"review","preview_token":"token-from-preview"}`, func(d *Daemon, ctx context.Context, _ string, a botWorkflowRestartArgs) (web.TicketInfo, error) {
		return d.workflowRestartFrom(ctx, a.ID, web.WorkflowRestartFromRequest{Node: a.Node, PreviewToken: a.PreviewToken})
	}),
	"workflow.release": botTool(false, `{"id":"kon-abcd","execution_id":"execution","wait_id":"wait","revision":1,"reason":"Approved"}`, func(d *Daemon, ctx context.Context, requestID string, a botWorkflowReleaseArgs) (*ticket.WorkflowReceipt, error) {
		return d.workflowRelease(ctx, a.ID, a.request(requestID, botOperationActor(ctx)))
	}),

	"automation.list": botRead(`{}`, func(d *Daemon, _ struct{}) ([]automation.Definition, error) { return d.ListAutomations() }),
	"automation.get":  botRead(botAutomationExample, func(d *Daemon, a botAutomationArgs) (automation.Definition, error) { return d.GetAutomation(a.ID) }),
	"automation.runs": botRead(botAutomationExample, func(d *Daemon, a botAutomationArgs) ([]automation.Run, error) { return d.AutomationRuns(a.ID) }),
	"automation.create": botTool(false, `{"key":"daily-check",`+botAutomationDef+`}`, func(d *Daemon, ctx context.Context, requestID string, a botAutomationCreateArgs) (automation.Definition, error) {
		return d.createAutomation(ctx, requestID, a.Key, a.Definition.spec())
	}),
	"automation.edit": botTool(false, `{`+botAutomationID+`,"revision":1,`+botAutomationDef+`}`, func(d *Daemon, ctx context.Context, _ string, a botAutomationEditArgs) (automation.Definition, error) {
		return d.changeBotAutomation(ctx, a.ID, a.Revision, a.Definition, false)
	}),
	"automation.delete": botWriteContext(botAutomationRev, func(d *Daemon, ctx context.Context, a botAutomationRevisionArgs) error {
		return d.deleteAutomation(ctx, a.ID, a.Revision)
	}),
	"automation.pause": botTool(false, botAutomationRev, func(d *Daemon, ctx context.Context, _ string, a botAutomationRevisionArgs) (automation.Definition, error) {
		return d.changeBotAutomation(ctx, a.ID, a.Revision, nil, false)
	}),
	"automation.resume": botTool(false, botAutomationRev, func(d *Daemon, ctx context.Context, _ string, a botAutomationRevisionArgs) (automation.Definition, error) {
		return d.changeBotAutomation(ctx, a.ID, a.Revision, nil, true)
	}),
	"automation.run": botTool(false, `{`+botAutomationID+`,"input":{"topic":"open tickets"}}`, func(d *Daemon, ctx context.Context, requestID string, a botAutomationRunArgs) (automation.Run, error) {
		return d.runBotAutomation(ctx, a.ID, requestID, a.Input)
	}),
	"automation.stop": botTool(false, `{`+botAutomationID+`,"n":1}`, func(d *Daemon, ctx context.Context, _ string, a botAutomationStopArgs) (automation.Run, error) {
		return d.stopBotAutomation(ctx, a.ID, a.N)
	}),

	"settings.get": botRead(`{}`, func(d *Daemon, _ struct{}) (botSettingsView, error) { return d.botSettings(), nil }),
	"settings.update": botTool(false, `{"theme":"dark"}`, func(d *Daemon, ctx context.Context, _ string, a botSettingsUpdateArgs) (web.ThemeSnapshot, error) {
		return d.putBotThemePreference(ctx, a.Theme)
	}),
}

// Actor fields are server-assigned. Attribute bot writes to the authenticated
// bot, even if an operator identity is also present. The receipt records the turn or run.
func botOperationActor(ctx context.Context) string {
	if id := botOperation(ctx).capability.botID; id != "" {
		return "bot:" + id
	}
	if actor, ok := web.OperatorIdentity(ctx); ok {
		return actor
	}
	return "bot"
}

// Hold the same authorization and board lock across minting an ID and writing
// the sidecar; otherwise a reaction can wait on a second mutation lock after
// its grant was checked.
func (d *Daemon) setBotReaction(ctx context.Context, a botTicketReactionArgs) error {
	release, err := d.ordinaryMutationAdmissionContext(ctx, a.ID)
	if err != nil {
		return err
	}
	defer release()
	var minted bool
	err = d.withTicketMutationContext(ctx, func(repo app.MutationRepository) error {
		st, err := repo.Get(a.ID)
		if err != nil {
			return err
		}
		noteID, changed, err := st.Ticket.EnsureNoteID(a.NoteID)
		if err != nil {
			return err
		}
		if changed {
			if err := repo.Save(st); err != nil {
				return err
			}
			minted = true
		}
		return ticket.SetNoteReactionLocked(expandTilde(d.config().TicketsDir), a.ID, noteID, a.Emoji, botOperationActor(ctx), *a.On)
	})
	if err == nil || minted {
		d.broadcastTicketUpdateLocking(a.ID)
	}
	return mapAppError(err)
}

func botRequireText(value, field string) error {
	if strings.TrimSpace(value) == "" || strings.ContainsRune(value, 0) {
		return fmt.Errorf("%s is required and must not contain NUL", field)
	}
	return nil
}

type botTicketArgs struct {
	ID string `json:"id"`
}

func (a botTicketArgs) botTargetTicket() string { return a.ID }

type botTicketGetArgs struct {
	botTicketArgs `json:",inline"`
	Source        string `json:"source"`
}

func (a botTicketGetArgs) validateBotArgs() error { return botValidateSource(a.Source) }

func botValidateSource(source string) error {
	if source != "" && !botValidTicketID(source) {
		return errors.New("invalid ticket source ID")
	}
	return nil
}

type botTicketListArgs struct {
	Source        string `json:"source"`
	IncludeHidden bool   `json:"include_hidden"`
}

func (a botTicketListArgs) validateBotArgs() error {
	if a.IncludeHidden && a.Source != "" && a.Source != "primary" {
		return errors.New("include_hidden is only supported for primary tickets")
	}
	return botValidateSource(a.Source)
}

type botTicketCreateArgs struct {
	web.CreateTicketRequest `json:",inline"`
}

func (a botTicketCreateArgs) validateBotArgs() error {
	if err := botRequireText(a.Title, "title"); err != nil {
		return err
	}
	if err := botRequireText(a.Path, "path"); err != nil {
		return err
	}
	if a.Status != "" && a.Status != "open" && a.Status != "todo" {
		return errors.New("status must be open or todo")
	}
	if a.Parent != "" && !botValidTicketID(a.Parent) {
		return errors.New("parent must be a ticket ID")
	}
	return botSingleLine(a.Title, a.Path, a.Pipeline, a.Agent)
}

func botSingleLine(fields ...string) error {
	for _, field := range fields {
		if strings.ContainsAny(field, "\r\n\x00") {
			return errors.New("single-line fields must not contain newlines or NUL")
		}
	}
	return nil
}

type botTicketEditArgs struct {
	botTicketArgs           `json:",inline"`
	web.UpdateTicketRequest `json:",inline"`
}

func (a botTicketEditArgs) validateBotArgs() error {
	r := a.UpdateTicketRequest
	if r.Body == nil && r.Description == nil && r.Pipeline == nil && r.Path == nil && r.Agent == nil &&
		r.Branch == nil && r.BaseBranch == nil && r.Notify == nil && r.NotifyChannels == nil {
		return errors.New("at least one editable ticket field is required")
	}
	for _, value := range []*string{r.Pipeline, r.Path, r.Agent} {
		if value != nil {
			if err := botSingleLine(*value); err != nil {
				return err
			}
		}
	}
	return r.ValidateDescription()
}

type botTicketTextArgs struct {
	botTicketArgs `json:",inline"`
	Text          string `json:"text"`
}

func (a botTicketTextArgs) validateBotArgs() error { return botRequireText(a.Text, "text") }

type botTicketNoteArgs struct {
	botTicketTextArgs `json:",inline"`
	Parent            string `json:"parent"`
}

type botTicketNoteIDArgs struct {
	botTicketArgs `json:",inline"`
	NoteID        string `json:"note_id"`
}

func (a botTicketNoteIDArgs) validateBotArgs() error { return botRequireText(a.NoteID, "note_id") }

type botTicketEditNoteArgs struct {
	botTicketNoteIDArgs `json:",inline"`
	Text                string `json:"text"`
}

func (a botTicketEditNoteArgs) validateBotArgs() error {
	return errors.Join(a.botTicketNoteIDArgs.validateBotArgs(), botRequireText(a.Text, "text"))
}

type botTicketReactionArgs struct {
	botTicketNoteIDArgs `json:",inline"`
	Emoji               string `json:"emoji"`
	On                  *bool  `json:"on"`
}

func (a botTicketReactionArgs) validateBotArgs() error {
	if a.On == nil {
		return errors.New("on is required")
	}
	return errors.Join(a.botTicketNoteIDArgs.validateBotArgs(), botRequireText(a.Emoji, "emoji"))
}

type botTicketMoveArgs struct {
	botTicketArgs `json:",inline"`
	Status        string `json:"status"`
}

func (a botTicketMoveArgs) validateBotArgs() error { return botRequireText(a.Status, "status") }

type botTicketArchiveArgs struct {
	botTicketArgs `json:",inline"`
	Note          string `json:"note"`
}

type botTicketInitArgs struct {
	botTicketArgs         `json:",inline"`
	web.InitTicketRequest `json:",inline"`
}

func (a botTicketInitArgs) validateBotArgs() error {
	if a.Status != "" && a.Status != "open" && a.Status != "todo" {
		return errors.New("status must be open or todo")
	}
	return errors.Join(botRequireText(a.Path, "path"), botSingleLine(a.Pipeline, a.Path, a.Agent))
}

type botTicketScheduleArgs struct {
	botTicketArgs             `json:",inline"`
	web.ScheduleTicketRequest `json:",inline"`
}

func (a botTicketScheduleArgs) validateBotArgs() error {
	if a.Clear == (a.ScheduledAt != "") {
		return errors.New("specify either scheduled_at or clear: true")
	}
	if !a.Clear {
		_, err := ticket.ParseSchedule(a.ScheduledAt)
		return err
	}
	return nil
}

type botTicketSkipArgs struct {
	botTicketArgs `json:",inline"`
	ExpectedKind  string `json:"expected_pipeline_kind"`
}

func (a botTicketSkipArgs) validateBotArgs() error {
	switch a.ExpectedKind {
	case "", web.StagePipelineGraph, web.StagePipelineLegacy:
		return nil
	default:
		return errors.New("expected_pipeline_kind must be graph or legacy")
	}
}

type botTicketStageArgs struct {
	botTicketSkipArgs `json:",inline"`
	Stage             string `json:"stage"`
}

func (a botTicketStageArgs) validateBotArgs() error {
	return errors.Join(a.botTicketSkipArgs.validateBotArgs(), botRequireText(a.Stage, "stage"))
}

type botTicketRelatedArgs struct {
	botTicketArgs `json:",inline"`
	Related       []string `json:"related"`
}

func (a botTicketRelatedArgs) validateBotArgs() error {
	if len(a.Related) == 0 {
		return errors.New("related must contain at least one ticket ID")
	}
	return botValidateTicketIDs(a.Related)
}

type botTicketDependencyArgs struct {
	botTicketRelatedArgs `json:",inline"`
}

func (a botTicketDependencyArgs) validateBotArgs() error {
	if len(a.Related) != 1 {
		return errors.New("related must contain exactly one ticket ID")
	}
	return a.botTicketRelatedArgs.validateBotArgs()
}

type botTicketParentArgs struct {
	botTicketArgs `json:",inline"`
	Parent        string `json:"parent"`
}

func (a botTicketParentArgs) validateBotArgs() error {
	if !botValidTicketID(a.Parent) {
		return errors.New("parent must be a ticket ID")
	}
	return nil
}

type botTicketChildrenArgs struct {
	botTicketArgs `json:",inline"`
	Children      []string `json:"children"`
}

func (a botTicketChildrenArgs) validateBotArgs() error {
	if a.Children == nil {
		return errors.New("children is required; [] clears the order")
	}
	return botValidateTicketIDs(a.Children)
}

func botValidTicketID(id string) bool { return len(id) <= 255 && ticket.IsSafeID(id) }

func botValidateTicketIDs(ids []string) error {
	for _, id := range ids {
		if !botValidTicketID(id) {
			return fmt.Errorf("invalid ticket ID %q", id)
		}
	}
	return nil
}

type botTicketLogsArgs struct {
	botTicketArgs `json:",inline"`
	Stage         string `json:"stage"`
	Run           *int   `json:"run"`
	StageOnly     bool   `json:"stage_only"`
}

func (a botTicketLogsArgs) validateBotArgs() error {
	if a.Stage != "" && !session.ValidLogStage(a.Stage) {
		return errors.New("invalid stage")
	}
	if a.StageOnly && (a.Run != nil || a.Stage == "") {
		return errors.New("stage_only requires stage and excludes run")
	}
	if a.Run != nil && (*a.Run < 0 || a.Stage == "") {
		return errors.New("run must be nonnegative and requires stage")
	}
	return nil
}

type botTicketActivityArgs struct {
	botTicketArgs `json:",inline"`
	Stage         string `json:"stage"`
	Run           int    `json:"run"`
	After         int    `json:"after"`
	LogTailBytes  int    `json:"log_tail_bytes"`
}

func (a botTicketActivityArgs) validateBotArgs() error {
	if a.Stage != "" && !session.ValidLogStage(a.Stage) {
		return errors.New("invalid stage")
	}
	if a.Run < 0 || a.After < 0 || a.LogTailBytes < 0 || a.LogTailBytes > web.MaxLogTailBytes {
		return errors.New("invalid run, after or log_tail_bytes")
	}
	return nil
}

type botWorkflowNodeArgs struct {
	botTicketArgs `json:",inline"`
	Node          string `json:"node"`
}

func (a botWorkflowNodeArgs) validateBotArgs() error { return botRequireText(a.Node, "node") }

type botWorkflowRestartArgs struct {
	botWorkflowNodeArgs `json:",inline"`
	PreviewToken        string `json:"preview_token"`
}

func (a botWorkflowRestartArgs) validateBotArgs() error {
	return errors.Join(a.botWorkflowNodeArgs.validateBotArgs(), botRequireText(a.PreviewToken, "preview_token"))
}

type botWorkflowReleaseArgs struct {
	botTicketArgs `json:",inline"`
	ExecutionID   string  `json:"execution_id"`
	WaitID        string  `json:"wait_id"`
	Revision      *uint64 `json:"revision"`
	Reason        string  `json:"reason"`
	Port          string  `json:"port"`
}

func (a botWorkflowReleaseArgs) request(requestID, operator string) web.WorkflowReleaseRequest {
	return web.WorkflowReleaseRequest{ExecutionID: a.ExecutionID, WaitID: a.WaitID,
		Revision: *a.Revision, RequestID: requestID, Reason: a.Reason, Port: a.Port, Operator: operator}
}

func (a botWorkflowReleaseArgs) validateBotArgs() error {
	if a.Revision == nil {
		return errors.New("revision is required")
	}
	return a.request("validated-at-apply", "").Validate()
}

type botAutomationArgs struct {
	ID string `json:"id"`
}

func (a botAutomationArgs) validateBotArgs() error {
	if !automation.IsID(a.ID) {
		return errors.New("id must be an automation ID")
	}
	return nil
}

type botAutomationRevisionArgs struct {
	botAutomationArgs `json:",inline"`
	Revision          uint64 `json:"revision"`
}

func (a botAutomationRevisionArgs) validateBotArgs() error {
	if a.Revision == 0 {
		return errors.New("positive revision is required")
	}
	return a.botAutomationArgs.validateBotArgs()
}

// An explicit allowlist, not automation.Spec: no current or future grant
// fields are accepted implicitly by bot configuration actions.
type botAutomationDefinition struct {
	Name      string               `json:"name"`
	Prompt    string               `json:"prompt"`
	Path      string               `json:"path"`
	Agent     string               `json:"agent"`
	Model     string               `json:"model"`
	Schedule  string               `json:"schedule"`
	Timezone  string               `json:"timezone"`
	Workspace string               `json:"workspace"`
	Overlap   string               `json:"overlap"`
	Timeout   string               `json:"timeout"`
	Enabled   bool                 `json:"enabled"`
	On        []automation.Trigger `json:"on,omitempty"`
	BotID     *string              `json:"bot_id,omitempty"`
}

func (a botAutomationDefinition) spec() automation.Spec {
	s := automation.Spec{Name: a.Name, Prompt: a.Prompt, Path: a.Path, Agent: a.Agent, Model: a.Model,
		Schedule: a.Schedule, Timezone: a.Timezone, Workspace: a.Workspace, Overlap: a.Overlap,
		Timeout: a.Timeout, Enabled: a.Enabled, On: a.On}
	if a.BotID != nil {
		s.BotID = *a.BotID
	}
	return s.Normalize()
}

func (a *botAutomationDefinition) validate() error {
	if a == nil {
		return errors.New("definition is required")
	}
	if a.BotID != nil && *a.BotID != "" && !config.ValidBotID(*a.BotID) {
		return errors.New("invalid bot_id")
	}
	return a.spec().Validate()
}

type botAutomationCreateArgs struct {
	Key        string                   `json:"key"`
	Definition *botAutomationDefinition `json:"definition"`
}

func (a botAutomationCreateArgs) validateBotArgs() error {
	if a.Key != "" {
		if err := automation.ValidateKey(a.Key); err != nil {
			return err
		}
	}
	return a.Definition.validate()
}

type botAutomationEditArgs struct {
	botAutomationRevisionArgs `json:",inline"`
	Definition                *botAutomationDefinition `json:"definition"`
}

func (a botAutomationEditArgs) validateBotArgs() error {
	return errors.Join(a.botAutomationRevisionArgs.validateBotArgs(), a.Definition.validate())
}

type botAutomationRunArgs struct {
	botAutomationArgs `json:",inline"`
	Input             json.RawMessage `json:"input"`
}

func (a botAutomationRunArgs) validateBotArgs() error {
	return errors.Join(a.botAutomationArgs.validateBotArgs(), automation.ValidateInput(a.Input))
}

type botAutomationStopArgs struct {
	botAutomationArgs `json:",inline"`
	N                 uint64 `json:"n"`
}

func (a botAutomationStopArgs) validateBotArgs() error {
	if a.N == 0 {
		return errors.New("positive run number n is required")
	}
	return a.botAutomationArgs.validateBotArgs()
}

func (d *Daemon) changeBotAutomation(ctx context.Context, id string, revision uint64, definition *botAutomationDefinition, enable bool) (automation.Definition, error) {
	if err := lockWithContext(ctx, &d.configMutationMu); err != nil {
		return automation.Definition{}, err
	}
	defer d.configMutationMu.Unlock()
	row, err := d.GetAutomation(id)
	if err != nil {
		return row, err
	}
	if row.Revision != revision {
		return row, automation.ErrConflict
	}
	// A grant belongs to the operator-reviewed definition. Bots may stop or
	// pause it, but cannot edit its behavior or re-enable unattended runs.
	if row.Unattended && (definition != nil || enable) {
		return automation.Definition{}, fmt.Errorf("%w: %w: only an operator can edit or resume an unattended automation", web.ErrBotConflict, automation.ErrConflict)
	}
	spec := row.Spec
	if definition != nil {
		spec = definition.spec()
		if definition.BotID == nil {
			spec.BotID = row.BotID
		}
	} else {
		spec.Enabled = enable
	}
	if err := ctx.Err(); err != nil {
		return automation.Definition{}, err
	}
	if err := d.mutateAutomationConfig(ctx, row, &spec); err != nil {
		return automation.Definition{}, err
	}
	return d.GetAutomation(id)
}

func (d *Daemon) stopBotAutomation(ctx context.Context, id string, n uint64) (automation.Run, error) {
	if err := lockWithContext(ctx, &d.automationMu); err != nil {
		return automation.Run{}, err
	}
	defer d.automationMu.Unlock()
	if err := d.botMutationAllowedLocked(ctx); err != nil {
		return automation.Run{}, err
	}
	if err := d.automationAvailableLocked(); err != nil {
		return automation.Run{}, err
	}
	run, err := d.stopAutomationLocked(id, n, "stopped by user")
	if err == nil {
		d.automationChanged()
	}
	return run, err
}

func (d *Daemon) putBotThemePreference(ctx context.Context, theme string) (web.ThemeSnapshot, error) {
	if err := lockWithContext(ctx, &d.configMutationMu); err != nil {
		return web.ThemeSnapshot{}, err
	}
	defer d.configMutationMu.Unlock()
	_, before, _, err := d.configDocument()
	if err != nil {
		return web.ThemeSnapshot{}, err
	}
	after, err := themeYAML(before, theme)
	if err != nil {
		return web.ThemeSnapshot{}, fmt.Errorf("%w: %v", web.ErrInvalidConfig, err)
	}
	cfg, err := d.replaceScopedConfig(ctx, before, after)
	if err != nil {
		return web.ThemeSnapshot{}, err
	}
	return web.ThemeSnapshot{Preference: cfg.Web.ThemePreference(), Revision: cfg.RuntimeRevision}, nil
}

// Unlike the browser config projection, this doesn't include runtime file or
// socket names, executable workflow definitions, or plugin settings.
type botSettingsView struct {
	Theme               string               `json:"theme"`
	Revision            int64                `json:"revision"`
	MaxConcurrentAgents int                  `json:"max_concurrent_agents"`
	AutoPickUp          bool                 `json:"auto_pick_up"`
	Agents              []string             `json:"agents"`
	Pipelines           []string             `json:"pipelines"`
	Projects            []botSettingsProject `json:"projects"`
	DefaultAgent        string               `json:"default_agent"`
	DefaultPipeline     string               `json:"default_pipeline"`
	CustomStatuses      []string             `json:"custom_statuses,omitempty"`
	Channels            []string             `json:"channels,omitempty"`
}

type botSettingsProject struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	Agent    string `json:"agent,omitempty"`
	Pipeline string `json:"pipeline,omitempty"`
}

func (d *Daemon) botSettings() botSettingsView {
	cfg := d.config()
	projects := make([]botSettingsProject, 0, len(cfg.Projects))
	for _, name := range slices.Sorted(maps.Keys(cfg.Projects)) {
		p := cfg.Projects[name]
		projects = append(projects, botSettingsProject{Name: name, Path: p.Path, Agent: p.Agent, Pipeline: p.Pipeline})
	}
	return botSettingsView{Theme: cfg.Web.ThemePreference(), Revision: d.configRevision(cfg),
		MaxConcurrentAgents: cfg.MaxConcurrentAgents, AutoPickUp: cfg.AutoPickUp == nil || *cfg.AutoPickUp,
		Agents: slices.Sorted(maps.Keys(cfg.Agents)), Pipelines: slices.Sorted(maps.Keys(cfg.Pipelines)),
		Projects: projects, DefaultAgent: cfg.DefaultAgent, DefaultPipeline: cfg.DefaultPipeline,
		CustomStatuses: cfg.Statuses, Channels: slices.Sorted(maps.Keys(cfg.Notifications.Channels))}
}

type botSettingsUpdateArgs struct {
	Theme string `json:"theme"`
}

func (a botSettingsUpdateArgs) validateBotArgs() error {
	if a.Theme == "" {
		return errors.New("theme is required")
	}
	return config.ValidateWebTheme(a.Theme)
}
