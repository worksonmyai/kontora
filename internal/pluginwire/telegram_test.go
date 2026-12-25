package pluginwire

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTelegramHandlers(t *testing.T) {
	valid := Descriptor{APIVersion: 2, RequiredFeatures: []string{"telegram_handlers"}, TelegramHandlers: []TelegramHandlerDescriptor{{ID: "outcome"}}}
	require.NoError(t, valid.ValidateRequirements())
	for name, change := range map[string]func(*Descriptor){
		"API 1":           func(d *Descriptor) { d.APIVersion = 1 },
		"missing feature": func(d *Descriptor) { d.RequiredFeatures = nil },
		"qualified id":    func(d *Descriptor) { d.TelegramHandlers = []TelegramHandlerDescriptor{{ID: "reviews/outcome"}} },
		"duplicate id":    func(d *Descriptor) { d.TelegramHandlers = append(d.TelegramHandlers, d.TelegramHandlers[0]) },
	} {
		t.Run(name, func(t *testing.T) {
			d := valid
			change(&d)
			require.Error(t, d.ValidateRequirements())
		})
	}
	for _, tc := range []struct {
		result TelegramRenderResult
		valid  bool
	}{
		{TelegramRenderResult{}, true},
		{TelegramRenderResult{Heading: strings.Repeat("é", MaxTelegramHeadingRunes), Done: true}, true},
		{TelegramRenderResult{Declined: true}, true},
		{TelegramRenderResult{Declined: true, Done: true}, false},
		{TelegramRenderResult{Heading: strings.Repeat("é", MaxTelegramHeadingRunes+1)}, false},
		{TelegramRenderResult{Heading: "two\nlines"}, false},
	} {
		require.Equal(t, tc.valid, tc.result.Validate() == nil, tc.result)
	}
}
