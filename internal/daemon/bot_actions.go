package daemon

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/assistant"
	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/bot"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/web"
)

type botOperationContextKey struct{}

type botOperationScope struct {
	capability botCapability
	boardWrite bool
}

func botOperation(ctx context.Context) botOperationScope {
	scope, _ := ctx.Value(botOperationContextKey{}).(botOperationScope)
	return scope
}

// Config publication and operator stops take automationMu. Take it after any
// outer workflow/board/config locks, but before d.mu, and keep it through the
// mutation's acceptance point. Never hold it while entering a config reload.
func (d *Daemon) lockBotMutation(ctx context.Context) (func(), error) {
	if botOperation(ctx).capability.botID == "" {
		return func() {}, ctx.Err()
	}
	if err := lockWithContext(ctx, &d.automationMu); err != nil {
		return nil, err
	}
	if err := d.botMutationAllowedLocked(ctx); err != nil {
		d.automationMu.Unlock()
		return nil, err
	}
	return d.automationMu.Unlock, nil
}

// For mutations that already hold automationMu, recheck without retaking it.
func (d *Daemon) botMutationAllowedLocked(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	scope := botOperation(ctx)
	if scope.capability.botID == "" {
		return nil
	}
	return d.checkBotCapabilityLocked(scope.capability, scope.boardWrite)
}

type botCapability struct {
	ctx         context.Context
	botID       string
	threadID    string
	source      bot.Source
	nonce       string
	autonomy    string
	defaultPath string
	run         automation.Run
}

func (d *Daemon) botLaunchURL() (string, error) {
	addr := d.webAddr.Load()
	if addr == nil || *addr == "" || d.webToken == "" {
		return "", fmt.Errorf("%w: bot tools require a running web listener with a web token", web.ErrBotUnavailable)
	}
	if d.config().Web.TrustLoopback {
		// A bot could call the board API directly and skip its own limits.
		return "", fmt.Errorf("%w: bots cannot run with web.trust_loopback", web.ErrBotUnavailable)
	}
	return "http://" + assistantLoopbackAddr(*addr), nil
}

func (d *Daemon) matchesWebToken(cfg *config.Config, value string) bool {
	return value != "" && (value == d.webToken || value == cfg.Web.Token.Literal)
}

func (d *Daemon) botChatEnv(ctx context.Context, cfg *config.Config, thread assistant.Thread, nonce string) (map[string]string, error) {
	project := cfg.Bots[thread.BotID].Project
	return d.botExecutionEnv(cfg, botCapability{ctx: ctx, botID: thread.BotID, threadID: thread.ID, source: bot.Source{Turn: thread.Turns}, nonce: nonce, autonomy: thread.Autonomy, defaultPath: cfg.Projects[project].Path})
}

func (d *Daemon) botRunEnv(ctx context.Context, run automation.Run) (map[string]string, error) {
	return d.botExecutionEnv(d.config(), botCapability{ctx: ctx, botID: run.Bot.ID, source: bot.Source{AutomationID: run.AutomationID, Run: run.N}, defaultPath: run.Spec.Path, run: run})
}

func (d *Daemon) botExecutionEnv(cfg *config.Config, capability botCapability) (map[string]string, error) {
	url, err := d.botLaunchURL()
	if err != nil {
		return nil, err
	}
	if err := capability.ctx.Err(); err != nil {
		return nil, err
	}
	token := web.BotTokenPrefix + rand.Text()
	key := sha256.Sum256([]byte(token))
	d.botCapabilities.Store(key, capability)
	context.AfterFunc(capability.ctx, func() { d.botCapabilities.Delete(key) })
	env := map[string]string{
		"KONTORA_BOT_URL": url, "KONTORA_BOT_TOKEN": token,
		"KONTORA_URL": "", "KONTORA_TOKEN": "", "KONTORA_OPERATOR_TOKEN": "", "KONTORA_WEB_TOKEN": "",
		"KONTORA_CONFIG": "", "KONTORA_TICKETS_DIR": "", "TICKETS_DIR": "",
	}
	strip := func(key, value string) {
		if d.matchesWebToken(cfg, value) {
			env[key] = ""
		}
	}
	for _, entry := range os.Environ() {
		if key, value, ok := strings.Cut(entry, "="); ok {
			strip(key, value)
		}
	}
	for key, value := range cfg.Environment {
		strip(key, value)
	}
	for _, agent := range cfg.Agents {
		for key, value := range agent.Environment {
			strip(key, value)
		}
	}
	// The connection values are daemon-owned even if an agent defines those keys.
	env["KONTORA_BOT_URL"], env["KONTORA_BOT_TOKEN"] = url, token
	return env, nil
}

func (d *Daemon) CheckBotToken(token string) bool {
	_, err := d.botCapability(token)
	return err == nil
}

func (d *Daemon) botCapability(token string) (botCapability, error) {
	if !strings.HasPrefix(token, web.BotTokenPrefix) {
		return botCapability{}, web.ErrBotCredential
	}
	value, ok := d.botCapabilities.Load(sha256.Sum256([]byte(token)))
	if !ok {
		return botCapability{}, web.ErrBotCredential
	}
	capability, _ := value.(botCapability)
	if err := d.checkBotCapability(capability, false); err != nil {
		return botCapability{}, err
	}
	return capability, nil
}

func (d *Daemon) checkBotCapability(capability botCapability, boardWrite bool) error {
	if capability.threadID == "" {
		d.automationMu.Lock()
		defer d.automationMu.Unlock()
	}
	return d.checkBotCapabilityLocked(capability, boardWrite)
}

// Automation credentials require automationMu; chat credentials are checked
// against the current profile and nonce independently of the automation store.
func (d *Daemon) checkBotCapabilityLocked(capability botCapability, boardWrite bool) error {
	if capability.ctx.Err() != nil {
		return web.ErrBotCredential
	}
	cfg := d.config()
	if _, ok := cfg.Bots[capability.botID]; !ok {
		return web.ErrBotCredential
	}
	if capability.threadID != "" {
		if !d.assistant.nonceMatches(capability.threadID, capability.nonce) {
			return web.ErrBotCredential
		}
		if boardWrite && capability.autonomy == config.AutonomyRead {
			return fmt.Errorf("%w: this chat is read-only", web.ErrBotActionDenied)
		}
		return nil
	}
	if err := d.automationAvailableLocked(); err != nil {
		return web.ErrBotCredential
	}
	run, err := d.automationStore.GetRun(capability.source.AutomationID, capability.source.Run)
	if err != nil || run.InvocationID != capability.run.InvocationID || run.Bot == nil || run.Bot.ID != capability.botID || run.StopReason != "" || (run.Phase != "running" && run.Phase != "preparing") {
		return web.ErrBotCredential
	}
	if boardWrite {
		def, err := d.automationStore.Get(run.AutomationID)
		live := cfg.Automations[run.Key]
		if err != nil || !run.Spec.Unattended || !def.Unattended || def.BotID != capability.botID || def.Revision != run.DefinitionRevision || !live.Unattended || live.BotID != capability.botID {
			return fmt.Errorf("%w: the run has no active unattended grant", web.ErrBotActionDenied)
		}
	}
	return nil
}

func (d *Daemon) BotToolHelp() string { return botToolHelp() }

func botToolHelp() string {
	return "Use kontora_action with an operation name, a unique request_id per operation, and its JSON arguments as a string. Reuse the same request ID only to check a retry.\n" +
		"memory.read {} reads learned notes. memory.write {expected, text} replaces learned notes and requires a chat.\n" +
		"question.submit {text} records one question from an automation.\n" + botBoardToolHelp()
}

var botRequestIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,120}$`)

func (d *Daemon) UseBotTool(ctx context.Context, token string, req web.BotToolRequest) (any, error) {
	capability, err := d.botCapability(token)
	if err != nil {
		return nil, err
	}
	if !botRequestIDPattern.MatchString(req.RequestID) {
		return nil, fmt.Errorf("%w: request_id must be 1 to 120 letters, digits or . _ : -", web.ErrInvalidBot)
	}
	args := json.RawMessage(strings.TrimSpace(req.Arguments))
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	if req.Name == "ticket.create" && capability.defaultPath != "" {
		args, err = botTicketCreateDefaults(args, capability.defaultPath)
		if err != nil {
			return nil, errors.Join(web.ErrInvalidBot, err)
		}
	}
	var action botBoardAction
	boardWrite := false
	switch req.Name {
	case "tools.list":
		if err := bot.DecodeArgs(args, &struct{}{}); err != nil {
			return nil, errors.Join(web.ErrInvalidBot, err)
		}
		return map[string]string{"board_actions": botBoardToolHelp()}, nil
	case "memory.read":
		if err := bot.DecodeArgs(args, &struct{}{}); err != nil {
			return nil, errors.Join(web.ErrInvalidBot, err)
		}
		if capability.run.Bot != nil {
			return bot.Revision{Revision: capability.run.Bot.MemoryRevision, Text: capability.run.Bot.Memory}, nil
		}
		state, err := d.bots().Load(capability.botID)
		return state.Current(), err
	case "memory.write":
		if capability.threadID == "" {
			return nil, fmt.Errorf("%w: automation memory is read-only", web.ErrBotActionDenied)
		}
		var input struct {
			Expected *uint64 `json:"expected"`
			Text     *string `json:"text"`
		}
		if err := bot.DecodeArgs(args, &input); err != nil {
			return nil, errors.Join(web.ErrInvalidBot, err)
		}
		if input.Expected == nil || input.Text == nil || !bot.ValidText(*input.Text) {
			return nil, fmt.Errorf("%w: expected memory revision and valid text are required", web.ErrInvalidBot)
		}
		boardWrite = true
		action.apply = func(ctx context.Context, _ string) (any, error) {
			unlock, err := d.lockBotMutation(ctx)
			if err != nil {
				return nil, err
			}
			defer unlock()
			rev, err := d.bots().WriteMemory(capability.botID, *input.Expected, *input.Text, capability.source)
			return rev, botError(err)
		}
	case "question.submit":
		if capability.run.Bot == nil {
			return nil, fmt.Errorf("%w: only an automation can submit a run question", web.ErrBotActionDenied)
		}
		var input struct {
			Text string `json:"text"`
		}
		if err := bot.DecodeArgs(args, &input); err != nil || !bot.ValidText(input.Text) || strings.TrimSpace(input.Text) == "" {
			return nil, fmt.Errorf("%w: question text is required", web.ErrInvalidBot)
		}
		action.apply = func(ctx context.Context, _ string) (any, error) {
			unlock, err := d.lockBotMutation(ctx)
			if err != nil {
				return nil, err
			}
			defer unlock()
			return d.submitBotQuestion(capability, strings.TrimSpace(input.Text))
		}
	default:
		action, err = d.prepareBotBoardAction(req.Name, args)
		if err != nil {
			return nil, errors.Join(web.ErrInvalidBot, err)
		}
		if action.read {
			return action.apply(ctx, req.RequestID)
		}
		boardWrite = true
	}

	if err := d.checkBotCapability(capability, boardWrite); err != nil {
		return nil, err
	}
	return d.applyBotAction(ctx, capability, req, args, action, boardWrite)
}

func botTicketCreateDefaults(args json.RawMessage, path string) (json.RawMessage, error) {
	if len(args) == 0 || args[0] != '{' {
		return nil, errors.New("ticket arguments must be a JSON object")
	}
	var fields map[string]json.RawMessage
	if err := jsonv2.Unmarshal(args, &fields); err != nil {
		return nil, err
	}
	if raw, exists := fields["path"]; exists && string(raw) != `""` {
		return args, nil
	}
	data, err := json.Marshal(path)
	if err != nil {
		return nil, err
	}
	fields["path"] = data
	return json.Marshal(fields)
}

func (d *Daemon) applyBotAction(ctx context.Context, capability botCapability, req web.BotToolRequest, args json.RawMessage, action botBoardAction, boardWrite bool) (any, error) {
	identity, _ := json.Marshal([]any{capability.botID, capability.source, req.RequestID})
	key := fmt.Sprintf("bot:%x", sha256.Sum256(identity))
	digest := fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%s\n%s", req.Name, args)))
	if _, loaded := d.botActions.LoadOrStore(key, struct{}{}); loaded {
		return nil, fmt.Errorf("%w: this action is already pending", web.ErrBotConflict)
	}
	defer d.botActions.Delete(key)
	state, err := d.bots().Load(capability.botID)
	if err != nil {
		return nil, err
	}
	for _, receipt := range state.Receipts {
		if receipt.ID != key {
			continue
		}
		if receipt.Digest != digest {
			return nil, fmt.Errorf("%w: request_id was used with different arguments", web.ErrBotConflict)
		}
		if receipt.Outcome == "committed" {
			if len(receipt.Result) > 0 {
				return receipt.Result, nil
			}
			return map[string]string{"outcome": receipt.Outcome, "ticket_id": receipt.TicketID}, nil
		}
		return nil, fmt.Errorf("%w: the earlier action outcome is %s; check the board before retrying", web.ErrBotConflict, botReceiptOutcome(receipt.Outcome))
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(capability.ctx, cancel)
	defer stop()
	if capability.threadID != "" && boardWrite {
		kind := assistant.DecisionWrite
		switch req.Name {
		case "ticket.delete", "ticket.delete-note", "automation.delete":
			kind = assistant.DecisionDelete
		}
		if assistant.Resolve(capability.autonomy, kind) == assistant.VerdictPark {
			if err := d.approveBotAction(ctx, capability, req.Name, string(args), kind); err != nil {
				return nil, err
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := d.checkBotCapability(capability, boardWrite); err != nil {
		return nil, err
	}
	receipt := bot.Receipt{ID: key, Action: req.Name, Digest: digest, Source: capability.source, TicketID: action.ticketID, Outcome: "pending"}
	if err := d.bots().Update(capability.botID, func(s *bot.State) error {
		receipt.At = time.Now().UTC()
		s.Receipts = append(s.Receipts, receipt)
		return nil
	}); err != nil {
		return nil, err
	}
	ctx = context.WithValue(ctx, botOperationContextKey{}, botOperationScope{capability: capability, boardWrite: boardWrite})
	if capability.run.Bot != nil {
		ctx = withBotTriggerChain(ctx, capability.run)
	}
	var result any
	if err = d.checkBotCapability(capability, boardWrite); err == nil {
		result, err = action.apply(ctx, key)
	} else {
		receipt.Outcome = "refused"
	}
	switch {
	case err == nil:
		receipt.Outcome = "committed"
		if ticket, ok := result.(web.TicketInfo); ok {
			receipt.TicketID = ticket.ID
		}
		if data, marshalErr := json.Marshal(result); marshalErr == nil && len(data) <= bot.MaxText {
			receipt.Result = data
		}
	case errors.Is(err, web.ErrBotConflict), errors.Is(err, web.ErrBotCredential), errors.Is(err, web.ErrBotActionDenied):
		receipt.Outcome = "refused"
	}
	if saveErr := d.bots().Update(capability.botID, func(s *bot.State) error {
		i := slices.IndexFunc(s.Receipts, func(r bot.Receipt) bool { return r.ID == key })
		if i < 0 {
			return errors.New("bot action receipt disappeared")
		}
		s.Receipts[i] = receipt
		return nil
	}); saveErr != nil {
		return nil, fmt.Errorf("action outcome is uncertain: %w", saveErr)
	}
	if receipt.TicketID != "" {
		d.broadcastBotTicketActions(receipt.TicketID)
	}
	d.broadcastAutomationsUpdated()
	return result, err
}

func (d *Daemon) approveBotAction(ctx context.Context, capability botCapability, action, args string, kind assistant.Decision) error {
	id, done := d.assistant.gate.Park(assistant.Call{ThreadID: capability.threadID, Tool: action, Arg: args, Kind: kind})
	select {
	case allow := <-done:
		if allow {
			return nil
		}
		return fmt.Errorf("%w: operator did not approve %s", web.ErrBotActionDenied, action)
	case <-ctx.Done():
		d.assistant.gate.Cancel(id)
		return ctx.Err()
	}
}

func botReceiptOutcome(outcome string) string {
	if outcome == "pending" {
		return "uncertain"
	}
	return outcome
}
