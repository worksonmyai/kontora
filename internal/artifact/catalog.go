package artifact

import (
	"embed"
	"fmt"
	"slices"
)

// Version identifies the authoring kit in workflow fingerprints. Bump when
// changing the templates, styles or library supplied to an artifact agent.
const Version string = "1"

// Templates is the gallery order, independent of the selected style pack.
var Templates = []string{
	"feature-review", "architecture-explorer", "recovery-replay", "plan-studio",
	"design-comparison", "investigation", "benchmark-report", "api-migration",
	"test-explorer", "release-walkthrough", "decision-simulator", "presentation-deck",
}

//go:embed examples/*.html
var examples embed.FS

// Example returns an editable, standalone page with illustrative data.
func Example(name string) ([]byte, error) {
	if !slices.Contains(Templates, name) {
		return nil, fmt.Errorf("unknown artifact template %q", name)
	}
	return examples.ReadFile("examples/" + name + ".html")
}

// Recipe describes the manual preview case. From a fresh page, activating
// Selector must change the text of Result to include Contains.
type Recipe struct {
	Use, Try, Expect, Narrow, Keyboard string
	Selector, Result, Contains         string
}

var Recipes = map[string]Recipe{
	"feature-review": {
		Use:      "Connect review findings to a changed request path, code and tests.",
		Try:      "Select Receipt, then compare Before with After.",
		Expect:   "The repair test appears. Before routes to Q-82; After restores Q-81 with the same finding and fixed boxes.",
		Narrow:   "The review follows the cutaway; the two control groups stack.",
		Keyboard: "Tab to Receipt and press Enter, then activate Before and After with Space.",
		Selector: "#receipt", Result: "#test", Contains: "TestRestartRepairsReceipt",
	},
	"architecture-explorer": {
		Use:      "Trace data ownership and failure boundaries between services.",
		Try:      "Select Queue, then switch from Dispatch to Recovery.",
		Expect:   "The queue owns Q-81 in both paths. Recovery reads the journal first and reuses the row.",
		Narrow:   "The map scales to fit above the selected boundary and call sequence.",
		Keyboard: "Tab through the service buttons and use Enter to inspect a boundary.",
		Selector: "#queue", Result: "#owner", Contains: "Q-81",
	},
	"recovery-replay": {
		Use:      "Locate the precise crash interval that produces duplicate work.",
		Try:      "Select 100 · Saved, then drag the restart back across 80 and 40 ms.",
		Expect:   "Both runs skip retry at 100 ms. Only Before duplicates J-417 from 40 through 79 ms.",
		Narrow:   "Both lanes retain a shared scale; the explanation moves below the outcome.",
		Keyboard: "Use arrows for 1 ms steps or Home and End on the restart slider.",
		Selector: "#late", Result: "#outcome", Contains: "Receipt saved",
	},
	"plan-studio": {
		Use:      "Explore a working design alongside the implementation steps it changes.",
		Try:      "Choose B · Inspector, Phone and Simulate error, then repair the receipt.",
		Expect:   "Two steps change for the inspector. The phone sheet gains a recovery action that restores Q-81.",
		Narrow:   "The inspector becomes a bottom sheet; implementation steps follow the device.",
		Keyboard: "Tab and activate with Space. After repair, focus moves to the trace button.",
		Selector: "#drawer", Result: "#changes", Contains: "2 / 4 changed",
	},
	"design-comparison": {
		Use:      "Compare two treatments of the same interface at identical scale.",
		Try:      "Show Revised, then drag the divider and toggle Missing receipt.",
		Expect:   "Revised exposes Q-81 and its status in the row. The error state offers repair instead of a blind retry.",
		Narrow:   "Both layers share a compact row layout; the comparison notes stack.",
		Keyboard: "Use arrows on the divider; Home shows Revised and End shows Original.",
		Selector: "#revised", Result: "#view", Contains: "100% revised",
	},
	"investigation": {
		Use:      "Test competing incident explanations against a correlated event record.",
		Try:      "Reveal the queue audit, then hide the daemon log.",
		Expect:   "The audit identifies two inserts. Without the restart log the reason for the second insert is unconfirmed.",
		Narrow:   "The evidence switches sit above a single chronological record and conclusion.",
		Keyboard: "Space toggles each evidence source without moving focus.",
		Selector: "#audit", Result: "#finding", Contains: "Two inserts",
	},
	"benchmark-report": {
		Use:      "Compare latency distributions and check a performance budget under different loads.",
		Try:      "Choose Burst, then change the percentile from p95 to p50.",
		Expect:   "Burst p95 exceeds the 100 ms budget. The median passes; the axis stays fixed.",
		Narrow:   "The chart spans the page and the measured values wrap below it.",
		Keyboard: "Tab between loads and percentiles; press Enter to redraw the comparison.",
		Selector: "#burst", Result: "#verdict", Contains: "over budget",
	},
	"api-migration": {
		Use:      "Rehearse a client upgrade against old and new request contracts.",
		Try:      "Choose v2, then omit the key and restore it.",
		Expect:   "The replay returns Q-81 with 200. A missing key yields 400 without inserting a row.",
		Narrow:   "The request precedes the response; long headers wrap within the code blocks.",
		Keyboard: "Activate the version with Enter and toggle the missing key with Space.",
		Selector: "#v2", Result: "#status", Contains: "200 OK",
	},
	"test-explorer": {
		Use:      "Filter a regression suite and inspect the failing assertion and its boundary inputs.",
		Try:      "Show Failures, then switch to the patched build and clear the filter.",
		Expect:   "Two failures remain on baseline. The patch leaves an empty failure list; clearing restores the passing cases.",
		Narrow:   "The case list and the selected assertion stack without a nested scrollbar.",
		Keyboard: "Tab through the filters and activate a test with Enter to inspect its evidence.",
		Selector: "#failures", Result: "#count", Contains: "2 of 5",
	},
	"release-walkthrough": {
		Use:      "Walk through a staged deployment with explicit health gates and a rollback drill.",
		Try:      "Advance to Canary, simulate a duplicate and roll back.",
		Expect:   "Canary routes 10% to the new writer. A duplicate blocks expansion; rollback drains the canary but preserves the index.",
		Narrow:   "Stage markers wrap above the traffic diagram and runbook.",
		Keyboard: "Use Enter on Next stage, then Space on the incident drill and rollback controls.",
		Selector: "#next", Result: "#stage", Contains: "Canary",
	},
	"decision-simulator": {
		Use:      "Weigh the cost of duplicate work against an always-on deduplication check.",
		Try:      "Load Frequent restarts, then reduce the retry rate to zero.",
		Expect:   "A keyed insert wins under frequent retries. With no retries its fixed overhead outweighs the savings.",
		Narrow:   "The cost comparison follows the inputs and both totals stay visible together.",
		Keyboard: "Press Enter for a preset, then use arrows or Home on each assumption.",
		Selector: "#frequent", Result: "#choice", Contains: "Keyed insert",
	},
	"presentation-deck": {
		Use:      "Present a short technical argument with diagrams and optional speaker notes.",
		Try:      "Advance one slide, open Notes and jump to the last slide.",
		Expect:   "The gap slide highlights 40–80 ms. The final slide pairs the one-row invariant with its regression test and new notes.",
		Narrow:   "Slide copy and artwork stack; navigation and notes remain in document flow.",
		Keyboard: "Use Left and Right to page, Home and End to jump, and Space on Notes.",
		Selector: "#next", Result: "#headline", Contains: "40 ms",
	},
}
