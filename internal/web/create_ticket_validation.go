package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/ticket"
)

// ValidateCreateTicketRequest checks the fields shared by HTTP and plugin
// creation, and normalizes branch names before the request reaches the daemon.
func ValidateCreateTicketRequest(ctx context.Context, req *CreateTicketRequest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if req.Title == "" && req.Template == "" {
		return errors.New("title is required")
	}
	if req.Path == "" && req.Template == "" && !req.hasCheckoutInputCandidate() {
		return errors.New("path is required")
	}
	if containsNewline(req.Title) || containsNewline(req.Path) || containsNewline(req.Pipeline) || containsNewline(req.Status) || containsNewline(req.Agent) || containsNewline(req.Template) {
		return errors.New("fields must not contain newlines")
	}
	if req.Status != "" && req.Status != "todo" && req.Status != "open" {
		return errors.New("status must be 'todo' or 'open'")
	}
	if req.ScheduledAt != "" {
		at, err := ticket.ParseSchedule(req.ScheduledAt)
		if err != nil {
			return err
		}
		if ticket.SchedulePast(at, time.Now()) {
			return fmt.Errorf("%s is in the past: %s", ticket.FieldScheduledAt, ticket.FormatSchedule(at))
		}
	}
	for _, field := range []struct {
		name  string
		value *string
	}{
		{"branch", &req.Branch},
		{"base branch", &req.BaseBranch},
	} {
		value, err := ValidateTicketBranch(ctx, *field.value, field.name)
		if err != nil {
			return err
		}
		*field.value = value
	}
	return ctx.Err()
}

func (req CreateTicketRequest) hasCheckoutInputCandidate() bool {
	for _, raw := range req.Inputs {
		if bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
			return true
		}
	}
	return false
}

func (req *InitTicketRequest) ValidateBranches(ctx context.Context) error {
	branch, err := ValidateTicketBranch(ctx, req.Branch, "branch")
	if err != nil {
		return err
	}
	req.Branch = branch
	if req.BaseBranch != nil {
		base, err := ValidateTicketBranch(ctx, *req.BaseBranch, "base branch")
		if err != nil {
			return err
		}
		req.BaseBranch = &base
	}
	return nil
}

// ValidateTicketBranch normalizes an optional branch name and validates its
// format only, without assuming the branch already exists in a repository.
func ValidateTicketBranch(ctx context.Context, name, field string) (string, error) {
	name = strings.TrimSpace(name)
	if name != "" && !validBranchNameContext(ctx, name) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return "", fmt.Errorf("invalid %s name", field)
	}
	return name, ctx.Err()
}

func validBranchNameContext(ctx context.Context, name string) bool {
	return exec.CommandContext(ctx, "git", "check-ref-format", "--branch", name).Run() == nil
}

func validBranchName(name string) bool {
	return validBranchNameContext(context.Background(), name)
}
