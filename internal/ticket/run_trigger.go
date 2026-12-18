package ticket

import "gopkg.in/yaml.v3"

const FieldRunTrigger = "run_trigger"

// Cleanup can reread a terminal ticket after the daemon has released its claim.
// Bind the chain to the saved status so a later manual retry starts a new run.
type runTrigger struct {
	TicketID string   `yaml:"ticket_id"`
	Status   Status   `yaml:"status"`
	Chain    []string `yaml:"chain"`
}

func (t *Ticket) runTriggerNode() *yaml.Node {
	if t.rawNode == nil {
		return nil
	}
	// Never inherit another run's ancestry through a YAML merge.
	nodes := t.rawNode.Content
	for i := 0; i+1 < len(nodes); i += 2 {
		if nodes[i].Value == FieldRunTrigger {
			return nodes[i+1]
		}
	}
	return nil
}

func (t *Ticket) RunTriggerChain() []string {
	node := t.runTriggerNode()
	var trigger runTrigger
	if node == nil || node.Decode(&trigger) != nil || trigger.TicketID != t.ID || trigger.Status != t.Status {
		return nil
	}
	return trigger.Chain
}

func (t *Ticket) SetRunTriggerChain(chain []string) error {
	if len(chain) > 0 {
		return t.SetField(FieldRunTrigger, runTrigger{TicketID: t.ID, Status: t.Status, Chain: chain})
	}
	if t.runTriggerNode() == nil {
		return nil
	}
	return t.DeleteField(FieldRunTrigger)
}
