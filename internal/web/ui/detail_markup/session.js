export const DETAIL_SESSION_CONTROLS = `
  <button type="button" @click="toggleTerminalRW()" :aria-pressed="terminalRW" :disabled="!hasLiveTerminal(selectedTicket)"
          class="session-button"
          :class="terminalRW ? 'text-err bg-err/10 border-err/40' : ''"
          :data-tip-t="terminalRW ? 'Your typing goes to the agent. Click to go back to watching.' : 'Read-only. Click to type into the agent\\'s terminal.'">
    <svg x-show="terminalRW" width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M17 3a2.85 2.83 0 1 1 4 4L7.5 20.5 2 22l1.5-5.5Z"/></svg>
    <svg x-show="!terminalRW" width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M2 12s3-7 10-7 10 7 10 7-3 7-10 7-10-7-10-7Z"/><circle cx="12" cy="12" r="3"/></svg>
    <span x-text="terminalRW ? 'In control · hand back' : (sessionFocused() ? 'Take over' : 'Watching · take over')"></span>
  </button>
  <button type="button" class="session-button" x-show="!isSecondary(selectedTicket)" @click="copyCmd('kontora attach ' + selectedTicket?.id)"
          :title="'kontora attach ' + selectedTicket?.id"
          x-text="copiedCmd === 'kontora attach ' + selectedTicket?.id ? 'Copied' : 'Copy attach'"></button>
  <button type="button" class="session-button" @click="toggleLogFollow()" :aria-pressed="logFollow"
          :class="logFollow ? 'text-tx-2 border-edge-hover' : ''"
          data-tip-t="Scroll to the newest output when enabled">Follow output</button>`;
