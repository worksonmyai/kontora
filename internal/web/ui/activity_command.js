export function activityNoteParts(text) {
  return (text || '').split(/(`[^`\n]+`)/).flatMap((part, i) => part ? [{
    code: i % 2 === 1, text: i % 2 ? part.slice(1, -1) : part,
  }] : []);
}

export function shortActivityCommand(text) {
  return text.replace(/\/private\/tmp\/claude-\d+\/s\/[^/\s]+\/scratchpad\//g, '…/scratchpad/');
}

function* shellTopLevel(text, start = 0) {
  const contexts = [{ quote: '', parens: 0 }];
  for (let i = start; i < text.length; i++) {
    const c = text[i];
    const ctx = contexts.at(-1);
    if (c === '\\' && ctx.quote !== "'") { i++; continue; }
    if (c === '$' && text[i + 1] === '(' && ctx.quote !== "'") {
      contexts.push({ quote: '', parens: 0 });
      i++;
      continue;
    }
    if (ctx.quote) {
      if (c === ctx.quote) ctx.quote = '';
      continue;
    }
    if (c === '#' && (i === start || /[\s;&|()<>]/.test(text[i - 1]))) {
      const end = text.indexOf('\n', i + 1);
      if (end < 0) return;
      i = end - 1;
      continue;
    }
    if (c === '"' || c === "'" || c === '`') { ctx.quote = c; continue; }
    if (c === '(') { ctx.parens++; continue; }
    if (c === ')') {
      if (ctx.parens) ctx.parens--;
      else if (contexts.length > 1) contexts.pop();
      continue;
    }
    if (contexts.length === 1 && !ctx.parens) yield i;
  }
}

export function splitActivityChain(command) {
  // Leave possible heredoc bodies intact rather than interpreting their contents as commands.
  if (command.includes('<<')) return [{ mark: '$', text: command.trim() }];
  const lines = [];
  let start = 0, mark = '$';
  for (const i of shellTopLevel(command)) {
    if (i < start) continue;
    const op = command.slice(i, i + 2);
    const separated = /\s/.test(command[i - 1] || '') && /\s/.test(command[i + 2] || '');
    const joiner = (op === '&&' || op === '||') && separated ? op
      : command[i] === ';' && /\s/.test(command[i + 1] || '') && command[i - 1] !== ';' ? ';' : '';
    if (!joiner) continue;
    const text = command.slice(start, i).trim();
    if (!text || !command.slice(i + joiner.length).trim()) continue;
    lines.push({ mark, text });
    start = i + joiner.length;
    mark = joiner;
  }
  lines.push({ mark, text: command.slice(start).trim() });
  return lines;
}

export function activityCommandParts(text) {
  let start = 0;
  while (/^[A-Z_][A-Z0-9_]*=/.test(text.slice(start))) {
    let next = start;
    for (const i of shellTopLevel(text, start)) {
      if (!/\s/.test(text[i])) continue;
      next = i + text.slice(i).match(/^\s+/)[0].length;
      break;
    }
    if (next === start || next >= text.length) break;
    start = next;
  }
  const program = text.slice(start).match(/^[^\s;&|]+/)?.[0] || '';
  return { prefix: text.slice(0, start), program, rest: text.slice(start + program.length) };
}

export function activityProgramName(ev, input) {
  if (ev.tool?.toLowerCase() !== 'bash') return ev.tool || '';
  const { program, rest } = activityCommandParts(input.trimStart());
  const gitSubcommand = program === 'git' && rest.trimStart().match(/^[a-z][\w-]*/)?.[0];
  return gitSubcommand ? 'git ' + gitSubcommand : program || ev.tool;
}
