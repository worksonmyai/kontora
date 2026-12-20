package daemon

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/worksonmyai/kontora/internal/logfmt"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/web"
)

// A reader usually opens one page, then asks for single tool results. Keep
// file offsets rather than the results, which can total tens of megabytes.
type activityIndexCache struct {
	mu      sync.Mutex
	next    int
	entries [32]*activityIndex
}

type activityIndex struct {
	file     fileIdentity
	metadata logfmt.Tape
	rows     []activitySpan
}

type activitySpan struct {
	start, end       int64
	step, priorReads int
}

func (c *activityIndexCache) lookup(file fileIdentity) *activityIndex {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, index := range c.entries {
		if index != nil && index.file == file {
			return index
		}
	}
	return nil
}

func (c *activityIndexCache) read(a *session.Artifact, q web.ActivityQuery, info *web.ActivityInfo) error {
	file, ok := identityOf(a.Info)
	if !ok || q.Limit <= 0 || a.Info.Size() < 32<<10 {
		var err error
		info.Tape, err = a.Tape()
		info.TrimEvents(q)
		return err
	}
	if index := c.lookup(file); index != nil {
		return index.page(a, q, info)
	}
	index := &activityIndex{file: file}
	tape, err := index.build(a)
	if err != nil {
		return fmt.Errorf("parsing activity sidecar %s: %w", a.Path, err)
	}
	info.Tape = tape
	info.TrimEvents(q)
	if a.Stable() {
		c.store(index, *tape)
	}
	return nil
}

func (c *activityIndexCache) store(index *activityIndex, tape logfmt.Tape) {
	if len(index.rows) == 0 || len(index.rows) != len(tape.Events) || len(index.rows) > logfmt.MaxTapeEvents {
		return
	}
	var previousRead bool
	for i, ev := range tape.Events {
		span := &index.rows[i]
		span.step = i
		read := ev.Kind == "tool" && strings.EqualFold(ev.Tool, "read") && ev.ResultState == logfmt.ResultOK
		if ev.Kind == "tool" && i > 0 {
			if prev := tape.Events[i-1].Kind; prev == "tool" || prev == "text" {
				span.step = index.rows[i-1].step
			}
			if read && previousRead {
				span.priorReads = index.rows[i-1].priorReads + 1
			}
		}
		previousRead = read
	}
	tape.Events = nil
	if tapeBytes(tape) > 64<<10 {
		return
	}
	index.metadata = cloneTape(tape, true)
	c.mu.Lock()
	c.entries[c.next] = index
	c.next = (c.next + 1) % len(c.entries)
	c.mu.Unlock()
}

// A distinct type keeps the encoder and decoder hooks from calling themselves.
type indexedEvent logfmt.Event

func (index *activityIndex) marshal(tape logfmt.Tape) ([]byte, error) {
	positions := jsonv2.MarshalToFunc(func(enc *jsontext.Encoder, ev *logfmt.Event) error {
		start := enc.OutputOffset()
		if err := jsonv2.MarshalEncode(enc, (*indexedEvent)(ev)); err != nil {
			return err
		}
		index.rows = append(index.rows, activitySpan{start: start, end: enc.OutputOffset()})
		return nil
	})
	return jsonv2.Marshal(tape, json.DefaultOptionsV1(), jsonv2.WithMarshalers(positions))
}

// Rename changes ctime. Only publish the index for the file we wrote.
func (c *activityIndexCache) published(path string, written os.FileInfo, index *activityIndex, tape logfmt.Tape) {
	if written == nil || written.Size() < 32<<10 {
		return
	}
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(written, after) || after.Size() != written.Size() || !after.ModTime().Equal(written.ModTime()) {
		return
	}
	if file, ok := identityOf(after); ok {
		index.file = file
		c.store(index, tape)
	}
}

func (index *activityIndex) build(a *session.Artifact) (*logfmt.Tape, error) {
	var tape logfmt.Tape
	positions := jsonv2.UnmarshalFromFunc(func(dec *jsontext.Decoder, ev *logfmt.Event) error {
		start := dec.InputOffset()
		if err := jsonv2.UnmarshalDecode(dec, (*indexedEvent)(ev)); err != nil {
			return err
		}
		index.rows = append(index.rows, activitySpan{start: start, end: dec.InputOffset()})
		return nil
	})
	if err := jsonv2.UnmarshalRead(a.File, &tape, json.DefaultOptionsV1(), jsonv2.WithUnmarshalers(positions)); err != nil {
		return nil, err
	}
	tape.HideLegacyClaudeUsage()
	return &tape, nil
}

func (index *activityIndex) page(a *session.Artifact, q web.ActivityQuery, info *web.ActivityInfo) error {
	end := len(index.rows)
	if q.Before > 0 {
		end = min(end, q.Before)
	}
	start := max(0, end-q.Limit)
	first := index.rows[start]
	size := index.rows[end-1].end - first.start
	data := make([]byte, size+2)
	data[0], data[size+1] = '[', ']'
	if _, err := a.File.ReadAt(data[1:size+1], first.start); err != nil {
		return fmt.Errorf("reading activity page: %w", err)
	}
	// Both offsets point just past the preceding event, before the comma.
	if start > 0 {
		data = bytes.TrimLeft(data[1:], " \t\r\n")
		if data[0] != ',' {
			return fmt.Errorf("invalid event boundary at offset %d", first.start)
		}
		data[0] = '['
	}
	tape := cloneTape(index.metadata, false)
	if err := json.Unmarshal(data, &tape.Events); err != nil {
		return fmt.Errorf("parsing activity page: %w", err)
	}
	if len(tape.Events) != end-start || !a.Stable() {
		return fmt.Errorf("activity sidecar changed while reading page: %w", io.ErrUnexpectedEOF)
	}
	tape.HideLegacyClaudeUsage()
	info.Tape = &tape
	info.Offset, info.StepStart, info.PriorReads = start, first.step, first.priorReads
	if tape.Events[0].Kind != "tool" {
		info.StepStart = 0
	}
	return nil
}
