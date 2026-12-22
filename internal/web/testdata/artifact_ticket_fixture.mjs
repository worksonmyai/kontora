import { createHash } from 'node:crypto';
import { expect } from 'playwright/test';
import { detailPath, ticket } from './browser_fixture.mjs';

const id = 'kon-pages';
const previous = 'a0010000-0010-4000-8000-000000000001';
const current = 'a0020000-0010-4000-8000-000000000002';
const digest = value => createHash('sha256').update(value).digest('hex');
const fingerprint = digest('review-pages');
const title = 'Release report'; // Titles and filenames are deliberately identical across nodes.
const edge = (node, port, to) => ({ from: { node, port }, to });
const graph = { version: 2, entry: 'walkthrough', nodes: [
  { id: 'walkthrough', type: 'artifact', title, template: 'feature-review', runtime: 'auto', agent: 'fixture-agent' },
  { id: 'repeat', type: 'loop', max: 1 },
  { id: 'recovery', type: 'artifact', title, template: 'recovery-replay', runtime: 'auto', agent: 'fixture-agent' },
  { id: 'finished', type: 'end', status: 'done' },
], edges: [edge('walkthrough', 'complete', 'repeat'), edge('repeat', 'repeat', 'walkthrough'),
  edge('repeat', 'exhausted', 'recovery'), edge('recovery', 'complete', 'finished')] };
const transitions = [0, 1, 0, 2, 3].map((index, i) => {
  const { from: { node, port }, to } = graph.edges[index];
  return { from: node, port, to, revision: 2 + 2 * Math.floor(i / 2) };
});

export const capturePath = invocation => `${detailPath('primary', id)}/runs/${invocation}/files/documents-0`;
const source = invocation => `<!doctype html><title>${invocation}</title>\n` + '<p>Review evidence</p>\n'.repeat(120);

export function pageRun(stage, run, visit, invocation, execution = current) {
  const page = source(invocation), sha256 = digest(page);
  const minute = (execution === previous ? 0 : visit) * 2;
  return { stage, run, workflow_execution_id: execution, node_visit_id: `${execution}.${visit}`, visit_attempt: 1,
    definition_fingerprint: fingerprint, invocation_id: invocation, agent: 'fixture-agent',
    started_at: `2026-12-01T10:0${minute}:00Z`, completed_at: `2026-12-01T10:0${minute + 1}:00Z`,
    exit_code: 0, run_outcome: 'complete', summary: `Saved ${invocation}`,
    outputs: { documents: [{ title, path: 'page.html', kind: 'kontora-page-v1', sha256 }] },
    captures: [{ id: 'documents-0', output: 'documents', index: 0, path: 'page.html', sha256,
      media_type: 'text/html', size: Buffer.byteLength(page) }] };
}

export function artifactFixture(archived = false) {
  const record = ticket(id, 'Review release pages', { status: archived ? 'archived' : 'done', can_edit: false,
    ...(archived && { archived_at: '2026-12-01T10:15:00Z', archived_from: 'done' }),
    pipeline: 'review-pages', stages: [], stage: 'finished', graph_definition: structuredClone(graph),
    graph_execution: { version: 2, execution_id: current, definition_fingerprint: fingerprint,
      revision: 6, visit: 3, visit_id: `${current}.3`, current_node: 'finished', at_end: true, attempt: 0,
      transitions, loops: [{ node_id: 'repeat', used: 1, max: 1, exhausted: true }],
      previous_executions: [{ execution_id: previous, definition_fingerprint: fingerprint, transitions: transitions.slice(0, 2) }] },
    outputs_revision: digest('initial'), history: [pageRun('walkthrough', 0, 1, 'prior-report', previous),
      pageRun('walkthrough', 1, 1, 'first-report'), pageRun('walkthrough', 2, 2, 'latest-report'),
      pageRun('recovery', 0, 3, 'replay')] });
  const reads = [], shells = [];
  const options = { hash: (archived ? '#/archive' : '#') + '/t/' + id, records: [record],
    config: { pipeline_infos: [{ name: record.pipeline, graph_definition: record.graph_definition }] },
    beforeNavigation: async page => {
      await page.route('**/api/artifact-viewer', route => {
        shells.push(route.request().url());
        return route.continue(); // Use the real trusted viewer, not a mock rendering the capture.
      });
      await page.route('**/tickets/*/runs/**', route => {
        const url = new URL(route.request().url());
        reads.push(url.pathname + url.search);
        const invocation = url.pathname.split('/runs/')[1].split('/')[0];
        return route.fulfill({ contentType: 'application/octet-stream', headers: { 'Content-Disposition': 'attachment; filename="page.html"' },
          body: source(invocation) });
      });
    } };
  return { options, record, reads, shells };
}

export const artifactTab = page => page.getByRole('button', { name: /^Artifacts\b/i });
export const artifactEntry = (page, node) => page.locator(`[data-artifact-entry="${node}"]`);
export const viewer = page => page.locator('iframe[src="/api/artifact-viewer"]');
export async function expectRevision(page, invocation) {
  await expect(page.getByRole('link', { name: 'Download', exact: true })).toHaveAttribute('href', capturePath(invocation));
  // Phase 1 disabled script execution. Verify the actual saved source in the opaque child.
  const pre = viewer(page).contentFrame().frameLocator('iframe').locator('pre');
  await expect(pre).toHaveText(source(invocation));
  return pre;
}
