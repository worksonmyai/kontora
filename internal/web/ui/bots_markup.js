export const BOT_QUESTION = `
<article class="bot-question" :class="q.answer && 'bot-question-answered'">
  <div x-show="!botsRun && !q.answer" class="bot-question-meta">
    <span class="bot-question-mark" aria-hidden="true">?</span>
    <a :href="botsHash(botsId, {run: q})" @click.prevent="botsOpen(botsId, {run: q})" x-text="botsSourceLabel(q)"></a>
    <span x-text="botsAge(q.at || botsFindRun(q)?.completed_at)"></span>
  </div>
  <span x-show="q.answer" class="bot-question-check" aria-hidden="true">✓</span>
  <p class="bot-question-text" x-text="q.text"></p>
  <template x-if="q.answer">
    <div class="flex flex-col gap-1.5">
      <p class="whitespace-pre-wrap break-words text-tx" x-text="q.answer"></p>
      <div class="flex flex-wrap items-center gap-x-3 gap-y-1 font-mono text-[11px]">
        <span :class="q.sent ? 'text-ok' : 'text-warn'" x-text="q.sent ? 'sent' : 'saved, not sent'"></span>
        <a x-show="!botsRun" :href="botsHash(botsId, {run: q})" @click.prevent="botsOpen(botsId, {run: q})" class="text-tx-3 hover:text-accent" x-text="botsSourceLabel(q)"></a>
        <template x-if="q.sent && q.turn"><a class="text-accent" :href="botsHash(botsId, {chat: true, turn: q.turn})" @click.prevent="botsOpen(botsId, {chat: true, turn: q.turn})" x-text="botsSourceLabel({turn: q.turn})"></a></template>
        <button x-show="!q.sent" type="button" @click="botsFollowup(q, q.answer)" :disabled="botsPending" class="text-accent">Open saved answer</button>
      </div>
    </div>
  </template>
  <template x-if="!q.answer && botsAnswerTarget !== botsRunKey(q)">
    <div class="flex flex-wrap gap-2">
      <button type="button" @click="botsAnswerOpen(q)" :disabled="botsPending" class="btn-accent">Answer</button>
      <a x-show="!botsRun" :href="botsHash(botsId, {run: q})" @click.prevent="botsOpen(botsId, {run: q})" class="btn-outline">Open run</a>
    </div>
  </template>
  <template x-if="!q.answer && botsAnswerTarget === botsRunKey(q)">
    <form @submit.prevent="botsFollowup(q, botsAnswer.trim())" class="flex flex-col gap-2">
      <label for="bots-answer" class="bot-field-label">Your answer</label>
      <textarea id="bots-answer" x-model="botsAnswer" required maxlength="32768" rows="3" class="bot-field" :disabled="botsPending"></textarea>
      <p class="text-xs text-tx-3">Saving opens a follow-up chat with your answer ready to send. The run will not restart.</p>
      <div class="flex flex-wrap gap-2">
        <button type="submit" :disabled="botsPending || !botsAnswer.trim()" class="btn-accent">Save answer and open chat</button>
        <button type="button" @click="botsAnswerTarget = null" :disabled="botsPending" class="btn-outline">Cancel</button>
      </div>
    </form>
  </template>
</article>`;

export const BOT_RECEIPTS = `
<ul>
  <template x-for="receipt in (botsRun ? botsRunReceipts(botsRun) : botsDetail?.receipts || [])" :key="receipt.id">
    <li class="bot-receipt">
      <span class="bot-action-label" x-text="receipt.action"></span>
      <template x-if="receipt.ticket_id">
        <a :href="'#/t/' + encodeURIComponent(receipt.ticket_id)" @click.prevent="navigateDestination({ view: 'board', ticketId: receipt.ticket_id })" class="font-mono text-accent" x-text="receipt.ticket_id"></a>
      </template>
      <span x-show="receipt.ticket_title" class="truncate text-tx-2" x-text="receipt.ticket_title"></span>
      <span class="font-mono text-[11px]" :class="receipt.outcome === 'committed' ? 'text-ok' : 'text-tx-3'" x-text="receipt.outcome"></span>
      <a x-show="!botsRun && botsSourceLabel(receipt.source)" :href="botsSourceHash(botsId, receipt.source)" @click.prevent="botsOpenSource(botsId, receipt.source)" class="font-mono text-[11px] text-accent" x-text="botsSourceLabel(receipt.source)"></a>
      <time class="ml-auto font-mono text-[10.5px] text-tx-4" :datetime="receipt.at" x-text="botsAge(receipt.at)"></time>
    </li>
  </template>
</ul>`;
