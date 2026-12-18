package pluginwire

// ResourcePermissions is also the allowlist for the worker protocol.
func ResourcePermissions(op string) (grant string, mutation bool) {
	switch op {
	case "tickets.get", "tickets.list", "tickets.query":
		return "tickets.read", false
	case "tickets.create", "tickets.update", "tickets.depend", "tickets.undepend", "tickets.link", "tickets.unlink", "tickets.parent", "tickets.pause", "tickets.note":
		return "tickets.write", true
	case "tickets.run", "tickets.schedule", "tickets.retry", "tickets.complete_review":
		return "tickets.run", true
	case "runs.get", "runs.list", "runs.outputs", "runs.activity", "runs.cost":
		return "runs.read", false
	case "workflows.get", "workflows.waits", "workflows.history":
		return "workflows.read", false
	case "workflows.release":
		return "workflows.release", true
	case "automations.get", "automations.list", "automations.history":
		return "automations.read", false
	case "automations.run", "automations.stop":
		return "automations.run", true
	case "projects.list", "pipelines.list", "agents.list":
		return "config.read", false
	default:
		return "", false
	}
}
