package web

import "testing"

func TestNavigationIntentJS(t *testing.T) {
	if out, err := nodeTest(t, "navigation_intent.test.mjs").CombinedOutput(); err != nil {
		t.Fatalf("node navigation intent tests failed:\n%s", out)
	}
}
