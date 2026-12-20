// x-html mounts constants only. Token paints and recorded rows update their own
// Alpine bindings, without replacing the transcript host or composer.
const ASSISTANT_CONTEXT = `
<div x-show="assistantView === 'thread' && !companionThread() && assistantContext.length" x-cloak class="assistant-context flex items-center gap-1.5 px-3 py-1.5 shrink-0 border-b border-surface-700 overflow-x-auto">
  <span class="font-mono text-[10px] text-surface-600 shrink-0">Context</span>
  <template x-for="chip in assistantContext" :key="chip.key">
    <span class="font-mono text-[10.5px] px-1.5 py-0.5 rounded bg-surface-850 border border-edge-input text-tx-3 whitespace-nowrap" x-text="chip.label"></span>
  </template>
</div>`;

const ASSISTANT_HISTORY = `
<template x-if="!assistantVisibleThreads().length">
  <p class="font-mono text-[11.5px] text-surface-600 p-3 m-0">No chats yet.</p>
</template>
<template x-for="t in assistantVisibleThreads()" :key="t.id">
  <div class="flex items-center gap-2 px-2.5 py-2 rounded hover:bg-surface-900 transition-colors">
    <button type="button" @click="assistantSelectThread(t.id)" class="flex-1 min-w-0 text-left">
      <span class="block text-[12.5px] text-tx-2 truncate" x-text="t.title"></span>
      <span class="block font-mono text-[10.5px] text-surface-600 truncate" x-text="t.turns + (t.turns === 1 ? ' turn' : ' turns') + (t.writes ? ', ' + t.writes + ' changes' : '') + (!isMobile && t.unread ? ', ' + t.unread + ' unread' : '')"></span>
    </button>
    <button type="button" @click="assistantDeleteThread(t.id)" class="assistant-history-delete shrink-0 rounded text-surface-600 hover:text-err flex items-center justify-center" :aria-label="'Delete ' + t.title">Delete</button>
  </div>
</template>`;

const ASSISTANT_APPROVAL_ACTIONS = `
<div class="flex items-center gap-2">
  <button type="button" id="assistant-approve" @click="resolveAssistantGate(true)" class="font-mono text-[11.5px] h-[26px] px-3 rounded-[6px] bg-accent text-accent-fg hover:bg-accent-bright transition-colors">Approve</button>
  <button type="button" id="assistant-skip" @click="resolveAssistantGate(false)" class="font-mono text-[11.5px] h-[26px] px-3 rounded-[6px] bg-surface-850 border border-edge-input text-tx-3 hover:text-tx-2 transition-colors">Skip</button>
</div>`;

const MOBILE_ASSISTANT_PROPOSAL = `
<template x-if="assistantGate">
  <section id="assistant-proposal" class="mobile-assistant-proposal" aria-labelledby="assistant-proposal-title" x-data="{ get proposal() { return mobileAssistantProposal() } }">
    <h2 id="assistant-proposal-title" x-text="assistantGate.kind === 'write' ? 'Proposed change' : assistantGate.kind === 'delete' ? 'Proposed deletion' : 'Unclassified call'"></h2>
    <template x-if="proposal.ticket">
      <p class="mobile-assistant-proposal-summary"><span x-text="proposal.ticket"></span> → <strong x-text="proposal.status"></strong></p>
    </template>
    <p x-show="!proposal.ticket" class="mobile-assistant-proposal-summary" x-text="proposal.text"></p>
    <details x-show="assistantGate.arg">
      <summary>Details</summary>
      <p x-text="assistantGate.tool"></p>
      <code x-text="assistantGate.arg"></code>
    </details>
    <div class="mobile-assistant-proposal-actions" role="group" aria-label="Pending approval">
      <button type="button" id="assistant-skip" @click="resolveAssistantGate(false)">Skip</button>
      <button type="button" id="assistant-approve" @click="resolveAssistantGate(true)">Approve</button>
    </div>
  </section>
</template>`;

const BOT_RUN_CARD = `
<template x-if="row.run || row.context">
  <a class="bot-chat-run-card"
     x-data="{
       get runRef() { return row.context || { automation_id: row.run.automation_id, run: row.run.n } },
       get runExcerpt() { return row.run ? row.run.result || (typeof row.run.question === 'string' ? row.run.question : '') : botsFindRun(this.runRef)?.result }
     }"
     :href="botsHash(botsId, { run: runRef })" @click.prevent="botsOpen(botsId, { run: runRef })">
    <span class="bot-chat-run-head">
      <span class="pipe-tag" data-pipe-color="cyan" x-text="'Run #' + runRef.run"></span>
      <span class="bot-chat-run-name" x-text="row.run ? row.run.name || row.run.automation_id : assistantBotRunName(runRef)"></span>
      <span class="bot-chat-run-note" x-show="!row.run || row.run.question" :data-question="row.run?.question ? '' : null" x-text="row.run ? 'has a question' : (row.context.question ? 'answering its question' : 'asking about this run')"></span>
      <span class="bot-chat-run-go" aria-hidden="true">run ›</span>
    </span>
    <span class="bot-chat-run-result" x-show="runExcerpt" x-text="runExcerpt"></span>
  </a>
</template>`;

// Phone CSS groups consecutive tools with sibling selectors. At a page break,
// the two inert templates stand in for the tools on the adjacent pages.
const assistantTranscript = (mobile = false, bot = false) => `
<div x-show="assistantReadError" x-cloak role="status" class="font-mono text-[11px] text-warn">
  <span x-text="'Transcript updates unavailable. ' + assistantReadError"></span>
  <button type="button" x-show="assistantReadRetryable && assistantReadRetries > 4" @click="assistantRetryActivity()" class="underline">Retry</button>
</div>
${bot ? '' : '<div x-show="companionThread()" x-html="companionEvidenceMarkup"></div>'}
<template x-if="${bot ? '!assistantThreadRows().length' : '!assistantMessages.length && !assistantEvents.length'}">
  <div class="${bot ? 'bot-chat-empty' : 'm-auto max-w-[300px] text-center flex flex-col gap-2'}">
    ${bot ? `
    <span class="bot-tile bot-tile-preview" :data-pipe-color="botsIdentityHue(botsId)" x-text="botsMonogram(assistantBotName())" aria-hidden="true"></span>
    <p x-text="'This is your one conversation with ' + assistantBotName() + '. It keeps everything you tell it, in order.'"></p>
    <p>Answers to run questions and “Ask about this run” land here too.</p>` : `
    <p class="text-[13px] text-tx-2 m-0" x-text="companionThread() ? 'Ask about the captured records.' : 'Ask about the board.'"></p>
    <p x-show="companionThread()" class="companion-note">Explanations use recorded evidence. The companion cannot run commands or change tickets.</p>
    <p x-show="!companionThread()" class="text-[11.5px] leading-[1.6] text-surface-600 m-0">Ask what is running, why a ticket is stuck, or what the last run changed. Writes use the same API as the CLI.</p>
    <template x-if="assistantEnabled() && !companionThread() && !assistantSecondaryContext()">
      <p class="text-[11.5px] leading-[1.6] text-surface-600 m-0">What does Worker limit do, and what is mine set to?</p>
    </template>`}
  </div>
</template>
<template x-for="page in assistantThreadPages()" :key="page.key">
  <div class="flex flex-col min-w-0 shrink-0" style="gap:inherit" x-data="assistantPage($el)"
       x-effect="watchPage(page.virtual && page.key !== _assistantJumpPage)"
       :style="spacer ? { height: spacer + 'px' } : {}">
<template x-for="row in assistantThreadRows()" :key="row.key" ${mobile ? `:class="{ 'mobile-assistant-tool': page.beforeTool }"` : ''}>
  <div ${bot ? 'class="bot-chat-row" x-show="row.event?.kind !== \'model\'"' : `:class="${mobile ? "row.msg ? 'mobile-assistant-bubble' : row.event?.kind === 'tool' ? 'mobile-assistant-tool' : 'min-w-0'" : "row.msg ? 'assistant-user-bubble' : 'min-w-0'"}"`}>
    ${bot ? '<template x-if="row.day"><div class="bot-chat-day" x-text="assistantBotDayLabel(row.day)"></div></template>' : ''}
    <template x-if="row.key === assistantNewDivider?.key">
      <div class="chat-new-divider" data-assistant-new-divider x-text="assistantNewDivider?.count + ' new'"></div>
    </template>
    ${bot ? BOT_RUN_CARD : ''}
    <template x-if="row.msg">
      ${bot ? `<div class="bot-chat-user" :data-bot-turn="row.msg.n" :class="{ 'is-highlighted': Number(botsChatHighlight) === row.msg.n }">
        <span class="bot-chat-turn" x-text="'turn ' + row.msg.n"></span>
        <div class="bot-chat-bubble">` : '<div>'}
        <span class="${bot ? 'bot-chat-user-text' : 'block text-[12.5px] leading-[1.5] text-tx whitespace-pre-wrap'}" x-text="row.msg.text"></span>
        <span x-show="row.msg.error" class="block font-mono text-[10.5px] text-err mt-1" x-text="row.msg.error"></span>
      ${bot ? '</div>' : ''}</div>
    </template>
    <template x-if="row.event">
      <div class="min-w-0">
        <template x-if="row.event.kind === 'text'">
          <div class="ticket-prose prose-assistant min-w-0 text-[12.5px]" x-effect="setProse($el, row.event.text)"></div>
        </template>
        <template x-if="row.event.kind === 'model'">
          <div class="font-mono text-[10.5px] text-surface-600" x-text="row.event.model"></div>
        </template>
        <template x-if="row.event.kind === 'tool'">
          <div class="assistant-tool-row rounded-[7px] border border-edge-input bg-surface-900">
            ${bot ? '<div class="bot-chat-tool-line">' : ''}
            <button type="button" @click="toggleAssistantTool(row.event, row.index)" class="w-full flex items-center gap-2 px-2 py-1 text-left min-w-0" :aria-expanded="assistantToolExpanded(row.event, row.index) ? 'true' : 'false'">
              <span class="font-mono text-[10.5px] shrink-0" aria-hidden="true"
                    :class="{ Failed: 'text-err', Succeeded: 'text-ok' }[assistantToolOutcome(row.event)] || 'text-tx-3'"
                    x-text="{ Failed: '✗', Succeeded: '${mobile ? '✓' : '▸'}', 'Outcome unknown': '?' }[assistantToolOutcome(row.event)] || '-'"></span>
              <span class="sr-only" x-text="assistantToolOutcome(row.event)"></span>
              <span class="font-mono text-[11px] text-tx-3 shrink-0${bot ? ' bot-chat-tool-name' : mobile ? '' : ' assistant-tool-name'}" ${mobile ? '' : ':title="row.event.tool"'} x-text="row.event.tool"></span>
              <span class="font-mono text-[11px] text-surface-600 truncate min-w-0" x-text="row.event.arg"></span>
              ${bot ? '' : '<span class="font-mono text-[10px] text-tx-faint shrink-0 ml-auto" x-text="assistantEventTime(row.event)"></span>'}
              <template x-if="assistantToolOutcome(row.event) === 'No result recorded'">
                <span class="assistant-tool-status" aria-hidden="true">No result recorded</span>
              </template>
            </button>
            ${bot ? `
              <template x-for="result in [assistantBotToolResult(row)].filter(Boolean)" :key="result.href">
                <a class="bot-chat-tool-result" :href="result.href" @click.prevent="assistantBotOpenToolResult(result)" x-text="result.label + ' ›'"></a>
              </template>
              <span class="bot-chat-tool-time" x-text="assistantEventTime(row.event).slice(0, 5)"></span>
            </div>` : ''}
            <template x-if="assistantToolExpanded(row.event, row.index)">
              <div class="px-2 pb-1.5">
                <pre class="font-mono text-[10.5px] leading-[1.5] text-tx-3 whitespace-pre-wrap m-0 max-h-[240px] overflow-y-auto" x-text="row.event.result || row.event.summary"></pre>
              </div>
            </template>
          </div>
        </template>
      </div>
    </template>
  </div>
</template>
    ${mobile ? `<template :class="{ 'mobile-assistant-tool': page.afterTool }"></template>` : ''}
  </div>
</template>
<!-- Streaming text stays outside the recorded-row loop. -->
<template x-if="assistantPartial">
  <div id="assistant-partial" class="min-w-0 text-[12.5px] leading-[1.6] text-tx-2 whitespace-pre-wrap"><span x-text="assistantPartial"></span><span x-show="assistantPartialTyping" class="kblink" aria-hidden="true">▋</span></div>
</template>
<template x-if="assistantPartialTool">
  <div id="assistant-partial-tool" class="flex items-center gap-2 font-mono text-[11px] text-surface-600"><span class="shrink-0">▸</span><span x-text="assistantPartialTool"></span></div>
</template>
<template x-if="assistantStreaming && !assistantGate">
  <div class="flex items-center gap-2 font-mono text-[11px] text-surface-600" aria-live="polite"><span x-text="${bot ? "assistantBotName() + ' is working'" : 'assistantWorkingLabel()'}"></span>${mobile ? '' : '<span class="kblink" aria-hidden="true">▋</span>'}</div>
</template>
${mobile ? MOBILE_ASSISTANT_PROPOSAL : `
<template x-if="assistantGate">
  <div id="assistant-proposal" tabindex="-1" class="rounded-[9px] border border-warn/60 bg-surface-900 p-2.5 flex flex-col gap-2">
    <div class="flex items-baseline gap-2 min-w-0">
      <span class="font-mono text-[10px] text-warn shrink-0" x-text="assistantApprovalLabel()"></span>
      <span class="font-mono text-[11px] text-tx-3 break-words min-w-0" x-text="assistantGate.tool"></span>
    </div>
    <code class="font-mono text-[11px] leading-[1.5] text-tx-2 bg-surface-850 border border-edge-input rounded px-2 py-1.5 break-words" x-text="assistantGate.arg"></code>
    ${ASSISTANT_APPROVAL_ACTIONS}
  </div>
</template>`}`;

const ASSISTANT_CONFIGURE = `
<template x-if="!assistantEnabled() && !companionThread() && assistantView === 'thread'">
  <div id="assistant-configure" class="shrink-0 border-t border-surface-700 p-3 flex flex-col gap-2">
    <p class="text-[12px] leading-[1.55] text-tx-3 m-0" x-text="assistantAgent ? assistantAgent.hint : 'Loading…'"></p>
    <p class="text-[11.5px] leading-[1.55] text-surface-600 m-0">Choose a configured Claude or Pi agent. Each chat uses one agent session.</p>
    <code class="font-mono text-[11px] leading-[1.55] text-tx-2 bg-surface-850 border border-edge-input rounded-[7px] px-2.5 py-2 whitespace-pre">assistant:
  agent: claude
  autonomy: ask</code>
    <button type="button" @click="gotoView('settings')" class="self-start font-mono text-[11.5px] h-[26px] px-3 rounded-[6px] bg-surface-850 border border-edge-input text-tx-3 hover:text-tx-2">Open settings</button>
  </div>
</template>`;

const ASSISTANT_SUGGESTIONS = `
    <div x-show="assistantMenu" x-cloak id="assistant-menu" class="assistant-suggestions absolute left-2 right-2 bottom-full mb-1 max-h-[220px] overflow-y-auto rounded-[9px] border border-surface-700 bg-surface-850 py-1" role="listbox" aria-label="Composer suggestions">
      <template x-for="(row, ri) in (assistantMenu ? assistantMenu.rows : [])" :key="row.id">
        <button type="button" @click="acceptAssistantMenu(row)" role="option" :id="assistantComposerID('suggestion-' + ri)" :aria-selected="assistantMenu && ri === assistantMenu.index ? 'true' : 'false'" class="w-full flex items-baseline gap-2 px-2.5 py-1 text-left min-w-0" :class="assistantMenu && ri === assistantMenu.index ? 'bg-surface-800' : ''">
          <span class="font-mono text-[11.5px] text-tx-2 shrink-0" x-text="row.label"></span>
          <span class="text-[11px] text-surface-600 truncate min-w-0" x-text="row.sub"></span>
        </button>
      </template>
    </div>`;

const ASSISTANT_INPUT = `id="assistant-input" x-model="assistantDraft" @input="assistantDraftChanged()" @keydown="assistantComposerKey($event)" @compositionstart="assistantCompositionStart()" @compositionend="assistantCompositionEnd()" @blur="assistantCompositionReset()" aria-label="Message the assistant" role="combobox" aria-multiline="true" :aria-controls="assistantComposerID('menu')" :aria-expanded="!!assistantMenu" :aria-activedescendant="assistantMenu ? assistantComposerID('suggestion-' + assistantMenu.index) : null" aria-autocomplete="list"`;
const BOT_COMPOSER_CONTEXT = `
<template x-if="botsChatContext?.context">
  <div class="bot-chat-context-bar">
    <span class="bot-chat-context-chip" data-pipe-color="cyan">
      <a :href="botsHash(botsId, { run: botsChatContext?.context })" @click.prevent="botsOpen(botsId, { run: botsChatContext?.context })" x-text="'about ' + assistantBotRunTitle(botsChatContext?.context)"></a>
      <button type="button" aria-label="Remove run context" :disabled="assistantSending" @click="assistantBotRemoveContext()">×</button>
    </span>
    <span class="bot-chat-saved-answer" x-show="assistantBotSavedAnswer()" id="assistant-saved-answer">your saved answer · Send submits it; the run will not restart</span>
  </div>
</template>`;

const assistantComposer = (bot = false) => `
<!-- Composer -->
<template x-if="(assistantEnabled() || companionThread()) && assistantView === 'thread' && assistantThreadVisible()">
  <div class="${bot ? 'bot-chat-composer' : 'assistant-composer shrink-0 border-t border-surface-700 p-2 relative'}" @keydown.escape="if (assistantMenu || assistantAutonomyOpen) { $event.preventDefault(); $event.stopPropagation(); assistantMenu = null; assistantAutonomyOpen = false; }">
    ${ASSISTANT_SUGGESTIONS}
    ${bot ? BOT_COMPOSER_CONTEXT : ''}
    <textarea ${bot ? ASSISTANT_INPUT.replace('Message the assistant', 'Message the bot') : ASSISTANT_INPUT} rows="2" ${bot ? `:readonly="assistantBotSavedAnswer()" :aria-describedby="assistantBotSavedAnswer() && botsChatContext ? assistantComposerID('saved-answer') : null" :placeholder="'Message ' + assistantBotName() + '…'" class="bot-chat-input"` : 'placeholder="Ask about the board. / for commands, @ for a ticket" class="w-full resize-none rounded-[8px] bg-surface-900 border border-edge-input px-2.5 py-2 text-[12.5px] leading-[1.5] text-tx placeholder:text-surface-600 outline-hidden focus:border-edge-hover transition-colors"'}></textarea>
    <div class="assistant-composer-actions flex items-center gap-2 mt-1.5">
      <div class="relative">
        <span x-show="companionThread()" class="companion-note">Observation only</span>
        <button type="button" id="assistant-autonomy" x-show="!companionThread()" @click="assistantAutonomyOpen = !assistantAutonomyOpen" class="font-mono text-[11px] h-[24px] px-2 rounded-[6px] bg-surface-900 border border-edge-input text-tx-3 hover:text-tx-2 flex items-center gap-1.5" :aria-expanded="assistantAutonomyOpen ? 'true' : 'false'" x-text="assistantAutonomyLabel()"></button>
        <div x-show="assistantAutonomyOpen" x-cloak @click.outside="assistantAutonomyOpen = false" class="assistant-autonomy-menu absolute left-0 bottom-full mb-1 w-[220px] rounded-[9px] border border-surface-700 bg-surface-850 py-1 z-10">
          <template x-for="mode in assistantAutonomies()" :key="mode.key">
            <button type="button" @click="setAssistantAutonomy(mode.key)" class="w-full text-left px-2.5 py-1.5 hover:bg-surface-800 transition-colors" :class="assistantEffectiveAutonomy() === mode.key ? 'bg-surface-800' : ''">
              <span class="block font-mono text-[11.5px] text-tx-2" x-text="mode.label"></span>
              <span class="block text-[10.5px] leading-[1.4] text-surface-600" x-text="mode.hint"></span>
            </button>
          </template>
        </div>
      </div>
      <span class="assistant-agent font-mono text-[10px] text-tx-faint truncate min-w-0" x-text="${bot ? `assistantAgent.agent + ' · ⏎ send · ⇧⏎ newline'` : `assistantAgent ? assistantAgent.agent : ''`}"></span>
      <button type="button" x-show="assistantStreaming" @click="stopAssistantTurn()" class="ml-auto font-mono text-[11px] h-[24px] px-2.5 rounded-[6px] bg-surface-900 border border-edge-input text-tx-3 hover:text-err">Stop</button>
      <button type="button" id="assistant-send" x-show="!assistantStreaming" @click="sendAssistantMessage()" :disabled="assistantSending || !assistantDraft.trim() || (companionThread() ? !companionCanAsk() : assistantSecondaryContext())" class="ml-auto font-mono text-[11.5px] h-[24px] px-3 rounded-[6px] bg-accent text-accent-fg hover:bg-accent-bright disabled:opacity-40">Send</button>
    </div>
  </div>
</template>`;

const ASSISTANT_COMPOSER = assistantComposer();
const MOBILE_ASSISTANT_COMPOSER = `
<template x-if="(assistantEnabled() || companionThread()) && assistantView === 'thread' && assistantThreadVisible()">
  <div class="mobile-assistant-compose">
    ${ASSISTANT_SUGGESTIONS}
    <label class="mobile-assistant-pill">
      <textarea ${ASSISTANT_INPUT} rows="1" :placeholder="mobileAssistantContext && !companionThread() ? 'Ask about ' + mobileAssistantContext.id : 'Ask about the board'" aria-describedby="assistant-hint"></textarea>
      <span id="assistant-hint" x-text="mobileAssistantComposerHint()"></span>
    </label>
    <button type="button" id="assistant-send" x-show="!assistantStreaming" @click="sendAssistantMessage()" :disabled="assistantSending || !assistantDraft.trim() || (companionThread() ? !companionCanAsk() : assistantSecondaryContext())" class="mobile-assistant-send" aria-label="Send">
      <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 19V5m-6 6 6-6 6 6"/></svg>
    </button>
    <button type="button" x-show="assistantStreaming" @click="stopAssistantTurn()" class="mobile-assistant-stop">Stop</button>
  </div>
</template>`;

// Keep desktop selectors stable. The mobile page mounts a separate copy of
// each shared fragment; rewrite both the IDs and their static references.
const pageIDs = markup => markup.replace(/((?:id|aria-describedby|aria-labelledby)="assistant-)/g, '$1page-');
const botIDs = markup => markup.replace(/((?:id|aria-describedby|aria-labelledby)=")assistant-/g, '$1bot-assistant-');

const BOT_ASSISTANT_TRANSCRIPT = botIDs(assistantTranscript(false, true));
const BOT_ASSISTANT_COMPOSER = botIDs(assistantComposer(true));

const botAssistantBody = (floating = false) => {
  const markup = `
  <div id="bot-assistant-thread" class="bot-chat-scroll" role="region" aria-label="Bot chat transcript" tabindex="0" ${floating ? '' : 'x-data="assistantPageScrollOwner()"'} @scroll.passive="assistantThreadScrolled()">
    <div class="bot-chat-transcript" data-assistant-transcript>
      <button type="button" class="bot-chat-earlier" x-show="assistantHiddenRows()" @click="assistantLoadEarlier()">Load earlier messages</button>
      ${BOT_ASSISTANT_TRANSCRIPT}
    </div>
  </div>
  <div class="bot-chat-compose-panel">
    <p x-show="assistantError" class="bot-chat-error" role="alert" x-text="assistantError"></p>
    ${BOT_ASSISTANT_COMPOSER}
  </div>`;
  return floating ? markup.replace(/((?:id|aria-describedby|aria-labelledby)=")bot-assistant-/g, '$1floating-bot-assistant-') : markup;
};

export const assistantFloatingBotMarkup = `
<p x-show="assistantFloatingBotLoading" class="assistant-floating-bot-status" role="status">Loading chat…</p>
<p x-show="assistantFloatingBotError" class="assistant-floating-bot-status text-err" role="status">
  <span x-text="assistantFloatingBotError"></span>
  <button type="button" @click="assistantMountFloatingBot()" class="text-accent underline">Retry</button>
</p>
<template x-if="!assistantFloatingBotLoading && !assistantFloatingBotError && assistantThread">
  <section class="bot-chat-main" aria-label="Bot chat">
    ${botAssistantBody(true)}
  </section>
</template>`;

export const assistantBotWorkspaceMarkup = `
<section class="bot-chat-main" aria-label="Bot chat">
  <header class="bot-chat-header" :class="{ 'is-mobile': isMobile }">
    <a class="bot-chat-back" x-show="isMobile" :href="botsHash(botsId, {})" @click.prevent="botsOpen(botsId)" aria-label="Back to bot">‹</a>
    <span class="bot-tile bot-tile-sm" :data-pipe-color="botsIdentityHue(botsId)" x-text="botsMonogram(assistantBotName())" aria-hidden="true"></span>
    <div class="bot-chat-identity">
      <a :href="botsHash(botsId, {})" @click.prevent="botsOpen(botsId)" x-text="assistantBotName()"></a>
      <span x-text="'one continuous chat · ' + assistantAgent.agent + ' · autonomy ' + assistantEffectiveAutonomy()"></span>
    </div>
  </header>
  ${botAssistantBody()}
</section>
<aside class="bot-chat-rail" aria-label="In this chat" x-show="!isMobile">
  <section class="bot-chat-summary">
    <h2>This chat</h2>
    <p class="bot-chat-count" x-text="assistantBotTurnCount() + (assistantBotTurnCount() === 1 ? ' turn' : ' turns') + ' · ' + assistantBotReceipts().length + (assistantBotReceipts().length === 1 ? ' change' : ' changes')"></p>
    <p x-text="assistantBotName() + ' keeps one conversation. Run follow-ups and answers are threaded in by date.'"></p>
  </section>
  <section>
    <h2>Changes made here</h2>
    <p x-show="!assistantBotReceipts().length">Nothing changed from chat yet.</p>
    <template x-for="change in assistantBotChanges()" :key="change.receipt.id">
      <a class="bot-chat-change" :href="botsHash(botsId, { chat: true, turn: change.turn })" @click.prevent="assistantBotOpenTurn(change.turn)">
        <span :title="change.receipt.action" x-text="change.receipt.action"></span>
        <span :title="change.target" x-text="change.target"></span>
        <span x-text="'turn ' + change.turn"></span>
      </a>
    </template>
  </section>
  <section x-show="assistantBotRunsDiscussed().length">
    <h2>Runs discussed</h2>
    <template x-for="run in assistantBotRunsDiscussed()" :key="botsRunKey(run)">
      <a class="bot-chat-discussed-run" :href="botsHash(botsId, { run })" @click.prevent="botsOpen(botsId, { run })" x-text="assistantBotRunTitle(run)"></a>
    </template>
  </section>
</aside>`;

export function kontoraAssistantMarkup() {
  return {
    assistantContextMarkup: ASSISTANT_CONTEXT,
    assistantHistoryMarkup: ASSISTANT_HISTORY,
    assistantTranscriptMarkup: assistantTranscript(),
    assistantConfigureMarkup: ASSISTANT_CONFIGURE,
    assistantComposerMarkup: ASSISTANT_COMPOSER,
    assistantPageTranscriptMarkup: pageIDs(assistantTranscript(true)),
    assistantPageConfigureMarkup: pageIDs(ASSISTANT_CONFIGURE),
    assistantPageComposerMarkup: pageIDs(MOBILE_ASSISTANT_COMPOSER),
    assistantBotTranscriptMarkup: BOT_ASSISTANT_TRANSCRIPT,
    assistantBotComposerMarkup: BOT_ASSISTANT_COMPOSER,
    assistantFloatingBotMarkup,
  };
}
