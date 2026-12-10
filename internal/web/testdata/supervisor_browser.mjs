import assert from 'node:assert/strict';
import { expect } from 'playwright/test';
import { routeTo, ticket } from './browser_fixture.mjs';

const epicID = 'kon-sup';
const branch = 'kontora/supervised-rollout-kon-sup';
const question = { id: 'q-1', revision: 1, text: 'Keep the old API for one release?',
  recommendation: 'Keep it; removing it breaks two callers.', asked_at: '2026-12-01T10:00:00Z' };
const answer = 'Keep it for one release.';

const parkedEpic = () => ticket(epicID, 'Supervised rollout', {
  kind: 'epic', epic_mode: 'agent', epic_execution: 'agent', status: 'paused', branch,
  supervisor: { branch, waiting: 'reply', turns: 1, summary: 'Asked about the old API.', question,
    watching: [{ id: 'kon-sup-c1', state: 'active' }] },
});
const records = () => [parkedEpic(), ticket('kon-sup-c1', 'Migrate callers', { parent: { id: epicID }, status: 'in_progress' })];
const conversation = page => page.getByRole('region', { name: 'Supervisor conversation' }).filter({ visible: true });

export function registerSupervisorTests(test, withPage) {
  for (const [width, theme] of [[1440, 'dark'], [390, 'light']]) {
    // The first send meets a stopped daemon. The resend after the restart must
    // be the same request, so the daemon saves one answer.
    test(`supervisor reply after a daemon restart at ${width}px`, async t => {
      const replies = [];
      let daemonDown = true;
      await withPage(t, width, theme, async page => {
        await routeTo(page, '#/e/' + epicID);
        const pane = conversation(page);
        await expect(pane).toContainText('Needs your reply.');
        await expect(pane).toContainText(question.text);
        await expect(pane).toContainText('Recommendation: ' + question.recommendation);
        await expect(pane).toContainText('kon-sup-c1');
        await pane.getByLabel('Your reply').fill(answer);
        await pane.getByRole('button', { name: 'Send reply' }).click();
        await expect(pane.getByRole('alert').filter({ hasText: 'Outcome uncertain' })).toBeVisible();
        await expect(pane.getByLabel('Your reply')).toHaveValue(answer);

        daemonDown = false;
        await pane.getByRole('button', { name: 'Send reply' }).click();
        await expect(pane).toContainText('Reply saved. The next supervisor turn is queued.');
        await expect(pane).toContainText('Next turn queued: operator replied.');
        await expect(pane.locator('.supervisor-answer')).toContainText(answer);
        await expect(pane.getByLabel('Your reply')).toBeHidden();
        assert.equal(replies.length, 2);
        assert.equal(replies[0].request_id, replies[1].request_id, 'the resend reuses the request ID');
        const { request_id: _, ...body } = replies[1];
        assert.deepEqual(body, { question_id: question.id, revision: question.revision, answer });
      }, {
        records: records(), hasTouch: width < 768,
        beforeNavigation: async (page, fixture) => {
          await page.route(`**/api/tickets/${epicID}/supervisor/reply`, async route => {
            replies.push(route.request().postDataJSON());
            if (daemonDown) {
              fixture.expectedHTTPFailures.push(route.request().url());
              return route.abort('failed');
            }
            const record = fixture.records.get('primary/' + epicID);
            record.status = 'todo';
            const { waiting: _w, question: _q, ...rest } = record.supervisor;
            record.supervisor = { ...rest, ready: 'operator replied',
              decisions: [{ question_id: question.id, revision: question.revision, question: question.text, answer, delivered: false }] };
            await route.fulfill({ json: { question_id: question.id, revision: question.revision, answer,
              answered_at: '2026-12-01T10:05:00Z', queued: true } });
          });
        },
      });
    });
  }

  test('supervisor publication decision names the epic branch', async t => {
    const decisions = [];
    await withPage(t, 1440, 'dark', async page => {
      await routeTo(page, '#/e/' + epicID);
      const pane = conversation(page);
      await expect(pane).toContainText('No decision. The supervisor keeps the result local.');
      const form = pane.getByRole('region', { name: 'Publication decision' });
      await form.getByLabel('Open a pull request').check();
      await form.getByLabel('Repository').fill('acme/widget');
      await expect(form.getByLabel('Head')).toHaveValue(branch);
      await form.getByRole('button', { name: 'Save decision' }).click();
      await expect(pane).toContainText('Open one pull request from ' + branch + ' into main on acme/widget through origin.');
      assert.equal(decisions.length, 1);
      const { request_id, ...body } = decisions[0];
      assert.ok(request_id);
      assert.deepEqual(body, { decision: 'pull_request', remote: 'origin', repository: 'acme/widget', head: branch, base: 'main' });
    }, {
      records: records(),
      beforeNavigation: async (page, fixture) => {
        await page.route(`**/api/tickets/${epicID}/supervisor/publication`, async route => {
          const body = route.request().postDataJSON();
          decisions.push(body);
          const record = fixture.records.get('primary/' + epicID);
          record.supervisor = { ...record.supervisor, publication: { ...body } };
          await route.fulfill({ json: body });
        });
      },
    });
  });
}
