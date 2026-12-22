// Local interaction fixture. This is built by components_test.go, not shipped.
import React from 'react';
import * as K from '@kontora/artifacts';

const nodes = ['Queue', 'Writer', 'Journal'];
const edges = [{from: 'Queue', to: 'Writer', label: 'dispatch'}, {from: 'Writer', to: 'Journal', label: 'save'}];
const data = [{label: 'Before', value: 12}, {label: 'After', value: 2}];
export default function Sample() {
  const [selected, select] = React.useState('Queue');
  const [index, seek] = React.useState(0);
  return <main>
    <K.Toolbar label="View"><K.Filter options={nodes} value={selected} onChange={select}/>
      <K.SegmentedControl options={nodes} value={selected} onChange={select}/><K.Toggle label="Errors only"/></K.Toolbar>
    <K.SplitView><K.Panel title="Route">
      <K.DependencyGraph nodes={nodes} edges={edges} value={selected} onChange={select}/>
      <K.SequenceDiagram actors={nodes} messages={edges}/>
      <K.StateMachine states={nodes} transitions={edges}/>
    </K.Panel><K.Inspector title={selected}>
      <K.Breadcrumbs items={[{label:'Home',href:'#root'}, selected]}/>
      <K.CommandBar commands={nodes} onSelect={select}/>
      <K.FindingList items={nodes} value={selected} onChange={select}/>
      <K.Callout title="Trace"><K.Badge>J-417</K.Badge></K.Callout>
      <K.Disclosure title="Details"><K.KeyValue items={{Job: 'J-417'}}/></K.Disclosure>
      <K.FileTree items={[{id:'src',label:'src',children:['journal.go']}]}/>
    </K.Inspector></K.SplitView>
    <K.CodeBlock code={'receipt := ' + 'x'.repeat(250)} highlight={[1]}/>
    <K.DiffView diff={'-enqueue()\n+restore()'}/>
    <K.EvidenceLink href="#root">Back to top</K.EvidenceLink>
    <K.DataTable columns={['label','value']} caption="Changes" rows={[
      {label: 'Run 10', value: 1.2}, {label: 'Run 2', value: -2},
      {label: 'Run 3', value: 1.11}, {label: 'Run 4', value: -12},
    ]}/>
    <K.Playback max={2} value={index} onChange={seek} duration={250}/>
    <K.Scrubber max={2} value={index} onChange={seek}/>
    <K.Timeline events={nodes} value={index} onChange={seek}/>
    <K.Stepper steps={nodes} value={index} onChange={seek}/>
    <K.Slide title={nodes[index]}><K.SlideNav count={3} value={index} onChange={seek}/></K.Slide>
    <K.Metric label="Attempts" value={2}/><K.BarChart data={data}/><K.LineChart data={data}/>
    <K.Sparkline values={[12,2]}/><K.DonutChart value={2} max={12} label="Queues"/>
    <K.Heatmap data={data}/><K.ProgressBar value={index} max={2} label="Step"/>
    <K.DeviceFrame><K.CompareSlider before="Before" after="After"/></K.DeviceFrame>
    <K.Legend items={[{label:'Restored',color:'var(--accent)'}]}/>
    <K.EmptyState title="Missing evidence"><K.EvidenceLink>Trace</K.EvidenceLink></K.EmptyState>
    <K.Checklist items={nodes}/>
  </main>;
}
