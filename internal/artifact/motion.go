package artifact

import _ "embed"

// Motions are accepted by KontoraMotion.play(element, name, options).
var Motions = []string{
	"path-draw", "message-travel", "branch-change", "synchronized-scrub",
	"timeline-playback", "diagram-zoom", "shared-element", "before-after-wipe",
	"chart-transition", "reorder", "staged-reveal", "slide-transition",
}

//go:embed library/motion.css
var MotionCSS string

//go:embed library/motion.js
var MotionJS string
