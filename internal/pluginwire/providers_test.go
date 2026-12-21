package pluginwire

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProviderPolicy(t *testing.T) {
	sha := strings.Repeat("a", 40)
	policy := ProviderPolicy{
		HTTP: map[string]HTTPProvider{"ci": {Origin: "https://forge.example", Methods: []string{"POST", "GET", "GET"}, Credential: "CI_TOKEN"}},
		Exec: map[string]ExecProfile{"check": {Binary: "/usr/bin/check", Args: [][]string{{"inspect", "{repo}", "{sha}"}, {"--version"}}, Env: map[string]string{"LANG": "C"}}},
	}
	p, err := policy.Normalize()
	require.NoError(t, err)
	policy.HTTP["ci"].Methods[1] = "DELETE"
	policy.Exec["check"].Args[0][0] = "remove"
	policy.Exec["check"].Env["LANG"] = "changed"
	require.Equal(t, []string{"GET", "POST"}, p.HTTP["ci"].Methods)
	require.Equal(t, "C", p.Exec["check"].Env["LANG"])
	require.NoError(t, p.ValidateRequests([]string{"state.read", "provider.exec:check", "provider.http:ci"}))
	require.Error(t, p.ValidateRequests([]string{"provider.http:ci"}))
	require.Error(t, p.ValidateRequests([]string{"provider.http:other", "provider.exec:check"}))
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"--version"}, true}, {[]string{"inspect", "owner/repo", sha}, true},
		{[]string{"inspect", "--flag/repo", sha}, false}, {[]string{"inspect", "../repo", sha}, false},
		{[]string{"inspect", "owner/repo", "main"}, false}, {[]string{"--version", "extra"}, false},
		{[]string{"remove", "owner/repo", sha}, false}, {nil, false},
	} {
		require.Equal(t, tc.want, p.Exec["check"].Allows(tc.args), tc.args)
	}
}

func TestProviderPolicyRejectsInvalidBindings(t *testing.T) {
	for _, h := range []HTTPProvider{
		{Origin: "https://forge.example"}, {Origin: "https://forge.example/path", Methods: []string{"GET"}},
		{Origin: "https://forge.example", Methods: []string{"CONNECT"}},
		{Origin: "https://forge.example", Methods: []string{"GET"}, Credential: "not a reference"},
	} {
		_, err := (ProviderPolicy{HTTP: map[string]HTTPProvider{"ci": h}}).Normalize()
		require.Error(t, err)
	}
	for _, e := range []ExecProfile{
		{Binary: "*", Args: [][]string{{}}}, {Binary: "/bin/check"}, {Binary: "/bin/check", Args: [][]string{{"{any}"}}},
		{Binary: "/bin/check", Args: [][]string{{}}, Env: map[string]string{"X=Y": "bad"}},
	} {
		_, err := (ProviderPolicy{Exec: map[string]ExecProfile{"check": e}}).Normalize()
		require.Error(t, err)
	}
}
