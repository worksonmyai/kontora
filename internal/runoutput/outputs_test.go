package runoutput

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

const sampleSHA = "0123456789abcdef0123456789abcdef01234567"

func sampleDeliveryOutputs() *Outputs {
	return &Outputs{
		Commit:      Commit{SHA: sampleSHA, Subject: "Ship it"},
		PullRequest: PullRequest{URL: "https://github.com/acme/widget/pull/42", BaseBranch: "main", HeadBranch: "topic/ship", HeadSHA: sampleSHA},
		CI:          []CIRun{{Name: "Build", URL: "https://ci.example.test/1", SHA: sampleSHA, Status: "passed"}},
		Artifacts:   []Artifact{{Name: "Binary", Path: "dist/app.tgz", MediaType: "application/gzip", SHA256: sampleSHA + "0123456789abcdef01234567"}},
		Documents:   []Document{{Title: "Guide 雪", URL: "https://docs.example.test/guide", Kind: "guide"}, {Title: "Notes", Path: "docs/notes.md"}},
		Issues:      []Issue{{Title: "Bug", URL: "https://tracker.example.test/1"}},
		Pushes:      []Push{{Repository: "https://git.example.test/acme/widget", Branch: "topic/ship", SHA: sampleSHA}},
		Previews:    []Preview{{URL: "https://preview.example.test/1", SHA: sampleSHA, Environment: "review", ExpiresAt: "2030-01-02T03:04:05Z"}},
		Deployments: []Deployment{{Environment: "staging", SHA: sampleSHA, URL: "https://deploy.example.test/1", DeployedAt: "2030-01-01T03:04:05Z"}},
		Releases:    []Release{{Tag: "v1.0", SHA: sampleSHA, URL: "https://releases.example.test/v1.0", Version: "1.0"}},
	}
}

func TestOutputsEmpty(t *testing.T) {
	mixed := sampleDeliveryOutputs()
	for _, tc := range []struct {
		name  string
		out   *Outputs
		empty bool
	}{
		{"nil", nil, true},
		{"zero", &Outputs{}, true},
		{"empty slice", &Outputs{CI: []CIRun{}}, true},
		{"commit", &Outputs{Commit: mixed.Commit}, false},
		{"pull_request", &Outputs{PullRequest: mixed.PullRequest}, false},
		{"ci", &Outputs{CI: mixed.CI}, false},
		{"artifacts", &Outputs{Artifacts: mixed.Artifacts}, false},
		{"documents", &Outputs{Documents: mixed.Documents}, false},
		{"issues", &Outputs{Issues: mixed.Issues}, false},
		{"pushes", &Outputs{Pushes: mixed.Pushes}, false},
		{"previews", &Outputs{Previews: mixed.Previews}, false},
		{"deployments", &Outputs{Deployments: mixed.Deployments}, false},
		{"releases", &Outputs{Releases: mixed.Releases}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.empty, tc.out.Empty())
		})
	}
}

func TestOutputsCloneAndEqual(t *testing.T) {
	var absent *Outputs
	assert.Nil(t, absent.Clone())
	assert.True(t, absent.Equal(nil))
	assert.False(t, absent.Equal(&Outputs{}))
	assert.False(t, (&Outputs{}).Equal(absent))

	for _, tc := range []struct {
		name   string
		change func(*Outputs)
	}{
		{"ci", func(out *Outputs) { out.CI[0].Status = "failed" }},
		{"artifacts", func(out *Outputs) { out.Artifacts[0].Path = "dist/other.tgz" }},
		{"documents reordered", func(out *Outputs) { slices.Reverse(out.Documents) }},
		{"issues", func(out *Outputs) { out.Issues[0].Title = "Follow-up" }},
		{"pushes", func(out *Outputs) { out.Pushes[0].Branch = "other" }},
		{"previews", func(out *Outputs) { out.Previews[0].ExpiresAt = "2030-02-02T03:04:05Z" }},
		{"deployments", func(out *Outputs) { out.Deployments[0].Environment = "production" }},
		{"releases", func(out *Outputs) { out.Releases[0].Tag = "v2.0" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := sampleDeliveryOutputs()
			clone := original.Clone()
			require.Equal(t, original, clone)
			require.True(t, original.Equal(clone))

			tc.change(clone)
			assert.Equal(t, sampleDeliveryOutputs(), original, "changing the clone must not affect the original")
			assert.False(t, original.Equal(clone))
		})
	}
}

func TestOutputsJSONAndYAMLRoundTrip(t *testing.T) {
	const commit = `"commit":{"sha":"` + sampleSHA + `","subject":"Ship it"}`
	const mixed = `{` + commit + `,
		"pull_request":{"url":"https://github.com/acme/widget/pull/42","base_branch":"main","head_branch":"topic/ship","head_sha":"` + sampleSHA + `"},
		"ci":[{"name":"Build","url":"https://ci.example.test/1","sha":"` + sampleSHA + `","status":"passed"}],
		"artifacts":[{"name":"Binary","path":"dist/app.tgz","media_type":"application/gzip","sha256":"` + sampleSHA + `0123456789abcdef01234567"}],
		"documents":[{"title":"Guide 雪","url":"https://docs.example.test/guide","kind":"guide"},{"title":"Notes","path":"docs/notes.md"}],
		"issues":[{"title":"Bug","url":"https://tracker.example.test/1"}],
		"pushes":[{"repository":"https://git.example.test/acme/widget","branch":"topic/ship","sha":"` + sampleSHA + `"}],
		"previews":[{"url":"https://preview.example.test/1","sha":"` + sampleSHA + `","environment":"review","expires_at":"2030-01-02T03:04:05Z"}],
		"deployments":[{"environment":"staging","sha":"` + sampleSHA + `","url":"https://deploy.example.test/1","deployed_at":"2030-01-01T03:04:05Z"}],
		"releases":[{"tag":"v1.0","sha":"` + sampleSHA + `","url":"https://releases.example.test/v1.0","version":"1.0"}]
	}`
	for _, tc := range []struct {
		name, json string
		out        *Outputs
	}{
		{"legacy commit only", `{` + commit + `}`, &Outputs{Commit: sampleDeliveryOutputs().Commit}},
		{"mixed", mixed, sampleDeliveryOutputs()},
	} {
		t.Run(tc.name+"/JSON", func(t *testing.T) {
			data, err := json.Marshal(tc.out)
			require.NoError(t, err)
			assert.JSONEq(t, tc.json, string(data))
			var got Outputs
			require.NoError(t, json.Unmarshal(data, &got))
			assert.Equal(t, tc.out, &got)
		})
		t.Run(tc.name+"/YAML", func(t *testing.T) {
			data, err := yaml.Marshal(tc.out)
			require.NoError(t, err)
			var got Outputs
			require.NoError(t, yaml.Unmarshal(data, &got))
			assert.Equal(t, tc.out, &got)

			// Check the wire keys and omissions independently of the typed decoder.
			var wire map[string]any
			require.NoError(t, yaml.Unmarshal(data, &wire))
			encoded, err := json.Marshal(wire)
			require.NoError(t, err)
			assert.JSONEq(t, tc.json, string(encoded))
		})
	}
}
