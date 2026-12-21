package lua

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAPI2StateVersion(t *testing.T) {
	for _, tc := range []struct {
		name, fields string
		version      int
		wantErr      string
	}{
		{"omitted", "", 0, ""},
		{"legacy", "state_version=0", 0, ""},
		{"versioned", "state_version=3, required_features={'state_store'}", 3, ""},
		{"missing feature", "state_version=1, required_features={'commands'}", 0, "requires state_store"},
		{"negative", "state_version=-1, required_features={'state_store'}", 0, "state_version must be nonnegative"},
		{"fraction", "state_version=1.5, required_features={'state_store'}", 0, "state_version must be an integer"},
		{"out of range", "state_version=2^53, required_features={'state_store'}", 0, "state_version must be an integer"},
		{"string", "state_version='1', required_features={'state_store'}", 0, "state_version must be a number"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, desc, err := loadAPI2(t, `return require('kontora').plugin{name='demo',api_version=2,`+tc.fields+`}`)
			if tc.wantErr != "" {
				require.ErrorIs(t, err, ErrInvalidDescriptor)
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.version, desc.StateVersion)
			data, err := json.Marshal(desc)
			require.NoError(t, err)
			if tc.version == 0 {
				require.NotContains(t, string(data), `"state_version"`)
			} else {
				require.Contains(t, string(data), `"state_version":3`)
			}
		})
	}
	for _, api := range []string{"", "api_version=1,"} {
		source := `return require('kontora').plugin{name='demo',` + api + `state_version=1}`
		_, _, err := Load(t.Context(), scriptFS("legacy.lua", source), "legacy.lua", Options{})
		require.ErrorContains(t, err, `unknown key "state_version"`)
	}
}
