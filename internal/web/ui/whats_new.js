const seenKey = 'kontora.whatsNew.seenVersion';
const optOutKey = 'kontora.whatsNew.optOut';
const counts = ['zero', 'one', 'two', 'three', 'four', 'five', 'six', 'seven', 'eight', 'nine'];
const releaseDate = new Intl.DateTimeFormat('en-US', { month: 'short', day: 'numeric', timeZone: 'UTC' });

export function kontoraWhatsNew() {
  let checking = false;
  let recheck = false;

  async function read(app) {
    const current = () => !recheck && !app._appDestroyed && !app.needsAuth;
    try {
      if (!current() || localStorage.getItem(optOutKey) === 'true') return;
      const since = localStorage.getItem(seenKey) || '';
      const data = await app.ticketRead(signal => app.readTicketJSON(
        '/api/whats-new?since=' + encodeURIComponent(since), signal, 'Could not load release highlights', current));
      if (!current() || localStorage.getItem(optOutKey) === 'true' || (localStorage.getItem(seenKey) || '') !== since) return;
      if (!data.releases?.length) {
        app.whatsNewUpdate = null;
        app.whatsNewOptOut = false;
        if (data.version) localStorage.setItem(seenKey, data.version);
        return;
      }
      app.whatsNewUpdate = { ...data, since };
    } catch {
      // A failed check or unavailable storage must not interrupt the board.
    }
  }

  return {
    whatsNewUpdate: null,
    whatsNewOptOut: false,

    get whatsNewOpen() {
      return !!this.whatsNewUpdate && !this.needsAuth && !this.loading && !this._applyingRoute && !this.sheet &&
        this.currentView === 'board' && !this.selectedTicket && !this.selectedEpic && !this.mobileColumnKey;
    },

    async whatsNewLoad() {
      if (checking) {
        recheck = true;
        return;
      }
      checking = true;
      try {
        do {
          recheck = false;
          await read(this);
        } while (recheck);
      } finally {
        checking = false;
      }
    },

    whatsNewClose() {
      if (!this.whatsNewUpdate || this.activeBlockingDialog() !== 'whats-new') return;
      try {
        localStorage.setItem(seenKey, this.whatsNewUpdate.version);
        if (this.whatsNewOptOut) localStorage.setItem(optOutKey, 'true');
      } catch {
        // The popup can still close if storage is no longer available.
      }
      this.whatsNewUpdate = null;
      this.whatsNewOptOut = false;
    },

    whatsNewRange() {
      const update = this.whatsNewUpdate;
      if (!update) return '';
      const count = update.releases.length;
      return `${update.since} → ${update.version}` + (count > 1 ? ` · ${count} releases` : '');
    },

    whatsNewIntro() {
      const update = this.whatsNewUpdate;
      if (!update) return '';
      const count = update.releases.length;
      if (this.companionEnabled()) {
        return count === 1
          ? `${update.version} is in. I read the changelog and kept the parts you'll notice.`
          : `You missed ${counts[count] || count} releases. I read the changelogs and kept the parts you'll notice.`;
      }
      if (count === 1) return `Kontora was updated to ${update.version}. These are the changes you'll notice.`;
      const word = counts[count] || String(count);
      return `${word[0].toUpperCase() + word.slice(1)} releases shipped since you last opened the board. These are the changes you'll notice.`;
    },

    whatsNewDate(date) {
      return releaseDate.format(new Date(date));
    },
  };
}
