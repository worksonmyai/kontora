package tui

import (
	"cmp"
	"errors"
	"slices"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/worksonmyai/kontora/internal/cli/remote"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

type viewState int

const (
	viewList viewState = iota
	viewDetail
	viewCreate
)

// Bubble Tea messages
type (
	fetchTicketsMsg     struct{}
	ticketsRefreshedMsg struct {
		tickets []web.TicketInfo
		running int
		err     error
	}
	taskUpdatedMsg web.TicketEvent
	taskDetailMsg  web.TicketInfo
	// taskRefreshedMsg is a refetch of the ticket the detail view already
	// shows. Unlike taskDetailMsg it never opens the view: a refresh that
	// resolves after the user went back to the board must not reopen it.
	// seq carries the request it answers, so an overtaken response is dropped.
	taskRefreshedMsg struct {
		info web.TicketInfo
		seq  int
		err  error
	}
	logsMsg struct {
		content, id string
		target      logTarget
		seq         uint64
	}
	tickMsg          struct{}
	errMsg           struct{ err error }
	actionResultMsg  struct{ err error }
	fetchLogsRequest struct {
		id     string
		target logTarget
	}
	configMsg struct {
		config web.ConfigInfo
		err    error
	}
	ticketCreatedMsg  struct{ err error }
	customStatusesMsg struct{ statuses []string }

	agentTarget struct {
		id      string
		viewSeq uint64
	}
	agentConfigMsg struct {
		target   agentTarget
		selected web.TicketInfo
		agents   []string
		err      error
	}
	agentUpdatedMsg struct {
		target agentTarget
		ticket web.TicketInfo
		err    error
	}
)

type model struct {
	view    viewState
	list    listModel
	detail  detailModel
	create  createModel
	plugins pluginState
	source  Source
	width   int
	height  int

	attachTarget        string
	detailViewSeq       uint64
	createConfigPending bool

	refreshSeq   int
	detailRetry  bool
	listFlight   bool
	listAgain    bool
	listObsolete bool
	listRetry    bool
	listTouched  map[string]bool

	conditionLogsSeq     uint64
	conditionLogsPending bool
}

func newModel(src Source) model {
	list := newListModel()
	list.connected = src.Connected()
	list.diagnostic = src.Diagnostic()
	list.attachable = src.AttachmentAvailable()
	return model{view: viewList, list: list, source: src, width: list.width, height: list.height}
}

func (m model) Init() tea.Cmd {
	return tea.Batch(m.fetchCustomStatusesCmd(), m.fetchTasksCmd(), tickCmd(), m.initPluginsCmd())
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	m.list.diagnostic = m.source.Diagnostic()
	m.detail.diagnostic = m.list.diagnostic
	m.list.attachable = m.source.AttachmentAvailable()
	m.detail.attachable = m.list.attachable
	var cmd tea.Cmd
	switch msg := msg.(type) {
	case pluginStartMsg:
		m.plugins.started = true
	case pluginScreenMsg:
		cmd = m.finishPluginScreen(msg)
	case pluginProjectionMsg:
		m.finishProjection(msg)
	case tea.KeyMsg:
		m, cmd = m.handleKey(msg)
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.list.width, m.list.height = msg.Width, msg.Height
		m.detail.setSize(msg.Width, msg.Height)
		m.create.setSize(msg.Width, msg.Height)
		if s := m.plugins.screen; s != nil && s.form != nil {
			s.form.setWidth(msg.Width)
		}
	default:
		m, cmd = m.update(msg)
	}
	projections := m.syncPlugins(msg)
	return m, tea.Batch(cmd, projections)
}

func (m model) update(msg tea.Msg) (model, tea.Cmd) {
	switch msg := msg.(type) {
	case customStatusesMsg:
		m.list.customStatuses = msg.statuses
		m.list.rebuildColumns()
		return m, nil

	case fetchTicketsMsg:
		return m.startListRefresh()

	case ticketsRefreshedMsg:
		return m.finishListRefresh(msg)

	case taskUpdatedMsg:
		return m.handleTaskUpdated(web.TicketEvent(msg))

	case taskRefreshedMsg:
		return m.handleTaskRefreshed(msg)

	case taskDetailMsg:
		if m.view == viewCreate || m.plugins.screen != nil {
			return m, nil
		}
		return m.openDetail(web.TicketInfo(msg))

	case fetchLogsRequest:
		if !m.logTargetCurrent(msg.id, msg.target) {
			return m, nil
		}
		cmd := m.startLogsFetch()
		return m, cmd

	case logsMsg:
		if msg.target.condition {
			if msg.seq != m.conditionLogsSeq {
				return m, nil
			}
			m.conditionLogsPending = false
		}
		if m.logTargetCurrent(msg.id, msg.target) {
			m.detail.setLogs(msg.content)
		}
		return m, nil

	case tickMsg:
		return m.handleTick()

	case configMsg:
		m.createConfigPending = false
		if m.view != viewList || m.plugins.screen != nil {
			return m, nil
		}
		if msg.err != nil {
			m.list.err = msg.err
			return m, nil
		}
		m.create = newCreateModel(msg.config, m.width, m.height)
		m.view = viewCreate
		return m, m.create.initCmd

	case ticketCreatedMsg:
		m.create.pending = false
		if msg.err != nil {
			m.create.err = msg.err
			return m, nil
		}
		m.view = viewList
		return m, m.fetchTasksCmd()

	case errMsg:
		m.setViewError(msg.err)
		return m, nil

	case agentConfigMsg:
		return m.handleAgentConfig(msg)

	case agentUpdatedMsg:
		return m.handleAgentUpdated(msg)

	case actionResultMsg:
		if msg.err != nil {
			m.setViewError(msg.err)
		}
		return m, m.fetchTasksCmd()
	}

	switch m.view {
	case viewList:
		return m, nil
	case viewDetail:
		var cmd tea.Cmd
		m.detail, cmd = m.detail.Update(msg)
		return m, cmd
	case viewCreate:
		var cmd tea.Cmd
		m.create, cmd = m.create.Update(msg)
		return m, cmd
	}

	return m, nil
}

func (m *model) setViewError(err error) {
	switch m.view {
	case viewList:
		m.list.err = err
	case viewDetail:
		m.detail.err = err
	case viewCreate:
		m.create.err = err
	}
}

func (m model) logTargetCurrent(id string, target logTarget) bool {
	return m.view == viewDetail && m.detail.ticket.ID == id &&
		(!target.graph || len(m.detail.logTargets) > 0) && m.detail.selectedLogTarget().same(target)
}

func (m model) handleTick() (model, tea.Cmd) {
	var cmds []tea.Cmd
	if m.source.Connected() {
		cmds = append(cmds, m.fetchCustomStatusesCmd())
	}
	if !m.source.Connected() || m.listRetry {
		cmds = append(cmds, m.fetchTasksCmd())
	}
	if m.detailRetry && m.view == viewDetail {
		m.refreshSeq++
		m.detailRetry = false
		cmds = append(cmds, m.refreshTaskCmd(m.detail.ticket.ID, m.refreshSeq))
	}
	if m.view == viewDetail && m.detail.tab == tabLogs && !m.conditionLogsPending && m.detail.ticket.IsRunning() {
		target := m.detail.selectedLogTarget()
		if target.condition && target.stage == m.detail.ticket.Stage {
			// The runner can create the log after the ticket starts running.
			cmds = append(cmds, m.startLogsFetch())
		}
	}
	return m, tea.Batch(append(cmds, tickCmd())...)
}

func (m model) handleKey(msg tea.KeyMsg) (model, tea.Cmd) {
	if m.plugins.screen != nil {
		cmd := m.pluginKey(msg)
		return m, cmd
	}
	if (m.view == viewList && !m.list.filtering) || m.view == viewDetail {
		if m.view == viewList && isKey(msg, "X") && m.source.Connected() {
			cmd := m.openPluginMenu(true, "")
			return m, cmd
		}
		if isKey(msg, "x") && (m.view != viewDetail || !m.detail.choosingEntry) {
			cmd := m.openPlugins()
			return m, cmd
		}
		var err error
		if (isKey(msg, "p", "r", "s", "n") || (m.view == viewDetail && isKey(msg, "g"))) && !m.source.Connected() {
			err = errDaemonNotRunning
		}
		if isKey(msg, "a") && !m.source.AttachmentAvailable() {
			err = attachmentError(m.source)
		}
		if err != nil {
			if m.view == viewList {
				m.list.err = err
			} else {
				m.detail.err = err
			}
			return m, nil
		}
	}
	switch m.view {
	case viewList:
		return m.handleListKey(msg)
	case viewDetail:
		return m.handleDetailKey(msg)
	case viewCreate:
		return m.handleCreateKey(msg)
	}
	return m, nil
}

func (m model) handleListKey(msg tea.KeyMsg) (model, tea.Cmd) {
	if m.list.filtering {
		var cmd tea.Cmd
		m.list, cmd = m.list.Update(msg)
		return m, cmd
	}

	switch {
	case isKey(msg, "q", "ctrl+c"):
		return m, tea.Quit

	case isKey(msg, "esc"):
		if m.list.filter != "" {
			m.list.filter = ""
			m.list.applyFilter()
			return m, nil
		}
		return m, tea.Quit

	case isKey(msg, "enter"):
		if sel := m.list.selected(); sel != nil {
			return m, m.fetchTaskCmd(sel.ID)
		}

	case isKey(msg, "p"):
		if sel := m.list.selected(); sel != nil {
			id := sel.ID
			return m, actionCmd(func() error { return m.source.PauseTicket(id) })
		}
	case isKey(msg, "r"):
		if sel := m.list.selected(); sel != nil {
			if isWaiting(*sel) && !sel.GraphExecution.Wait.Disarmed {
				m.list.err = errors.New("workflow is waiting; open detail for diagnostics and release instructions")
				return m, nil
			}
			id := sel.ID
			return m, actionCmd(func() error { return m.source.RetryTicket(id) })
		}
	case isKey(msg, "s"):
		if sel := m.list.selected(); sel != nil {
			if err := skipStageShortcutRefusal(*sel); err != nil {
				m.list.err = err
				return m, nil
			}
			id := sel.ID
			return m, actionCmd(func() error { return m.source.SkipStage(id) })
		}
	case isKey(msg, "a"):
		if sel := m.list.selected(); sel != nil {
			m.attachTarget = sel.ID
			return m, tea.Quit
		}
	case isKey(msg, "n"):
		if !m.source.Connected() {
			m.list.err = errDaemonNotRunning
			return m, nil
		}
		if m.createConfigPending {
			return m, nil
		}
		m.createConfigPending = true
		return m, m.fetchConfigCmd()

	default:
		var cmd tea.Cmd
		m.list, cmd = m.list.Update(msg)
		return m, cmd
	}

	return m, nil
}

func (m model) handleDetailKey(msg tea.KeyMsg) (model, tea.Cmd) {
	id := m.detail.ticket.ID
	if m.detail.choosingEntry {
		switch {
		case isKey(msg, "esc", "q"):
			m.detail.choosingEntry = false
		case isKey(msg, "enter"):
			m.detail.choosingEntry = false
			if !m.source.Connected() || m.detail.ticket.IsRunning() {
				return m, nil
			}
			if source, ok := m.source.(interface{ RestartWorkflow(string) error }); ok {
				return m, actionCmd(func() error { return source.RestartWorkflow(id) })
			}
			m.detail.err = errors.New("workflow restart is unavailable")
		}
		return m, nil
	}
	switch {
	case isKey(msg, "e"):
		if !m.source.Connected() {
			m.detail.err = errDaemonNotRunning
			return m, nil
		}
		if m.detail.ticket.IsRunning() {
			m.detail.err = errors.New("pause first and wait for the agent to stop before restarting the workflow")
			return m, nil
		}
		if m.detail.ticket.GraphDefinition != nil {
			m.detail.choosingEntry = true
		}
		return m, nil
	case isKey(msg, "ctrl+c"):
		return m, tea.Quit

	case isKey(msg, "esc", "q"):
		m.view = viewList
		return m, m.fetchTasksCmd()

	case isKey(msg, "p"):
		return m, actionCmd(func() error { return m.source.PauseTicket(id) })
	case isKey(msg, "r"):
		if isWaiting(m.detail.ticket) && !m.detail.ticket.GraphExecution.Wait.Disarmed {
			m.detail.err = errors.New("workflow is waiting; inspect diagnostics and release instructions in the ticket tab")
			return m, nil
		}
		return m, actionCmd(func() error { return m.source.RetryTicket(id) })
	case isKey(msg, "s"):
		if err := skipStageShortcutRefusal(m.detail.ticket); err != nil {
			m.detail.err = err
			return m, nil
		}
		return m, actionCmd(func() error { return m.source.SkipStage(id) })
	case isKey(msg, "a"):
		m.attachTarget = m.detail.ticket.ID
		return m, tea.Quit

	case isKey(msg, "g"):
		if m.detail.agentPending || !canChangeAgent(m.detail.ticket) {
			return m, nil
		}
		target := agentTarget{id: id, viewSeq: m.detailViewSeq}
		m.detail.agentPending = true
		m.detail.err = nil
		if len(m.detail.agents) == 0 {
			return m, m.fetchConfigForAgentCmd(target, m.detail.ticket)
		}
		return m, m.cycleAgentCmd(target, m.detail.agents, m.detail.ticket)

	default:
		var cmd tea.Cmd
		m.detail, cmd = m.detail.Update(msg)
		return m, cmd
	}
}

func (m model) handleCreateKey(msg tea.KeyMsg) (model, tea.Cmd) {
	switch {
	case isKey(msg, "ctrl+c"):
		return m, tea.Quit
	case m.create.pending:
		return m, nil
	case isKey(msg, "esc"):
		m.view = viewList
		return m, nil
	case isKey(msg, "enter"):
		if err := m.create.validate(); err != nil {
			m.create.err = err
			return m, nil
		}
		m.create.err = nil
		m.create.pending = true
		return m, m.createTaskCmd(m.create.request())
	default:
		var cmd tea.Cmd
		m.create, cmd = m.create.Update(msg)
		return m, cmd
	}
}

func (m model) View() string {
	if s := m.plugins.screen; s != nil {
		return s.render(m.width, m.height, m.plugins.lastID)
	}
	switch m.view {
	case viewDetail:
		return m.detail.View()
	case viewCreate:
		return m.create.View()
	case viewList:
		return m.list.View()
	}
	return m.list.View()
}

// Commands

func (m model) fetchTasksCmd() tea.Cmd {
	// Init receives a model copy; only Update can install snapshot protection.
	return func() tea.Msg { return fetchTicketsMsg{} }
}

func (m model) startListRefresh() (model, tea.Cmd) {
	if m.listFlight {
		m.listAgain = true
		return m, nil
	}
	m.listFlight = true
	m.listObsolete = false
	m.listRetry = false
	m.listTouched = make(map[string]bool)
	src := m.source
	return m, func() tea.Msg {
		tickets, running, err := src.FetchTickets()
		return ticketsRefreshedMsg{tickets: tickets, running: running, err: err}
	}
}

func (m model) finishListRefresh(msg ticketsRefreshedMsg) (model, tea.Cmd) {
	m.listFlight = false
	if m.listObsolete {
		m.listAgain = false
		m.listTouched = nil
		return m.startListRefresh()
	}
	m.listRetry = msg.err != nil
	if msg.err != nil {
		m.list.err = msg.err
	} else {
		// Events received during the request outrank the snapshot, including deletions.
		tickets := make([]web.TicketInfo, 0, len(msg.tickets))
		for _, info := range msg.tickets {
			if !m.listTouched[info.ID] {
				tickets = append(tickets, info)
			}
		}
		for _, info := range m.list.tickets {
			if m.listTouched[info.ID] {
				tickets = append(tickets, info)
			}
		}
		m.list.setTickets(tickets, msg.running)
		if len(m.listTouched) > 0 {
			m.countRunning()
		}
		m.list.connected = m.source.Connected()
		m.list.err = nil
		if m.view == viewDetail && !slices.ContainsFunc(m.list.tickets, func(info web.TicketInfo) bool {
			return info.ID == m.detail.ticket.ID
		}) {
			m.view = viewList
			m.refreshSeq++
			m.detailRetry = false
		}
	}
	m.listTouched = nil
	if m.listAgain {
		m.listAgain = false
		return m.startListRefresh()
	}
	return m, nil
}

func (m model) fetchTaskCmd(id string) tea.Cmd {
	src := m.source
	return func() tea.Msg {
		info, err := src.FetchTask(id)
		if err != nil {
			return errMsg{err: err}
		}
		return taskDetailMsg(info)
	}
}

func (m model) refreshTaskCmd(id string, seq int) tea.Cmd {
	src := m.source
	return func() tea.Msg {
		info, err := src.FetchTask(id)
		return taskRefreshedMsg{info: info, seq: seq, err: err}
	}
}

func (m *model) startLogsFetch() tea.Cmd {
	target := m.detail.selectedLogTarget()
	if target.condition {
		m.conditionLogsSeq++
		m.conditionLogsPending = true
	}
	return m.fetchLogsCmd(m.detail.ticket.ID, target)
}

func (m model) fetchLogsCmd(id string, target logTarget) tea.Cmd {
	src := m.source
	return func() tea.Msg {
		var content string
		var err error
		if target.graph && !target.condition {
			reader, ok := src.(interface {
				FetchRunLogs(string, string, int) (string, error)
			})
			if !ok {
				return errMsg{err: errors.New("per-visit logs are unavailable")}
			}
			content, err = reader.FetchRunLogs(id, target.stage, target.run)
		} else {
			content, err = src.FetchLogs(id, target.stage)
		}
		if err != nil {
			if !target.condition {
				return errMsg{err: err}
			}
			content = err.Error()
		}
		return logsMsg{content: content, id: id, target: target, seq: m.conditionLogsSeq}
	}
}

func (m model) fetchCustomStatusesCmd() tea.Cmd {
	src := m.source
	if !src.Connected() {
		return func() tea.Msg {
			return customStatusesMsg{}
		}
	}
	return func() tea.Msg {
		cfg, err := src.FetchConfig()
		if err != nil {
			return errMsg{err: err}
		}
		return customStatusesMsg{statuses: cfg.CustomStatuses}
	}
}

func (m model) fetchConfigCmd() tea.Cmd {
	src := m.source
	return func() tea.Msg {
		cfg, err := src.FetchConfig()
		return configMsg{config: cfg, err: err}
	}
}

func (m model) createTaskCmd(req web.CreateTicketRequest) tea.Cmd {
	src := m.source
	return func() tea.Msg {
		_, err := src.CreateTicket(req)
		return ticketCreatedMsg{err: err}
	}
}

func skipStageShortcutRefusal(t web.TicketInfo) error {
	if isGraph(t) {
		if graphStageChangeNeedsPause(t) {
			return errors.New("pause first. Wait for execution to stop, then use kontora skip or kontora set-stage in the CLI")
		}
		return errors.New("wait for execution to stop. Use kontora view to list graph nodes, then kontora skip or kontora set-stage in the CLI")
	}
	if t.IsRunning() {
		return errors.New("pause first and wait for the agent to stop before changing stages")
	}
	return nil
}

func (m model) openDetail(info web.TicketInfo) (model, tea.Cmd) {
	m.detailViewSeq++
	m.detail = newDetailModel(info, m.width, m.height)
	m.detail.readOnly = !m.source.Connected()
	m.detail.diagnostic = m.source.Diagnostic()
	m.detail.attachable = m.source.AttachmentAvailable()
	m.view = viewDetail
	m.detailRetry = false
	// This body is newer than anything a refresh in flight can carry.
	m.refreshSeq++
	if isGraph(info) && len(m.detail.logTargets) == 0 {
		return m, nil
	}
	cmd := m.startLogsFetch()
	return m, cmd
}

func (m *model) updateDetailTicket(info web.TicketInfo) tea.Cmd {
	if !m.detail.setTicket(info) {
		return nil
	}
	if m.detail.tab == tabLogs {
		return m.startLogsFetch()
	}
	m.conditionLogsSeq++
	m.conditionLogsPending = false
	return nil
}

func (m model) handleTaskRefreshed(msg taskRefreshedMsg) (model, tea.Cmd) {
	// HTTP responses can finish out of order or after another ticket opens.
	if msg.seq != m.refreshSeq || m.view != viewDetail {
		return m, nil
	}
	if msg.err != nil {
		m.detail.err = msg.err
		m.detailRetry = true
		return m, nil
	}
	if m.detail.ticket.ID != msg.info.ID {
		return m, nil
	}
	m.detail.err = nil
	m.detailRetry = false
	if msg.info.Status == string(ticket.StatusArchived) {
		m.view = viewList
		return m, nil
	}
	cmd := m.updateDetailTicket(msg.info)
	return m, cmd
}

func (m model) handleTaskUpdated(ev web.TicketEvent) (model, tea.Cmd) {
	if ev.Type == remote.SSEConnected {
		if m.listFlight {
			m.listObsolete = true
		}
		var listCmd, detailCmd tea.Cmd
		m, listCmd = m.startListRefresh()
		if m.view == viewDetail {
			m.refreshSeq++
			m.detailRetry = false
			detailCmd = m.refreshTaskCmd(m.detail.ticket.ID, m.refreshSeq)
		}
		return m, tea.Batch(listCmd, detailCmd)
	}
	if ev.Ticket.Source != "" || ev.Ticket.ID == "" || (ev.Type != "ticket_updated" && ev.Type != "ticket_deleted") {
		return m, nil
	}
	if m.listFlight {
		m.listTouched[ev.Ticket.ID] = true
	}
	if ev.Type == "ticket_deleted" {
		m.list.tickets = slices.DeleteFunc(m.list.tickets, func(info web.TicketInfo) bool {
			return info.ID == ev.Ticket.ID
		})
		m.list.applyFilter()
		if m.view == viewDetail && m.detail.ticket.ID == ev.Ticket.ID {
			m.view = viewList
			m.refreshSeq++
			m.detailRetry = false
		}
		m.countRunning()
		return m, nil
	}
	m.list.updateTicket(ev.Ticket)
	var cmd tea.Cmd
	if m.view == viewDetail && m.detail.ticket.ID == ev.Ticket.ID {
		// An archived ticket is no longer actionable; return to the board.
		if ev.Ticket.Status == string(ticket.StatusArchived) {
			m.view = viewList
			m.refreshSeq++
			m.detailRetry = false
		} else {
			// The event carries every header field but no body, so it is
			// applied over the body on screen: waiting for the refetch would
			// leave the header stale for a round trip, and until the next
			// event if that fetch fails. The refetch is still needed for
			// notes appended mid-run, which live in the body.
			info := ev.Ticket
			info.Body = m.detail.ticket.Body
			logCmd := m.updateDetailTicket(info)
			m.refreshSeq++
			m.detailRetry = false
			cmd = tea.Batch(m.refreshTaskCmd(ev.Ticket.ID, m.refreshSeq), logCmd)
		}
	}
	m.countRunning()
	return m, cmd
}

func (m *model) countRunning() {
	m.list.running = 0
	for _, info := range m.list.tickets {
		if info.Kontora && info.Source == "" && info.IsRunning() {
			m.list.running++
		}
	}
}

func canChangeAgent(info web.TicketInfo) bool {
	if info.IsRunning() {
		return false
	}
	switch ticket.Status(info.Status) {
	case ticket.StatusInProgress, ticket.StatusDone, ticket.StatusCancelled,
		ticket.StatusArchived, ticket.StatusLegacyClosed:
		return false
	case ticket.StatusOpen, ticket.StatusTodo, ticket.StatusPaused, ticket.StatusHumanReview:
		return true
	}
	// Keep allowing agent changes for unrecognized statuses.
	return true
}

func (m model) agentTargetCurrent(target agentTarget) bool {
	return m.view == viewDetail && m.detailViewSeq == target.viewSeq && m.detail.ticket.ID == target.id
}

func (m model) handleAgentConfig(msg agentConfigMsg) (model, tea.Cmd) {
	current := m.agentTargetCurrent(msg.target)
	selected := msg.selected
	if current {
		selected = m.detail.ticket
	} else if i := slices.IndexFunc(m.list.tickets, func(t web.TicketInfo) bool { return t.ID == msg.target.id }); i >= 0 {
		selected = m.list.tickets[i]
	}
	if msg.err != nil || !canChangeAgent(selected) {
		if current {
			m.detail.agentPending = false
			m.detail.err = msg.err
		}
		return m, nil
	}
	agents := append([]string{""}, msg.agents...)
	if current {
		m.detail.agents = agents
	}
	return m, m.cycleAgentCmd(msg.target, agents, selected)
}

func (m model) handleAgentUpdated(msg agentUpdatedMsg) (model, tea.Cmd) {
	var detailCmd tea.Cmd
	if m.agentTargetCurrent(msg.target) {
		m.detail.agentPending = false
		m.detail.err = msg.err
		if msg.err == nil && msg.ticket.ID == msg.target.id {
			detailCmd = m.updateDetailTicket(msg.ticket)
		}
	}
	if msg.err != nil {
		return m, nil
	}
	return m, tea.Batch(detailCmd, m.fetchTasksCmd())
}

func (m model) fetchConfigForAgentCmd(target agentTarget, selected web.TicketInfo) tea.Cmd {
	src := m.source
	return func() tea.Msg {
		cfg, err := src.FetchConfig()
		return agentConfigMsg{target: target, selected: selected, agents: cfg.Agents, err: err}
	}
}

func (m model) cycleAgentCmd(target agentTarget, agents []string, selected web.TicketInfo) tea.Cmd {
	idx := 0
	if selected.AgentOverride {
		idx = max(0, slices.Index(agents, cmp.Or(selected.SavedAgent, selected.Agent)))
	}
	agent := agents[(idx+1)%len(agents)]
	src := m.source
	return func() tea.Msg {
		err := src.UpdateTicket(target.id, web.UpdateTicketRequest{Agent: &agent})
		if err != nil {
			return agentUpdatedMsg{target: target, err: err}
		}
		info, err := src.FetchTask(target.id)
		return agentUpdatedMsg{target: target, ticket: info, err: err}
	}
}

func actionCmd(fn func() error) tea.Cmd {
	return func() tea.Msg {
		return actionResultMsg{err: fn()}
	}
}

func tickCmd() tea.Cmd {
	return tea.Tick(2*time.Second, func(time.Time) tea.Msg {
		return tickMsg{}
	})
}
