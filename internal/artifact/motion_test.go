package artifact

import (
	"os/exec"
	"strings"
	"testing"
)

func TestMotionKit(t *testing.T) {
	if len(Motions) < 12 {
		t.Fatalf("only %d motions", len(Motions))
	}
	seen := map[string]bool{}
	for _, name := range Motions {
		if seen[name] || !strings.Contains(MotionJS, "'"+name+"'") {
			t.Errorf("%q is duplicated or missing from motion script", name)
		}
		seen[name] = true
	}
	cmd := exec.CommandContext(t.Context(), "node", "--test", "library/motion.test.mjs")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}
