package cli

import "github.com/worksonmyai/kontora/internal/pluginwire"

func (defs pluginDefs) jobDeclarations() {
	root := defs["Descriptor"]
	jobs := schemaProperty("jobs", &pluginType{MinItems: new(1)})
	root.AllOf = append(root.AllOf, &pluginType{
		If: schemaProperty("commands", &pluginType{Contains: &pluginType{Required: []string{"job"}}}), Then: jobs,
	}, &pluginType{If: jobs, Then: schemaProperty("permissions", &pluginType{Contains: &pluginType{Enum: []string{"jobs.run"}}})})
	name := &pluginType{Type: "string", Pattern: pluginwire.LocalIDPattern, MaxLength: new(pluginwire.MaxLocalIDLength)}
	defs["JobDescriptor"].Properties["name"] = name
	command := defs["CommandDescriptor"]
	command.Required = []string{"id", "label", "scope"}
	command.Properties["run"] = &pluginType{Lua: "fun(input: Kontora.CommandInput): table|userdata"}
	command.Properties["job"] = name
	command.OneOf = []*pluginType{{Required: []string{"run"}}, {Required: []string{"job"}}}
	command.If = &pluginType{Required: []string{"job"}}
	command.Then = &pluginType{Required: []string{"confirmation"}, Properties: pluginDefs{
		"scope": {Enum: []string{"board"}}, "confirmation": schemaPlainText(pluginwire.MaxCommandTextRunes),
		"fields": {Items: schemaRef("ContractField")},
	}}
	input := defs["JobInput"].Properties
	input["args"].Type, input["checkpoint"].Type = "object", "object"
	input["attempt"].Min = new(1)
	step := defs["JobStep"]
	step.Description = "Return a checkpoint to continue or a final plain-text result, never both."
	step.OneOf = []*pluginType{{Required: []string{"checkpoint"}}, {Required: []string{"result"}}}
	step.Properties["checkpoint"].Type = "object"
	step.Properties["progress"] = schemaPlainText(pluginwire.MaxCommandTextRunes)
	step.Properties["result"].Pattern = `\S`
	step.Properties["result"].MaxLength = new(pluginwire.MaxResultDataBytes)
	step.Properties["result"].Not = &pluginType{Pattern: pluginwire.DisplayMarkupPattern()}
}
