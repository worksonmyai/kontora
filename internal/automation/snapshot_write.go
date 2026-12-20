package automation

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
)

// Each member includes its quoted key and value, but no comma. The slices point
// into the current state.json bytes, never into a previous snapshot.
type snapshotMember struct {
	key  string
	data []byte
}

type encodedHistory struct {
	version  int
	rawInput bool
	runs     []snapshotMember
	receipts []snapshotMember
}

func (st snapshotUpdate) encode(previousSize int) ([]byte, encodedHistory, error) {
	history := encodedHistory{version: st.Version}
	opts := json.DefaultOptionsV1()
	for _, run := range st.Runs {
		if len(run.Input) != 0 {
			// Keep raw input within the admission limit, including U+2028 and U+2029.
			opts = jsonv2.JoinOptions(opts, jsontext.PreserveRawStrings(true), jsontext.EscapeForHTML(false), jsontext.EscapeForJS(false))
			history.rawInput = true
			break
		}
	}
	// The first input changes escaping throughout the file. A version upgrade
	// can rename old receipts. Rebuild both indexes in either case and on open.
	base := st.base
	part := st.snapshot
	if base.version != st.Version || base.rawInput != history.rawInput {
		base = encodedHistory{}
		previousSize = 0
	} else {
		part.Runs = st.changed
		part.Receipts = make(map[string]receipt)
		if st.receiptKey != "" {
			part.Receipts[st.receiptKey] = st.Receipts[st.receiptKey]
		}
	}
	// Marshal changes at their real nesting depth, with the usual key order,
	// private fields, escaping and RawMessage handling.
	encoded := mapSnapshotRuns(part, func(run Run) storedRun {
		return storedRun{Run: run, Bot: run.Bot, TriggerChain: run.TriggerChain, DefinitionRevision: run.DefinitionRevision}
	})
	data, err := jsonv2.Marshal(encoded, opts)
	if err != nil {
		return nil, encodedHistory{}, err
	}
	// Only inspect the compact JSON we just produced. The file read at open
	// can have different whitespace, escaping or legacy input representations.
	dec := jsontext.NewDecoder(bytes.NewBuffer(data), opts)
	if _, err := dec.ReadToken(); err != nil {
		return nil, encodedHistory{}, err
	}
	out := make([]byte, 0, previousSize+len(data)+1)
	start := 0
	for dec.PeekKind() != '}' {
		name, err := dec.ReadToken()
		if err != nil {
			return nil, encodedHistory{}, err
		}
		var prior []snapshotMember
		var members *[]snapshotMember
		switch name.String() {
		case "runs":
			prior, members = base.runs, &history.runs
		case "receipts":
			prior, members = base.receipts, &history.receipts
		default:
			if err := dec.SkipValue(); err != nil {
				return nil, encodedHistory{}, err
			}
			continue
		}
		if _, err := dec.ReadToken(); err != nil { // opening brace
			return nil, encodedHistory{}, err
		}
		out = append(out, data[start:dec.InputOffset()]...)
		out, *members, err = mergeMembers(out, prior, data, dec, len(st.Runs))
		if err != nil {
			return nil, encodedHistory{}, err
		}
		start = int(dec.InputOffset())
		if _, err := dec.ReadToken(); err != nil { // closing brace
			return nil, encodedHistory{}, err
		}
	}
	if len(history.runs) != len(st.Runs) || len(history.receipts) != len(st.Receipts) {
		return nil, encodedHistory{}, errors.New("incomplete snapshot history")
	}
	out = append(out, data[start:]...)
	return append(out, '\n'), history, nil
}

// Both lists use the encoder's string key order. A changed member replaces
// the previous one with the same key. History otherwise only grows.
func mergeMembers(out []byte, prior []snapshotMember, data []byte, dec *jsontext.Decoder, count int) ([]byte, []snapshotMember, error) {
	members := make([]snapshotMember, 0, count)
	add := func(m snapshotMember) {
		if len(members) != 0 {
			out = append(out, ',')
		}
		start := len(out)
		out = append(out, m.data...)
		members = append(members, snapshotMember{key: m.key, data: out[start:]})
	}
	for dec.PeekKind() != '}' {
		start := int(dec.InputOffset())
		name, err := dec.ReadToken()
		if err != nil {
			return nil, nil, err
		}
		if data[start] == ',' {
			start++
		}
		key := name.String()
		if err := dec.SkipValue(); err != nil {
			return nil, nil, err
		}
		for len(prior) != 0 && prior[0].key < key {
			add(prior[0])
			prior = prior[1:]
		}
		if len(prior) != 0 && prior[0].key == key {
			prior = prior[1:]
		}
		add(snapshotMember{key: key, data: data[start:dec.InputOffset()]})
	}
	for _, m := range prior {
		add(m)
	}
	return out, members, nil
}
