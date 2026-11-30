export function toolResultRecorded(event) {
  return !!(event.result_state || event.summary || event.result);
}

export function stableTapeCount(events) {
  const pending = events.findIndex(event => event.kind === 'tool' && !toolResultRecorded(event));
  return pending < 0 ? events.length : pending;
}
