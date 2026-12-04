package pluginwire

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

func TestCodec(t *testing.T) {
	for _, tc := range []struct {
		name string
		msg  Message
		line string
	}{
		{"request", Message{JSONRPC: JSONRPC, ID: json.RawMessage(`9007199254740993`), Method: WaitProbe, Params: json.RawMessage(`{"mode":"build"}`)}, `{"jsonrpc":"2.0","id":9007199254740993,"method":"wait.probe","params":{"mode":"build"}}`},
		{"response", Message{JSONRPC: JSONRPC, ID: json.RawMessage(`"1"`), Result: json.RawMessage(`null`)}, `{"jsonrpc":"2.0","id":"1","result":null}`},
		{"error", Message{JSONRPC: JSONRPC, ID: json.RawMessage(`1`), Error: &Error{Code: HandlerError, Message: "try later", Data: &ErrorData{RetryAfter: "30s"}}}, `{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"try later","data":{"permanent":false,"retry_after":"30s"}}}`},
		{"notification", Message{JSONRPC: JSONRPC, Method: Log, Params: json.RawMessage(`{"level":"INFO","msg":"line 1\nline 2","attrs":{}}`)}, `{"jsonrpc":"2.0","method":"log","params":{"level":"INFO","msg":"line 1\nline 2","attrs":{}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stream bytes.Buffer
			enc := NewEncoder(&stream)
			for range 2 {
				if err := enc.Encode(tc.msg); err != nil {
					t.Fatal(err)
				}
			}
			if got, want := stream.String(), strings.Repeat(tc.line+"\n", 2); got != want {
				t.Fatalf("encoded %q, want %q", got, want)
			}
			dec := NewDecoder(&stream)
			for range 2 {
				got, err := dec.Decode()
				if err != nil || !reflect.DeepEqual(got, tc.msg) {
					t.Fatalf("decoded %#v, %v; want %#v", got, err, tc.msg)
				}
			}
			if _, err := dec.Decode(); !errors.Is(err, io.EOF) {
				t.Fatalf("end of stream: %v", err)
			}
		})
	}
}

func TestDecodeIgnoresCaseDistinctFields(t *testing.T) {
	const line = `{"jsonrpc":"2.0","id":null,"error":{"code":0,"message":"","Code":[],"MESSAGE":false,"data":{"permanent":true,"Permanent":false}},"JSONRPC":true,"ID":[],"ERROR":"extension"}`
	got, err := NewDecoder(strings.NewReader(line + "\n")).Decode()
	want := Message{JSONRPC: JSONRPC, ID: json.RawMessage(`null`), Error: &Error{Code: 0, Message: "", Data: &ErrorData{Permanent: true}}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("decoded %#v, %v; want %#v", got, err, want)
	}
}

func TestDescriptorDefaultsRoundTrip(t *testing.T) {
	d := Descriptor{Name: "test", Settings: []Field{
		{Name: "max", Type: "int", Default: int64(9223372036854775807)},
		{Name: "min", Type: "int", Default: int64(-9223372036854775808)},
		{Name: "zero", Type: "int", Default: 0},
		{Name: "false", Type: "bool", Default: false},
		{Name: "list", Type: "string_list", Default: []string{"test"}},
		{Name: "absent", Type: "string"},
	}}
	data, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	input := bytes.Replace(data, []byte(`"name":"test"`), []byte(`"name":"test","NAME":[]`), 1)
	input = bytes.Replace(input, []byte(`"default":9223372036854775807`), []byte(`"default":9223372036854775807,"DEFAULT":0`), 1)
	var got Descriptor
	if err := json.Unmarshal(input, &got); err != nil {
		t.Fatal(err)
	}
	if got.Settings[0].Default != json.Number("9223372036854775807") || got.Settings[1].Default != json.Number("-9223372036854775808") {
		t.Fatalf("integer defaults changed: %#v", got.Settings)
	}
	again, err := json.Marshal(got)
	if err != nil || !bytes.Equal(again, data) {
		t.Fatalf("descriptor round trip: got %s, %v; want %s", again, err, data)
	}
}

func TestDecodeInvalidFrame(t *testing.T) {
	for _, tc := range []struct {
		name string
		line string
		err  error
		text string
	}{
		{"partial line", `{"jsonrpc":"2.0","method":"log"}`, io.ErrUnexpectedEOF, ""},
		{"oversized partial line", strings.Repeat(" ", MaxMessageSize+1), ErrMessageTooLarge, ""},
		{"not an object", `[]` + "\n", nil, ""},
		{"two objects", `{"jsonrpc":"2.0","method":"log"} {"jsonrpc":"2.0","method":"log"}` + "\n", nil, ""},
		{"wrong version", `{"jsonrpc":"1.0","method":"log"}` + "\n", nil, ""},
		{"invalid id", `{"jsonrpc":"2.0","id":{},"method":"log"}` + "\n", nil, ""},
		{"both result and error", `{"jsonrpc":"2.0","id":1,"result":null,"error":{"code":-32000,"message":"error"}}` + "\n", nil, ""},
		{"missing code", `{"jsonrpc":"2.0","id":1,"error":{"message":"error"}}` + "\n", nil, "requires a code and a message"},
		{"missing message", `{"jsonrpc":"2.0","id":1,"error":{"code":-32000}}` + "\n", nil, "requires a code and a message"},
		{"null code", `{"jsonrpc":"2.0","id":1,"error":{"code":null,"message":"error"}}` + "\n", nil, "requires a code and a message"},
		{"null message", `{"jsonrpc":"2.0","id":1,"error":{"code":0,"message":null}}` + "\n", nil, "requires a code and a message"},
		{"response params", `{"jsonrpc":"2.0","id":1,"result":null,"params":null}` + "\n", nil, "plugin response cannot include params"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewDecoder(strings.NewReader(tc.line)).Decode(); err == nil || tc.err != nil && !errors.Is(err, tc.err) || !strings.Contains(err.Error(), tc.text) {
				t.Fatalf("got %v, want error %v containing %q", err, tc.err, tc.text)
			}
		})
	}
}

func TestCodecSizeLimit(t *testing.T) {
	const empty = `{"jsonrpc":"2.0","method":"log","params":{"msg":""}}`
	for _, tc := range []struct {
		name string
		size int
		err  error
	}{
		{"at limit", MaxMessageSize, nil},
		{"over limit", MaxMessageSize + 1, ErrMessageTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := strings.Repeat("x", tc.size-len(empty))
			var stream bytes.Buffer
			msg := Message{JSONRPC: JSONRPC, Method: Log, Params: json.RawMessage(`{"msg":"` + text + `"}`)}
			if err := NewEncoder(&stream).Encode(msg); !errors.Is(err, tc.err) {
				t.Fatalf("encode: %v, want %v", err, tc.err)
			}
			if tc.err == nil && stream.Len() != tc.size+1 || tc.err != nil && stream.Len() != 0 {
				t.Fatalf("encoded %d bytes", stream.Len())
			}
			line := strings.Replace(empty, `""`, `"`+text+`"`, 1) + "\n"
			if _, err := NewDecoder(strings.NewReader(line)).Decode(); !errors.Is(err, tc.err) {
				t.Fatalf("decode: %v, want %v", err, tc.err)
			}
		})
	}
}
