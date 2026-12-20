package ticket

import (
	"fmt"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseFilesOrdered(t *testing.T) {
	for _, n := range []int{5, 65} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			paths := make([]string, n)
			for i := range paths {
				paths[i] = fmt.Sprintf("%03d.md", n-i)
			}
			var reads, visits []string
			pending := 0
			ParseFilesOrdered(paths, func(path string) ([]byte, os.FileInfo, error) {
				reads = append(reads, path)
				if path == paths[1] {
					return nil, nil, nil
				}
				pending++
				require.LessOrEqual(t, pending, 8)
				if n == 5 {
					require.Equal(t, 1, pending)
				}
				switch path {
				case paths[2]:
					return nil, nil, os.ErrPermission
				case paths[3]:
					return []byte("not a ticket"), nil, nil
				}
				return fmt.Appendf(nil, "---\nid: %s\n---\n", path), nil, nil
			}, func(f ParsedFile) {
				visits = append(visits, f.Path)
				pending--
				switch f.Path {
				case paths[2]:
					require.ErrorIs(t, f.Err, os.ErrPermission)
				case paths[3]:
					require.ErrorContains(t, f.Err, "parsing "+f.Path)
				default:
					require.NoError(t, f.Err)
					require.Equal(t, f.Path, f.Ticket.FilePath)
					require.Equal(t, f.Path, f.Ticket.ID)
				}
			})
			require.Equal(t, paths, reads)
			require.Equal(t, append([]string{paths[0]}, paths[2:]...), visits)
			require.Zero(t, pending)
		})
	}
}
