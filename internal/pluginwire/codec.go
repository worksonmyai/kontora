package pluginwire

import (
	"bufio"
	"bytes"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"sync"
)

const MaxMessageSize = 1 << 20 // JSON bytes, excluding the line feed.

var ErrMessageTooLarge = errors.New("plugin message exceeds 1 MiB")

type Decoder struct {
	r *bufio.Reader
}

func NewDecoder(r io.Reader) *Decoder {
	return &Decoder{r: bufio.NewReader(r)}
}

func (d *Decoder) Decode() (Message, error) {
	var line []byte
	for {
		part, err := d.r.ReadSlice('\n')
		if err == nil {
			part = part[:len(part)-1]
		}
		if len(line)+len(part) > MaxMessageSize {
			return Message{}, ErrMessageTooLarge
		}
		switch {
		case err == nil:
			if len(line) == 0 {
				return decodeMessage(part)
			}
			return decodeMessage(append(line, part...))
		case errors.Is(err, bufio.ErrBufferFull):
			line = append(line, part...)
		case errors.Is(err, io.EOF):
			if len(line)+len(part) != 0 {
				return Message{}, io.ErrUnexpectedEOF
			}
			return Message{}, io.EOF
		default:
			return Message{}, err
		}
	}
}

func decodeMessage(line []byte) (Message, error) {
	var m Message
	if err := jsonv2.Unmarshal(line, &m); err != nil {
		return Message{}, fmt.Errorf("decode plugin message: %w", err)
	}
	if err := m.validate(); err != nil {
		return Message{}, err
	}
	return m, nil
}

type Encoder struct {
	mu sync.Mutex
	w  io.Writer
}

func NewEncoder(w io.Writer) *Encoder {
	return &Encoder{w: w}
}

func (e *Encoder) Encode(m Message) error {
	if err := m.validate(); err != nil {
		return err
	}
	line, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("encode plugin message: %w", err)
	}
	if len(line) > MaxMessageSize {
		return ErrMessageTooLarge
	}
	line = append(line, '\n')
	e.mu.Lock()
	defer e.mu.Unlock()
	n, err := e.w.Write(line)
	if err == nil && n != len(line) {
		return io.ErrShortWrite
	}
	return err
}

func (m Message) validate() error {
	if m.JSONRPC != JSONRPC {
		return fmt.Errorf("plugin message requires jsonrpc %q", JSONRPC)
	}
	if id := bytes.TrimSpace(m.ID); len(id) > 0 {
		switch id[0] {
		case '"', 'n', '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		default:
			return errors.New("plugin message id must be a string, number or null")
		}
	}
	if m.Method != "" {
		if m.Result != nil || m.Error != nil {
			return errors.New("plugin request cannot include a result or error")
		}
		return nil
	}
	if m.Params != nil {
		return errors.New("plugin response cannot include params")
	}
	if m.ID == nil || (m.Result == nil) == (m.Error == nil) {
		return errors.New("plugin response requires an id and either a result or an error")
	}
	return nil
}
