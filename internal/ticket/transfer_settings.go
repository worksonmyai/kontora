package ticket

// TransferSettings overrides destination fields. Nil leaves a field unchanged.
// Empty statuses disable notifications. Empty channels remove the route override.
type TransferSettings struct {
	Pipeline       *string  `json:"pipeline,omitempty"`
	Agent          *string  `json:"agent,omitempty"`
	Path           *string  `json:"path,omitempty"`
	Branch         *string  `json:"branch,omitempty"`
	BaseBranch     *string  `json:"base_branch,omitempty"`
	Notify         []string `json:"notify,omitzero"`
	NotifyChannels []string `json:"notify_channels,omitzero"`
}

func (s TransferSettings) IsZero() bool {
	return s.Pipeline == nil && s.Agent == nil && s.Path == nil && s.Branch == nil && s.BaseBranch == nil && s.Notify == nil && s.NotifyChannels == nil
}
