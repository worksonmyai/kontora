package store

import (
	"bytes"
	"errors"
	"fmt"
	"time"

	"github.com/worksonmyai/kontora/internal/frontmatter"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"gopkg.in/yaml.v3"
)

var ErrSecondaryLifecycle = errors.New("secondary repository cannot change lifecycle or protected fields")

// Keep the disk repository private so callers cannot bypass restricted Save.
type SecondaryRepo struct {
	disk *DiskRepo
}

var _ app.Repository = (*SecondaryRepo)(nil)
var _ app.MutationRepository = secondaryMutationRepository{}

func NewSecondaryRepo(dir string) *SecondaryRepo {
	return &SecondaryRepo{disk: NewDiskRepo(dir)}
}

func (r *SecondaryRepo) Resolve(idOrPrefix string) (string, error) {
	return r.disk.Resolve(idOrPrefix)
}

func (r *SecondaryRepo) Get(id string) (*app.StoredTicket, error) {
	return r.disk.Get(id)
}

func (r *SecondaryRepo) List() ([]*app.StoredTicket, error) {
	return r.disk.List()
}

func (r *SecondaryRepo) WithMutation(fn func(app.MutationRepository) error) error {
	return r.disk.WithMutation(func(scoped app.MutationRepository) error {
		return fn(secondaryMutationRepository{MutationRepository: scoped})
	})
}

func (r *SecondaryRepo) Save(st *app.StoredTicket) error {
	return r.WithMutation(func(scoped app.MutationRepository) error { return scoped.Save(st) })
}

type secondaryMutationRepository struct {
	app.MutationRepository
}

func (r secondaryMutationRepository) Save(st *app.StoredTicket) error {
	if st == nil || st.Ticket == nil {
		return fmt.Errorf("missing ticket")
	}
	current, err := r.Get(st.Ticket.ID)
	if err != nil {
		return err
	}
	if err := ticket.RejectImportedOwnership(st.Ticket); err != nil {
		return err
	}
	if err := ticket.RejectImportedOwnership(current.Ticket); err != nil {
		return err
	}
	if err := st.CheckFilePrecondition(current); err != nil {
		return err
	}
	if err := validateSecondaryChanges(current.Ticket, st.Ticket,
		"summary", "final_summary", "pipeline", "path", "agent", "branch", "base_branch",
		"notify", "notify_channels", "deps", "links", "parent", "children"); err != nil {
		return err
	}
	return r.MutationRepository.Save(st)
}

func MarshalSecondaryStatusMove(t *ticket.Ticket, status ticket.Status) ([]byte, error) {
	moved := t.Clone()
	if err := moved.SetField("status", string(status)); err != nil {
		return nil, err
	}
	if err := moved.ClearSchedule(); err != nil {
		return nil, err
	}
	if moved.ScheduledAt != "" {
		// Removing a direct key can expose a schedule inherited through a YAML merge.
		if err := moved.SetField(ticket.FieldScheduledAt, ""); err != nil {
			return nil, err
		}
	}
	if status == ticket.StatusDone {
		if err := moved.SetField("completed_at", time.Now().UTC()); err != nil {
			return nil, err
		}
	}
	if err := validateSecondaryChanges(t, moved, "status", "running_status", ticket.FieldScheduledAt, ticket.FieldScheduledTrigger, "completed_at"); err != nil {
		return nil, err
	}
	return moved.Marshal()
}

func validateSecondaryChanges(current, updated *ticket.Ticket, editable ...string) error {
	before, err := secondaryProtectedFields(current, editable)
	if err != nil {
		return err
	}
	after, err := secondaryProtectedFields(updated, editable)
	if err != nil {
		return err
	}
	if !bytes.Equal(before, after) {
		return ErrSecondaryLifecycle
	}
	return nil
}

func secondaryProtectedFields(t *ticket.Ticket, editable []string) ([]byte, error) {
	out, err := t.Marshal()
	if err != nil {
		return nil, err
	}
	fm, _, err := frontmatter.Split(string(out))
	if err != nil {
		return nil, err
	}
	// Decode the serialized document, not the typed Ticket. This includes
	// unknown fields and resolves aliases that reference editable fields.
	var fields map[string]any
	if err := yaml.Unmarshal([]byte(fm), &fields); err != nil {
		return nil, err
	}
	var rawFields map[string]yaml.Node
	if err := yaml.Unmarshal([]byte(fm), &rawFields); err != nil {
		return nil, err
	}
	for _, key := range editable {
		delete(fields, key)
		delete(rawFields, key)
	}
	// Keep protected YAML structure as well as resolved alias values. A typed
	// history rewrite must not change tags, comments, or custom field order.
	raw, err := yaml.Marshal(rawFields)
	if err != nil {
		return nil, err
	}
	resolved, err := yaml.Marshal(fields)
	if err != nil {
		return nil, err
	}
	return append(append(raw, 0), resolved...), nil
}
