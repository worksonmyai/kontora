package artifact

import (
	"embed"
	"fmt"
	"slices"
)

// Version identifies the authoring kit in workflow fingerprints. Bump when
// changing the templates, styles or library supplied to an artifact agent.
const Version string = "3"

const Deck = "presentation-deck"

var Templates = []string{
	"feature-overview", "change-review", "architecture-explorer", "scenario-simulator",
	"investigation", "plan-studio", "benchmark-report",
}

var Specialized = []string{
	"design-comparison", "api-migration", "test-explorer", "recovery-replay", "release-walkthrough",
}

func ExampleNames() []string {
	return slices.Concat(Templates, Specialized, []string{Deck})
}

// Catalog v2 names remain valid in saved workflows and local CLI commands.
func RecipeName(name string) string {
	switch name {
	case "feature-review":
		return "change-review"
	case "decision-simulator":
		return "scenario-simulator"
	}
	return name
}

//go:embed examples/*.html
var examples embed.FS

// Example returns an editable, standalone page with illustrative data.
func Example(name string) ([]byte, error) {
	name = RecipeName(name)
	if _, ok := Recipes[name]; !ok {
		return nil, fmt.Errorf("unknown artifact example %q", name)
	}
	return examples.ReadFile("examples/" + name + ".html")
}

// Recipe describes the manual preview case. From a fresh page, activating
// Selector must change the text of Result to include Contains.
type Recipe struct {
	// Specialized examples supply a brief for their parent template.
	Template                                  string
	Style, Use, Try, Expect, Narrow, Keyboard string
	Selector, Result, Contains                string
}

var Recipes = map[string]Recipe{
	"feature-overview": {
		Style:    "paper-cut",
		Use:      "Let the reader try one useful task from start to finish. Label simulated behavior and show what the feature cannot do.",
		Try:      "Run the ticket on Studio. Disconnect Studio, reconnect and open the wallpaper.",
		Expect:   "While disconnected, the board shows only the last known state. Reconnecting reveals the finished job on Studio.",
		Narrow:   "Both machines appear above the ticket and its controls.",
		Keyboard: "Use Tab and Enter to run, disconnect, reconnect and reset.",
		Selector: "#run", Result: "#outcome", Contains: "Running on Studio",
	},
	"change-review": {
		Style:    "darkroom",
		Use:      "Compare behavior on the same input. Connect each finding to code and tests. Distinguish reported fixes from verified outcomes and open questions.",
		Try:      "Select Sailboat. Switch to Before, then back to After.",
		Expect:   "The old crop shows the lighthouse. Converting the focus to pixels moves the crop 800 px right and brings the boat into frame.",
		Narrow:   "The portrait and revision controls sit below the full image.",
		Keyboard: "Tab to a subject or revision and press Space.",
		Selector: "#sailboat", Result: "#result", Contains: "Sailboat in frame",
	},
	"architecture-explorer": {
		Style:    "paper-cut",
		Use:      "Follow one operation through the system. Select a component to see what it owns, what it depends on and what happens if it fails.",
		Try:      "Select Lose tile C3. Inspect the offline reader, then turn off Start with edition 7.",
		Expect:   "The phone keeps the longer route until the new map is complete. Without a previous edition, it has no offline route.",
		Narrow:   "The map layers stack between the result and the inspection controls.",
		Keyboard: "Tab to a layer or download condition and press Enter.",
		Selector: "#drop", Result: "#route", Contains: "2.6 km via the ford",
	},
	"recovery-replay": {
		Template: "scenario-simulator",
		Style:    "blueprint",
		Use:      "Move a failure across a boundary and compare recovery on a shared timeline.",
		Try:      "Select 100 · Saved, then drag the restart back across 80 and 40 ms.",
		Expect:   "Both runs skip retry at 100 ms. Only Before duplicates J-417 from 40 through 79 ms.",
		Narrow:   "Both lanes retain a shared scale; the explanation moves below the outcome.",
		Keyboard: "Use arrows for 1 ms steps or Home and End on the restart slider.",
		Selector: "#late", Result: "#outcome", Contains: "Receipt saved",
	},
	"plan-studio": {
		Style:    "native",
		Use:      "Explore a working design alongside the implementation steps it changes.",
		Try:      "Choose Together, Phone and Simulate sale. Move both riders.",
		Expect:   "Three plan steps change. When 6A sells, the two riders can stay together in 7D and 7C.",
		Narrow:   "The implementation steps follow the coach. Phone turns the aisle upright.",
		Keyboard: "Use Space to select a seat or accept the move. Focus then moves to Show trace.",
		Selector: "#drawer", Result: "#changes", Contains: "2 / 4 changed",
	},
	"design-comparison": {
		Template: "change-review",
		Style:    "swiss-grid",
		Use:      "Compare two designs at the same scale without losing landmarks.",
		Try:      "Switch to Grayscale. Drag the divider across both junctions and compare the routes.",
		Expect:   "Only the second turn is marked in Split. Revised shows both turns and a solid route to the dome even without color.",
		Narrow:   "Labels stay above the two layers as the map scales down.",
		Keyboard: "Use arrows on the divider; Home shows Revised and End shows Original.",
		Selector: "#revised", Result: "#view", Contains: "100% revised",
	},
	"investigation": {
		Style:    "field-notes",
		Use:      "Reconstruct an incident from independent sources and rewind to check what was known.",
		Try:      "Include the roof camera. Rewind to 12:10, then advance five minutes.",
		Expect:   "The alarm sounded at 12:10. The first photo showing the east vent shut arrives at 12:15.",
		Narrow:   "The evidence sources follow the glasshouse and temperature chart.",
		Keyboard: "Use the arrow keys to select a time and Space to toggle a source.",
		Selector: "#camera", Result: "#finding", Contains: "The east vent was shut.",
	},
	"benchmark-report": {
		Style:    "signal",
		Use:      "Compare measurements under matched conditions. Inspect individual cases and flag missing or incomparable trials before drawing conclusions.",
		Try:      "Choose 16 tracks, then change the percentile from p95 to p50.",
		Expect:   "At p95, serial mixing takes exactly 4 ms. The pool exceeds the budget by 0.6 ms. At p50, the pool is 1 ms faster.",
		Narrow:   "Both plots keep a shared time axis. The percentile table follows the chart.",
		Keyboard: "Tab between loads and percentiles; press Enter to redraw the comparison.",
		Selector: "#burst", Result: "#verdict", Contains: "0.6 ms over budget",
	},
	"api-migration": {
		Template: "change-review",
		Style:    "technical-manual",
		Use:      "Rehearse a client upgrade against old and new request contracts.",
		Try:      "Choose v2, check Past end, then restore the preview.",
		Expect:   "The server returns 16 kB instead of the full 64 kB loop. A range past the end returns 416. Restoring the preview returns 206.",
		Narrow:   "The request and response stack above the waveform.",
		Keyboard: "Press Enter to change versions, arrows to move the preview and Space to toggle Past end.",
		Selector: "#v2", Result: "#status", Contains: "206 Partial Content",
	},
	"test-explorer": {
		Template: "change-review",
		Style:    "pixel-lab",
		Use:      "Filter a regression suite and inspect the failing assertion and its boundary inputs.",
		Try:      "Show Failures. Increase the top padding twice, then reset and compare with Patched.",
		Expect:   "At 3 px, two accents lose pixels. Both fit with 5 px. The patch reserves enough space at 3 px too.",
		Narrow:   "The two glyphs stay side by side. The assertion follows them.",
		Keyboard: "Tab through the filters and activate a test with Enter to inspect its evidence.",
		Selector: "#failures", Result: "#count", Contains: "2 of 5",
	},
	"release-walkthrough": {
		Template: "scenario-simulator",
		Style:    "observatory",
		Use:      "Rehearse a staged deployment and decide when to roll back.",
		Try:      "Select Expand, fill the buffer, then roll back.",
		Expect:   "Frame loss reaches 8.6%, above the 1% limit. The rollout stops. Rolling back returns all 24 cameras to version 4.1.",
		Narrow:   "Station readings sit above and below the globe. Stage controls follow the map.",
		Keyboard: "Select a stage with Enter. After a buffer failure, press Space to roll back.",
		Selector: "#expand", Result: "#stage", Contains: "Expansion passed",
	},
	"scenario-simulator": {
		Style:    "newsprint",
		Use:      "Change one condition at a time and see how the outcome changes. Keep a baseline in view and let the reader undo the experiment.",
		Try:      "Select Frequent retries, then Slow writes. Drag the cursor to compare costs.",
		Expect:   "Caching saves 12 minutes at 16% retries. Slower writes move the crossing from 10% to 25%, outside the chart.",
		Narrow:   "The assumptions move below the plot. Both totals stay above it.",
		Keyboard: "Press Enter for a preset and use the arrow keys on each slider.",
		Selector: "#frequent", Result: "#choice", Contains: "Caching saves 12 min",
	},
	Deck: {
		Style:    "cinema",
		Use:      "Arrange the interaction as a short slide deck. Keep the reader’s choices across slides. Provide keyboard navigation, a position indicator and optional speaker notes.",
		Try:      "Advance to Photos, mark lost detail, then jump to Result. Show the first blend.",
		Expect:   "The exposures preserve different details. The first blend shows the same gull twice. The final blend keeps one gull and the steps.",
		Narrow:   "The artwork and explanation stack. Speaker notes remain below the controls.",
		Keyboard: "Use Left and Right to page, Home and End to jump, and Space on Notes.",
		Selector: "#next", Result: "#headline", Contains: "Four stops apart.",
	},
}
