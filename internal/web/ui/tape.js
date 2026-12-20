export function toolResultRecorded(event) {
  return !!(event.result_state || event.summary || event.result || event.resultDeferred);
}

export function stableTapeCount(events) {
  const pending = events.findIndex(event => event.kind === 'tool' && !toolResultRecorded(event));
  return pending < 0 ? events.length : pending;
}
