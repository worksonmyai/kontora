package ticket

import (
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	// FieldScheduledAt is the frontmatter key holding a ticket's pickup time.
	FieldScheduledAt = "scheduled_at"
	// FieldScheduledTrigger holds the automation ancestry of that pickup.
	FieldScheduledTrigger = "scheduled_trigger"
)

type scheduledTrigger struct {
	At    string   `yaml:"at"`
	Chain []string `yaml:"chain"`
}

// ParseSchedule reads a scheduled_at value. It is deliberately stricter than
// the YAML timestamp resolver, which also accepts a space between the date and
// the time, a missing zone, and fractional forms the resolver normalizes away:
// the field is stored and compared as text, so exactly one spelling may reach
// it.
func ParseSchedule(s string) (time.Time, error) {
	at, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s must be an RFC 3339 timestamp such as 2099-09-01T09:00:00Z, got %q", FieldScheduledAt, s)
	}
	return at, nil
}

// FormatSchedule renders an instant the way it is stored: UTC, second
// precision. An offset the caller passed in survives as the same instant, so a
// schedule set from two time zones compares equal.
func FormatSchedule(at time.Time) string {
	return at.UTC().Truncate(time.Second).Format(time.RFC3339)
}

// ScheduleGrace is how far into the past a schedule may be set. An --at value
// is resolved before the round trip that stores it, so an instant a second old
// was current when it was typed. A year-old one is a typo, and the point of a
// schedule is not to start the agent at once.
const ScheduleGrace = time.Minute

// SchedulePast reports whether at is too far behind now to be a pickup time
// anyone asked for.
func SchedulePast(at, now time.Time) bool {
	return at.Before(now.Add(-ScheduleGrace))
}

// Schedule returns the ticket's pickup time. The second result is false when
// the ticket carries no schedule or one that does not parse; a malformed value
// is treated as no schedule, so a typo leaves the ticket open rather than
// running it at an instant nobody asked for.
func (t *Ticket) Schedule() (time.Time, bool) {
	if t.ScheduledAt == "" {
		return time.Time{}, false
	}
	at, err := ParseSchedule(t.ScheduledAt)
	if err != nil {
		return time.Time{}, false
	}
	return at, true
}

// SetSchedule writes the normalized form of at into the frontmatter.
func (t *Ticket) SetSchedule(at time.Time) error {
	return t.SetScheduleWithTriggerChain(at, nil)
}

// SetScheduleWithTriggerChain replaces both the deadline and its ancestry.
// They are saved in the same ticket write so a restart or failed write cannot
// separate them. An ordinary reschedule replaces any previous bot ancestry.
func (t *Ticket) SetScheduleWithTriggerChain(at time.Time, chain []string) error {
	if t.Kind == KindEpic {
		return fmt.Errorf("epics cannot be scheduled")
	}
	return t.updateSchedule(FormatSchedule(at), chain)
}

// ScheduleTriggerChain returns ancestry only for the schedule it was written
// with, not for a different date hand-edited into the ticket. Invalid metadata
// is ignored so it cannot make the rest of the ticket unreadable.
func (t *Ticket) ScheduleTriggerChain() []string {
	if t.ScheduledAt == "" || t.rawNode == nil {
		return nil
	}
	// Only read a direct key written with the schedule, not an inherited one.
	nodes := t.rawNode.Content
	for i := 0; i+1 < len(nodes); i += 2 {
		if nodes[i].Value == FieldScheduledTrigger {
			var trigger scheduledTrigger
			if err := nodes[i+1].Decode(&trigger); err == nil && trigger.At == t.ScheduledAt {
				return trigger.Chain
			}
			break
		}
	}
	return nil
}

// ClearSchedule removes the deadline and its ancestry together. Removing
// fields that are not there is not an error.
func (t *Ticket) ClearSchedule() error {
	return t.updateSchedule("", nil)
}

func (t *Ticket) updateSchedule(at string, chain []string) error {
	candidate := t.Clone()
	if err := candidate.preserveScheduleAliases(); err != nil {
		return err
	}
	if err := candidate.replaceScheduleFields(at, chain); err != nil {
		return err
	}

	// Check what the daemon will read after a restart, not just the in-memory nodes.
	data, err := candidate.Marshal()
	if err != nil {
		return err
	}
	updated, err := ParseBytes(data)
	if err != nil {
		return fmt.Errorf("reading updated schedule: %w", err)
	}
	_, active := updated.Schedule()
	if updated.ScheduledAt != at || active != (at != "") || !slices.Equal(updated.ScheduleTriggerChain(), chain) {
		return fmt.Errorf("ticket does not retain the requested schedule")
	}
	updated.FilePath = t.FilePath
	*t = *updated
	return nil
}

func (t *Ticket) replaceScheduleFields(at string, chain []string) error {
	if at == "" {
		if err := t.deleteFieldNode(FieldScheduledAt); err != nil {
			return err
		}
	} else if err := t.setFieldNode(FieldScheduledAt, at); err != nil {
		return err
	}
	if len(chain) != 0 {
		return t.setFieldNode(FieldScheduledTrigger, scheduledTrigger{At: at, Chain: chain})
	}
	if err := t.deleteFieldNode(FieldScheduledTrigger); err != nil {
		return err
	}
	return t.maskInheritedSchedule(at == "")
}

// Walk only the fields we keep, before setFieldNode overwrites any anchors in place.
func (t *Ticket) preserveScheduleAliases() error {
	if t.rawNode == nil || t.rawNode.Kind != yaml.MappingNode {
		return fmt.Errorf("raw node is not a mapping")
	}
	anchors := make(map[string]*yaml.Node)
	nodes := t.rawNode.Content
	for i := 0; i+1 < len(nodes); i += 2 {
		key := nodes[i]
		if key.Value == FieldScheduledAt || key.Value == FieldScheduledTrigger {
			if key.Kind == yaml.AliasNode {
				return fmt.Errorf("cannot edit schedule through YAML key alias *%s", key.Value)
			}
			continue
		}
		for _, node := range nodes[i : i+2] {
			if err := preserveScheduleNode(t.rawNode, node, anchors); err != nil {
				return err
			}
		}
	}
	return nil
}

// YAML binds an alias to the most recent anchor with that name. An older
// anchor with the same name must not take over a merge when we clear a schedule.
func preserveScheduleNode(parent, node *yaml.Node, anchors map[string]*yaml.Node) error {
	if node.Anchor != "" {
		anchors[node.Anchor] = node
	}
	if node.Kind == yaml.AliasNode && anchors[node.Value] != node.Alias {
		if node.Alias.Kind != yaml.ScalarNode {
			return fmt.Errorf("changing the schedule would remove the target of YAML alias *%s", node.Value)
		}
		resolved := *node.Alias
		resolved.Anchor = ""
		resolved.HeadComment = node.HeadComment
		resolved.LineComment = node.LineComment
		resolved.FootComment = node.FootComment
		*node = resolved
	}
	// The encoder quotes timestamps in flow collections, turning them into strings.
	if parent.Style&yaml.FlowStyle != 0 && node.Tag == "!!timestamp" {
		node.Style |= yaml.TaggedStyle
	}
	for _, child := range node.Content {
		if err := preserveScheduleNode(node, child, anchors); err != nil {
			return err
		}
	}
	return nil
}

// A YAML merge can supply either field after we remove the direct key.
func (t *Ticket) maskInheritedSchedule(clearDeadline bool) error {
	var inherited struct {
		At      yaml.Node `yaml:"scheduled_at"`
		Trigger yaml.Node `yaml:"scheduled_trigger"`
	}
	if err := t.rawNode.Decode(&inherited); err != nil {
		return err
	}
	if clearDeadline && inherited.At.Kind != 0 {
		if err := t.setFieldNode(FieldScheduledAt, ""); err != nil {
			return err
		}
	}
	if inherited.Trigger.Kind != 0 {
		return t.setFieldNode(FieldScheduledTrigger, nil)
	}
	return nil
}

// scheduleLocalLayouts are the zoneless spellings ParseScheduleFlex accepts
// beside RFC 3339. They are read in the local zone, which is what a person
// typing one of them at a terminal means.
var scheduleLocalLayouts = []string{"2006-01-02 15:04:05", "2006-01-02T15:04:05", "2006-01-02 15:04", "2006-01-02T15:04"}

// ParseScheduleFlex reads a pickup time the way a person spells one: RFC 3339,
// or a local wall time such as "2099-09-01 09:00".
//
// It is the front door for flag and free-text input only. ParseSchedule stays
// the parser for stored and wire values, because the field is compared as text
// and exactly one spelling may reach it.
//
// A date with no time is refused rather than read as midnight: which midnight
// it means depends on the zone the reader is in, and a schedule that fires a
// day early in another zone is worse than a rejection.
func ParseScheduleFlex(s string) (time.Time, error) {
	return parseScheduleFlex(s, time.Local)
}

func parseScheduleFlex(s string, loc *time.Location) (time.Time, error) {
	if at, err := time.Parse(time.RFC3339, s); err == nil {
		return at, nil
	}
	for _, layout := range scheduleLocalLayouts {
		if at, err := time.ParseInLocation(layout, s, loc); err == nil {
			// Compare canonical clock readings to detect a DST jump without
			// rejecting other accepted spellings such as an unpadded hour.
			wall, _ := time.Parse(layout, s)
			if at.Format(layout) != wall.Format(layout) {
				return time.Time{}, fmt.Errorf("local time %q does not exist in %s; pass an RFC 3339 timestamp with an explicit offset", s, loc)
			}
			return at, nil
		}
	}
	return time.Time{}, fmt.Errorf("%s must be an RFC 3339 instant such as 2099-09-01T09:00:00Z or a local time such as \"2099-09-01 09:00\", got %q", FieldScheduledAt, s)
}

// Match the whole number, including a leading dot. Repeated dots must
// invalidate the whole unit rather than leave a valid suffix to convert.
var scheduleDayUnits = regexp.MustCompile(`[\d.]*\d[dw]`)

// ParseScheduleDelay reads a delay in Go's duration grammar extended with d
// (24h) and w (168h).
//
// Convert days and weeks to whole nanoseconds before ParseDuration sums
// the units. Floating-point hours can put .3d a nanosecond short of 7h12m,
// which costs a full second when the schedule is stored.
//
// Its errors are sentence fragments, so the caller can name the flag or field
// the value came from in front of them.
func ParseScheduleDelay(s string) (time.Duration, error) {
	rewritten := scheduleDayUnits.ReplaceAllStringFunc(s, func(m string) string {
		n, ok := new(big.Rat).SetString(m[:len(m)-1])
		if !ok {
			return m
		}
		unit := 24 * time.Hour
		if m[len(m)-1] == 'w' {
			unit *= 7
		}
		n.Mul(n, big.NewRat(int64(unit), 1))
		return new(big.Int).Quo(n.Num(), n.Denom()).String() + "ns"
	})
	d, err := time.ParseDuration(rewritten)
	if err != nil {
		return 0, fmt.Errorf("takes a duration such as 90m, 24h, 3d or 2w, got %q", s)
	}
	if d <= 0 {
		return 0, fmt.Errorf("must be a positive duration, got %q", s)
	}
	return d, nil
}
