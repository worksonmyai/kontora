import React from 'react';

// Controls accept value/onChange or defaultValue. Collections use string
// labels or {id, label} objects, so the same selection can drive many views.
const idOf = item => item.id ?? item;
const labelOf = item => item.label ?? item;
const clamp = (n, min, max) => Math.min(max, Math.max(min, n));
function useValue({value, defaultValue, onChange}, fallback) {
  const [local, setLocal] = React.useState(defaultValue ?? fallback);
  return [value ?? local, next => {
    if (value === undefined) setLocal(next);
    onChange?.(next);
  }];
}

export function SplitView({children, className = '', ...props}) {
  return <div className={`ka-split ${className}`} {...props}>{children}</div>;
}
export function Inspector({title, children, ...props}) {
  return <aside className="ka-inspector" {...props}><h3>{title}</h3>{children}</aside>;
}
export function Panel({title, children, ...props}) {
  return <section className="ka-panel" {...props}>{title && <h3>{title}</h3>}{children}</section>;
}
export function Toolbar({label, children, ...props}) {
  return <div className="ka-toolbar" role="group" aria-label={label} {...props}>{children}</div>;
}
export function Callout({title, children, ...props}) {
  return <div className="ka-callout" role="note" {...props}>{title && <strong>{title}</strong>}{children}</div>;
}
export function Disclosure({title, children, ...props}) {
  return <details className="ka-disclosure" {...props}><summary>{title}</summary>{children}</details>;
}
export function Badge({children, ...props}) {
  return <span className="ka-badge" {...props}>{children}</span>;
}
export function Metric({label, value, unit, delta}) {
  return <dl className="ka-metric"><dt>{label}</dt><dd>{value} <small>{unit}</small></dd>
    {delta != null && <dd>{delta}</dd>}</dl>;
}

export function CommandBar({commands = [], label = 'Find a command', onSelect}) {
  const [query, search] = React.useState('');
  const matches = commands.filter(c => labelOf(c).toLowerCase().includes(query.trim().toLowerCase()));
  function run(c) {
    search('');
    c.run?.();
    onSelect?.(idOf(c));
  }
  return <div className="ka-command"><input type="search" aria-label={label} placeholder={label}
    value={query} onChange={e => search(e.target.value)} onKeyDown={e => {
      if (e.key === 'Enter' && !e.nativeEvent.isComposing) {
        e.preventDefault();
        if (matches.length) run(matches[0]);
      }
      if (e.key === 'Escape') search('');
    }}/>
    {matches.map(c => <button type="button" key={idOf(c)} onClick={() => run(c)}>{labelOf(c)}</button>)}
    {!matches.length && <span role="status">No matching commands</span>}</div>;
}
export function Filter({options = [], label = 'Filter', ...props}) {
  const [value, change] = useValue(props, options.length ? idOf(options[0]) : '');
  return <label className="ka-filter">{label}<select value={value}
    onChange={e => change(idOf(options[e.target.selectedIndex]))}>
    {options.map(o => <option key={idOf(o)} value={idOf(o)}>{labelOf(o)}</option>)}
  </select></label>;
}
export function SegmentedControl({options = [], label = 'View', ...props}) {
  const [value, change] = useValue(props, options.length ? idOf(options[0]) : '');
  return <div className="ka-segments" role="group" aria-label={label}>
    {options.map(o => <button type="button" key={idOf(o)} aria-pressed={idOf(o) === value}
      onClick={() => change(idOf(o))}>{labelOf(o)}</button>)}
  </div>;
}
export function Toggle({label, ...props}) {
  const [checked, change] = useValue(props, false);
  return <label className="ka-toggle"><input type="checkbox" role="switch" checked={checked}
    onChange={e => change(e.target.checked)}/>{label}</label>;
}
export function Stepper({steps = [], ...props}) {
  const [value, change] = useValue(props, 0);
  return <ol className="ka-steps">{steps.map((s, i) => <li key={idOf(s)}>
    <button type="button" aria-current={value === i ? 'step' : undefined} onClick={() => change(i)}>
      {i + 1}. {labelOf(s)}</button></li>)}</ol>;
}
export function SlideNav({count, ...props}) {
  const [value, change] = useValue(props, 0);
  const last = count - 1;
  const current = clamp(value, 0, last);
  return <nav className="ka-navigation" aria-label="Slides" onKeyDown={e => {
    const jump = {ArrowLeft: current - 1, ArrowRight: current + 1, Home: 0, End: last}[e.key];
    if (jump != null && count) { e.preventDefault(); change(clamp(jump, 0, last)); }
  }}>
    <button type="button" aria-disabled={current <= 0} onClick={() => { if (current > 0) change(current - 1); }}>Previous</button>
    <output>{current + 1} / {count}</output>
    <button type="button" aria-disabled={current >= last} onClick={() => { if (current < last) change(current + 1); }}>Next</button>
  </nav>;
}
export function Breadcrumbs({items = []}) {
  return <nav className="ka-crumbs" aria-label="Breadcrumb">{items.map((item, i) =>
    item.href ? <a key={i} href={item.href}>{labelOf(item)}</a> : <span key={i}>{labelOf(item)}</span>)}</nav>;
}

export function CodeBlock({code = '', start = 1, highlight = [], label = 'Code'}) {
  return <pre className="ka-code" tabIndex={0} aria-label={label}><code>{code.split('\n').map((line, i) =>
    <span key={i} data-line={start + i} data-highlight={highlight.includes(start + i)}>{line}{'\n'}</span>)}</code></pre>;
}
export function DiffView({diff = '', label = 'Changes'}) {
  return <pre className="ka-diff" tabIndex={0} aria-label={label}><code>{diff.split('\n').map((line, i) => {
    const Tag = line.startsWith('+') ? 'ins' : line.startsWith('-') ? 'del' : 'span';
    return <Tag key={i}>{line}{'\n'}</Tag>;
  })}</code></pre>;
}
export function EvidenceLink({href, children}) {
  return href ? <a className="ka-evidence" href={href}>{children ?? href}</a>
    : <span className="ka-evidence" aria-disabled="true">{children} (unavailable)</span>;
}
export function FileTree({items = [], onSelect}) {
  return <ul className="ka-files">{items.map(item => <li key={idOf(item)}>{item.children
    ? <Disclosure title={labelOf(item)}><FileTree items={item.children} onSelect={onSelect}/></Disclosure>
    : <button type="button" onClick={() => onSelect?.(idOf(item))}>{labelOf(item)}</button>}</li>)}</ul>;
}
export function FindingList({items = [], ...props}) {
  const [value, change] = useValue(props, items.length ? idOf(items[0]) : '');
  return <ol className="ka-findings">{items.map(item => <li key={idOf(item)}>
    <button type="button" aria-pressed={idOf(item) === value} onClick={() => change(idOf(item))}>
      {item.severity && <Badge>{item.severity}</Badge>} {labelOf(item)}</button></li>)}</ol>;
}
function compareCells(a, b) {
  if (a == null || b == null) return Number(a != null) - Number(b != null);
  // Keep numbers together in mixed columns so comparisons stay transitive.
  const numericA = typeof a === 'number' && !Number.isNaN(a);
  const numericB = typeof b === 'number' && !Number.isNaN(b);
  if (numericA && numericB) return a - b;
  if (numericA !== numericB) return numericA ? -1 : 1;
  return String(a).localeCompare(String(b), undefined, {numeric: true});
}
export function DataTable({columns = [], rows = [], caption}) {
  const [sort, setSort] = React.useState(null);
  const sorted = sort ? [...rows].sort((a, b) => sort.order * compareCells(a[sort.key], b[sort.key])) : rows;
  return <div className="ka-table" tabIndex={0}><table><caption>{caption}</caption><thead><tr>{columns.map(col => {
    const key = idOf(col);
    const order = sort?.key === key ? sort.order : 0;
    return <th key={key} scope="col" aria-sort={order ? (order > 0 ? 'ascending' : 'descending') : undefined}>
      <button type="button" onClick={() => setSort({key, order: order === 1 ? -1 : 1})}>
        {labelOf(col)} {order === 1 ? '↑' : order === -1 ? '↓' : '↕'}</button></th>;
  })}</tr></thead><tbody>{sorted.map((row, i) => <tr key={row.id ?? i}>
    {columns.map(col => <td key={idOf(col)}>{row[idOf(col)] ?? '—'}</td>)}</tr>)}</tbody></table></div>;
}

// Nodes optionally provide x/y in percentages. An edge is {from,to,label}.
export function DependencyGraph({nodes = [], edges = [], label = 'Dependencies', ...props}) {
  const [value, change] = useValue(props, null);
  const marker = React.useId();
  const columns = Math.max(1, Math.ceil(Math.sqrt(nodes.length)));
  const rows = Math.ceil(nodes.length / columns);
  const points = new Map(nodes.map((n, i) => [idOf(n), {
    x: n.x ?? (i % columns + .5) * 100 / columns,
    y: n.y ?? (Math.floor(i / columns) + .5) * 100 / rows,
  }]));
  return <div className="ka-graph" role="group" aria-label={label} tabIndex={0}>
    <div style={{minWidth: `${columns * 10}rem`, height: `${Math.max(2, rows) * 7}rem`}}>
      <svg aria-hidden="true" width="100%" height="100%"><defs>
        <marker id={marker} markerWidth="6" markerHeight="6" refX="3" refY="3" orient="auto">
          <path d="M0 0 L6 3 L0 6Z" fill="currentColor"/></marker></defs>
        {edges.map(({from, to}, i) => {
          const a = points.get(from), b = points.get(to);
          if (!a || !b) return null;
          return <g key={i} data-active={from === value || to === value}>
            <line x1={`${a.x}%`} y1={`${a.y}%`} x2={`${b.x}%`} y2={`${b.y}%`} />
            <line x1={`${a.x}%`} y1={`${a.y}%`} x2={`${(a.x + b.x)/2}%`} y2={`${(a.y + b.y)/2}%`} markerEnd={`url(#${marker})`}/></g>;
        })}
      </svg>
      {nodes.map(node => {
        const id = idOf(node), {x, y} = points.get(id);
        return <button key={id} type="button" style={{left: `${x}%`, top: `${y}%`}}
          aria-pressed={id === value} onClick={() => change(id)}>{labelOf(node)}</button>;
      })}
    </div>
    <ul>{edges.filter(e => value == null || e.from === value || e.to === value).map((e, i) =>
      <li key={i}>{e.from} → {e.to} {e.label}</li>)}</ul>
  </div>;
}
export function SequenceDiagram({actors = [], messages = [], ...props}) {
  const [value, change] = useValue(props, 0);
  return <div className="ka-sequence" tabIndex={0}><div style={{gridTemplateColumns: `repeat(${actors.length}, minmax(8rem, 1fr))`}}>
    {actors.map(a => <strong key={idOf(a)}>{labelOf(a)}</strong>)}
    {messages.map(({from, to, label}, i) => {
      const a = actors.findIndex(actor => idOf(actor) === from), b = actors.findIndex(actor => idOf(actor) === to);
      if (a < 0 || b < 0) return null;
      return <button type="button" key={i} aria-pressed={value === i} onClick={() => change(i)}
        style={{gridRow: i + 2, gridColumn: `${Math.min(a,b) + 1} / ${Math.max(a,b) + 2}`}}>
        {from} → {to}: {label}</button>;
    })}</div></div>;
}
export function StateMachine({states = [], transitions = [], ...props}) {
  const [value, change] = useValue(props, states.length ? idOf(states[0]) : '');
  const next = transitions.filter(t => t.from === value);
  return <div className="ka-machine"><output>{labelOf(states.find(s => idOf(s) === value) ?? value)}</output>
    {next.map(({label, to}, i) => <button type="button" key={i} onClick={() => change(to)}>{label} → {to}</button>)}
    {!next.length && <span>Final state</span>}</div>;
}
export function Timeline({events = [], ...props}) {
  const [value, change] = useValue(props, 0);
  return <ol className="ka-timeline">{events.map((event, i) => <li key={i}>
    <button type="button" aria-current={value === i ? 'step' : undefined} onClick={() => change(i)}>
      <time>{event.time}</time> {labelOf(event)}</button></li>)}</ol>;
}
export function Scrubber({label = 'Position', min = 0, max = 100, step = 1, ...props}) {
  const [value, change] = useValue(props, min);
  return <label className="ka-scrubber">{label}<input type="range" min={min} max={max} step={step}
    value={value} onChange={e => change(e.target.valueAsNumber)}/><output>{value}</output></label>;
}
export function Playback({label = 'Time', max = 100, duration, ...props}) {
  const [value, change] = useValue(props, 0);
  const [playing, setPlaying] = React.useState(false);
  const range = React.useRef(null);
  const latest = React.useRef(change);
  latest.current = change;
  React.useEffect(() => {
    if (!playing) return;
    let mounted = true;
    const stop = globalThis.KontoraMotion.play(range.current, 'timeline-playback', {
      duration, onFrame: (_, n) => latest.current(n), onFinish: () => { if (mounted) setPlaying(false); },
    });
    return () => { mounted = false; stop(); };
  }, [playing, max, duration]);
  return <div className="ka-playback"><button type="button" onClick={() => setPlaying(!playing)}>
    {playing ? 'Pause' : value >= max ? 'Replay' : 'Play'}</button>
    <input aria-label={label} type="range" ref={range} min={0} max={max} value={value}
      onChange={e => change(e.target.valueAsNumber)}/><output>{value}</output></div>;
}

export function BarChart({data = [], max = Math.max(...data.map(d => d.value), 1)}) {
  return <dl className="ka-bars">{data.map(({label, value}, i) => <div key={i}><dt>{label}</dt>
    <dd><span style={{width: `${clamp(value / max * 100, 0, 100)}%`}}/>{value}</dd></div>)}</dl>;
}
export function Sparkline({values = [], label = 'Trend'}) {
  const low = Math.min(...values), span = Math.max(...values) - low;
  const points = values.map((n, i) => `${2 + i * 196 / (values.length - 1 || 1)},${span ? 48 - (n - low) * 46 / span : 25}`);
  return <svg className="ka-spark" viewBox="0 0 200 50" role="img" aria-label={`${label}: ${values.join(', ')}`}>
    <polyline points={points.join(' ')}/>{values.length === 1 && <circle cx="2" cy="25" r="2"/>}</svg>;
}
export function LineChart({data = [], label = 'Trend', ...props}) {
  const [value, change] = useValue(props, 0);
  return <figure className="ka-line"><figcaption>{label}</figcaption>
    <Sparkline values={data.map(d => d.value)} label={label}/>
    {data.length > 0 && <><Scrubber label="Sample" max={data.length - 1} value={value} onChange={change}/>
      <output>{data[value]?.label}: {data[value]?.value}</output></>}</figure>;
}
export function DonutChart({value, max = 100, label}) {
  return <figure className="ka-donut"><div style={{'--ka-share': `${clamp(value / max, 0, 1) * 100}%`}}>
    <strong>{value} / {max}</strong></div><figcaption>{label}</figcaption></figure>;
}
export function Heatmap({data = [], columns = 7, ...props}) {
  const [value, change] = useValue(props, 0);
  const max = Math.max(1, ...data.map(d => d.value));
  return <div className="ka-heat" style={{'--ka-columns': columns}}>{data.map((d, i) =>
    <button type="button" aria-label={`${d.label}: ${d.value}`} key={i} aria-pressed={value === i}
      onClick={() => change(i)} style={{'--ka-share': `${d.value / max * 100}%`}}>{d.value}</button>)}
    <output>{data[value]?.label}: {data[value]?.value}</output></div>;
}
export function ProgressBar({label, value, max = 100}) {
  return <label className="ka-progress">{label} <progress value={value} max={max}/>{value} / {max}</label>;
}
export function CompareSlider({before, after, label = 'Show after (%)', ...props}) {
  const [value, change] = useValue(props, 50);
  return <div className="ka-compare" style={{'--ka-share': `${value}%`}}>
    <div><div>{before}</div><div>{after}</div></div>
    <Scrubber label={label} value={value} onChange={change}/></div>;
}
export function DeviceFrame({width = 390, children}) {
  return <div className="ka-device" style={{width}}>{children}</div>;
}
export function Slide({title, children, ...props}) {
  return <section className="ka-slide" aria-roledescription="slide" {...props}><h2>{title}</h2>{children}</section>;
}
export function Legend({items = []}) {
  return <ul className="ka-legend">{items.map(({label, color}, i) =>
    <li key={i}><span style={{backgroundColor: color}}/>{label}</li>)}</ul>;
}
export function EmptyState({title, children}) {
  return <div className="ka-empty"><strong>{title}</strong>{children}</div>;
}
export function Checklist({items = [], ...props}) {
  const [value, change] = useValue(props, []);
  return <ul className="ka-checklist">{items.map(item => {
    const id = idOf(item);
    return <li key={id}><label><input type="checkbox" checked={value.includes(id)}
      onChange={e => change(e.target.checked ? [...value, id] : value.filter(key => key !== id))}/>{labelOf(item)}</label></li>;
  })}</ul>;
}
export function KeyValue({items = {}}) {
  return <dl className="ka-pairs">{Object.entries(items).map(([key, value]) =>
    <div key={key}><dt>{key}</dt><dd>{value ?? '—'}</dd></div>)}</dl>;
}
