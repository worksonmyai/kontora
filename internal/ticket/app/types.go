package app

import (
	"crypto/sha256"
	"fmt"

	"github.com/worksonmyai/kontora/internal/ticket"
)

// MutationRepository is the reader/writer available inside a mutation scope.
// It deliberately cannot start another transaction.
type MutationRepository interface {
	Resolve(idOrPrefix string) (string, error)
	Get(id string) (*StoredTicket, error)
	List() ([]*StoredTicket, error)
	Save(st *StoredTicket) error
}

// Repository abstracts disk-based and daemon-state-based ticket storage.
type Repository interface {
	MutationRepository
	// WithMutation serializes the callback's fresh reads and writes against
	// other board mutations. The scoped repository must not escape the callback.
	// Writes are not rolled back if the callback fails after a successful Save.
	WithMutation(func(MutationRepository) error) error
}

// StoredTicket pairs a parsed ticket with its storage path.
type StoredTicket struct {
	Ticket   *ticket.Ticket
	FilePath string
	// ArchiveFingerprint is supplied by repositories that read exact file snapshots.
	ArchiveFingerprint *ArchiveFingerprint
	// ExpectedReviewRevision, if set, must match the save-time reread.
	ExpectedReviewRevision string
	FileDigest             [sha256.Size]byte
	GuardFile              bool
}

// The editor accepts new notes before the mutation starts. Once it copies the
// tail, any change to the file would make the replacement unsafe.
func (st *StoredTicket) CheckFilePrecondition(current *StoredTicket) error {
	if st.GuardFile && (st.FileDigest == [sha256.Size]byte{} || st.FileDigest != current.FileDigest) {
		return fmt.Errorf("%w: ticket changed during save; reload before retrying", ErrInvalidState)
	}
	return nil
}

// RuntimeHooks lets the service trigger daemon-specific side effects
// (enqueue, cancel, broadcast) without embedding daemon internals.
type RuntimeHooks interface {
	Enqueue(t *ticket.Ticket)
	Cancel(ticketID string)
	BroadcastUpdated(ticketID string)
	BroadcastDeleted(ticketID string)
	// ReconcileDependencies is called after a change that can make a ticket, or
	// any ticket depending on it, ready or blocked: a relation write or a status
	// transition. The scheduler re-checks the ticket and its dependents against
	// the dependency graph.
	ReconcileDependencies(ticketID string)
}

// NoopRuntime is a RuntimeHooks implementation that does nothing.
// Used by CLI and TUI file mode.
type NoopRuntime struct{}

func (NoopRuntime) Enqueue(*ticket.Ticket)       {}
func (NoopRuntime) Cancel(string)                {}
func (NoopRuntime) BroadcastUpdated(string)      {}
func (NoopRuntime) BroadcastDeleted(string)      {}
func (NoopRuntime) ReconcileDependencies(string) {}

// Result is returned by mutation methods.
type Result struct {
	ID     string
	Status string
}

// RelationResult reports what a relation mutation resolved to and which ticket
// files it changed. A repeated call that had nothing to add reports no changes.
type RelationResult struct {
	ID string
	// Related are the ids on the other side of the edge, resolved from whatever
	// prefixes the caller gave, so a confirmation names the same tickets the
	// mutation touched.
	Related []string
	Changed []string
}

// GetOptions controls what is included in a Get response.
type GetOptions struct {
	IncludeBody bool
}

// ListOptions is reserved for future List response options.
type ListOptions struct{}

// InitRequest carries parameters for initializing a ticket.
// A passive epic requires explicit Status "todo"; initialization never starts children.
type InitRequest struct {
	Pipeline   string
	Path       string
	Agent      string
	Branch     string  // git branch; if empty, the daemon names one from the ticket ID
	BaseBranch *string // nil keeps the saved base. An empty string restores the repository default.
	Status     string  // "open" or "todo"; defaults to "todo"
	Stage      string  // starting stage; if empty, defaults to first pipeline stage
	// Notify and NotifyChannels are the ticket's notification fields. A nil
	// slice leaves what the ticket already carries alone; an empty non-nil one
	// removes the field. A plain string cannot make that distinction.
	Notify         []string
	NotifyChannels []string
}
