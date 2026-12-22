package artifact

import _ "embed"

// Components lists the named JSX exports of @kontora/artifacts. The same
// primitives are usable without React via the ka-* classes in ComponentCSS.
var Components = []string{
	"SplitView", "Inspector", "Panel", "Toolbar", "Callout", "Disclosure", "Badge", "Metric",
	"CommandBar", "Filter", "SegmentedControl", "Toggle", "Stepper", "SlideNav", "Breadcrumbs",
	"CodeBlock", "DiffView", "EvidenceLink", "FileTree", "FindingList", "DataTable",
	"DependencyGraph", "SequenceDiagram", "StateMachine", "Timeline", "Scrubber", "Playback",
	"BarChart", "LineChart", "Sparkline", "DonutChart", "Heatmap", "ProgressBar",
	"CompareSlider", "DeviceFrame", "Slide", "Legend", "EmptyState", "Checklist", "KeyValue",
}

//go:embed library/README.md
var LibraryGuide string

//go:embed library/sample.tsx
var LibrarySample []byte

//go:embed library/components.css
var ComponentCSS string

//go:embed library/components.jsx
var ReactComponents string
