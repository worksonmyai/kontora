package lua

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

func BenchmarkLargeState(b *testing.B) {
	values := make(map[string]string, 4096)
	for i := range 4096 {
		values[fmt.Sprintf("item/%04d", i)] = strings.Repeat("a", 960)
	}
	data, err := json.MarshalIndent(values, "", "  ")
	if err != nil {
		b.Fatal(err)
	}
	for _, op := range []string{"get", "set"} {
		b.Run(op, func(b *testing.B) {
			o := Options{StateDir: b.TempDir()}
			if err := os.WriteFile(stateFilePath(o.StateDir), data, 0o600); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.SetBytes(int64(len(data)))
			for b.Loop() {
				if _, err := o.AccessState(b.Context(), op, "item/1000", json.RawMessage(`1`), nil); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
