package attachments

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func meta(name string, data []byte) Meta {
	sum := sha256.Sum256(data)
	return Meta{Name: name, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
}

// binaryZip has NUL bytes, invalid UTF-8 and a CRLF so a text transform shows.
var binaryZip = append([]byte("PK\x03\x04\x00\xff\xfe\r\n"), bytes.Repeat([]byte{0, 1, 2, 0xff}, 4096)...)

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir(), "/boards/primary")
	require.NoError(t, err)
	return s
}

func TestStagePublishMaterializeRoundTrip(t *testing.T) {
	s := newStore(t)
	now := time.Now()
	want := meta("chat-settings.zip", binaryZip)
	staged, err := s.Stage(bytes.NewReader(binaryZip), want, now)
	require.NoError(t, err)
	got, err := s.Lookup(staged.UploadID, now)
	require.NoError(t, err)
	require.Equal(t, want, got.Meta)

	published, err := s.Publish("kon-abcd", "2026-12-17T15:18:38Z", map[string]Staged{"handoff": staged}, now)
	require.NoError(t, err)
	a := published["handoff"]
	require.Equal(t, want, a.Meta)
	_, err = s.Lookup(staged.UploadID, now)
	require.ErrorIs(t, err, ErrNotFound, "a published upload cannot be published twice")

	dst := filepath.Join(t.TempDir(), "invocation", "handoff", want.Name)
	require.NoError(t, s.Materialize("kon-abcd", "2026-12-17T15:18:38Z", a.ID, want, dst))
	copied, err := os.ReadFile(dst)
	require.NoError(t, err)
	require.Equal(t, binaryZip, copied)
	info, err := os.Stat(dst)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	require.Error(t, s.Materialize("kon-abcd", "2026-12-17T15:18:38Z", a.ID, want, dst), "a copy never overwrites a file")
}

func TestStageRefusesIncompleteOversizedOrCorruptUploads(t *testing.T) {
	good := meta("a.bin", binaryZip)
	for _, tc := range []struct {
		name string
		body []byte
		want Meta
		err  error
	}{
		{"short body", binaryZip[:100], good, ErrInvalid},
		{"long body", append(binaryZip, 'x'), good, ErrTooLarge},
		{"wrong digest", append(append([]byte{}, binaryZip[:len(binaryZip)-1]...), 'x'), good, ErrCorrupt},
		{"over limit", nil, Meta{Name: "big.zip", Size: MaxFileBytes + 1, SHA256: good.SHA256}, ErrTooLarge},
		{"path name", binaryZip, Meta{Name: "../a.bin", Size: good.Size, SHA256: good.SHA256}, ErrInvalid},
		{"hidden control", binaryZip, Meta{Name: "a\nb", Size: good.Size, SHA256: good.SHA256}, ErrInvalid},
		{"option name", binaryZip, Meta{Name: "-rf", Size: good.Size, SHA256: good.SHA256}, ErrInvalid},
		{"bad digest", binaryZip, Meta{Name: "a.bin", Size: good.Size, SHA256: "ABC"}, ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(t)
			_, err := s.Stage(bytes.NewReader(tc.body), tc.want, time.Now())
			require.ErrorIs(t, err, tc.err)
			entries, err := os.ReadDir(filepath.Join(s.Root(), "staging"))
			require.NoError(t, err)
			require.Empty(t, entries, "a refused upload leaves nothing behind")
		})
	}
}

func TestStageRefusesAFullBoard(t *testing.T) {
	s := newStore(t)
	filler := filepath.Join(s.Root(), "tickets", "x", "y")
	require.NoError(t, os.MkdirAll(filepath.Dir(filler), 0o700))
	f, err := os.Create(filler)
	require.NoError(t, err)
	require.NoError(t, f.Truncate(MaxBoardBytes-10))
	require.NoError(t, f.Close())
	_, err = s.Stage(bytes.NewReader(binaryZip), meta("a.bin", binaryZip), time.Now())
	require.ErrorIs(t, err, ErrTooLarge)
}

func TestPathServesOnlyTheOwningGeneration(t *testing.T) {
	s := newStore(t)
	now := time.Now()
	want := meta("design.zip", binaryZip)
	staged, err := s.Stage(bytes.NewReader(binaryZip), want, now)
	require.NoError(t, err)
	published, err := s.Publish("kon-abcd", "gen-1", map[string]Staged{"handoff": staged}, now)
	require.NoError(t, err)
	id := published["handoff"].ID
	_, err = s.Path("kon-abcd", "gen-1", id, want)
	require.NoError(t, err)

	other, err := Open(filepath.Dir(s.Root()), "/boards/secondary")
	require.NoError(t, err)
	for _, tc := range []struct {
		name string
		path func() (string, error)
	}{
		{"replacement ticket", func() (string, error) { return s.Path("kon-abcd", "gen-2", id, want) }},
		{"other ticket", func() (string, error) { return s.Path("kon-efgh", "gen-1", id, want) }},
		{"other board", func() (string, error) { return other.Path("kon-abcd", "gen-1", id, want) }},
		{"forged id", func() (string, error) { return s.Path("kon-abcd", "gen-1", "00000000000000000000000000000000", want) }},
		{"traversal id", func() (string, error) { return s.Path("kon-abcd", "gen-1", "../manifest.json", want) }},
		{"changed metadata", func() (string, error) {
			changed := want
			changed.Name = "other.zip"
			return s.Path("kon-abcd", "gen-1", id, changed)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.path()
			require.ErrorIs(t, err, ErrNotFound)
		})
	}

	blob := filepath.Join(filepath.Dir(mustPath(t, s, id, want)), id)
	require.NoError(t, os.WriteFile(blob, append([]byte("X"), binaryZip[1:]...), 0o600))
	_, err = s.Path("kon-abcd", "gen-1", id, want)
	require.ErrorIs(t, err, ErrCorrupt)
	require.NoError(t, os.Remove(blob))
	_, err = s.Path("kon-abcd", "gen-1", id, want)
	require.ErrorIs(t, err, ErrNotFound)

	require.NoError(t, s.RemoveTicket("kon-abcd"))
	_, err = os.Stat(filepath.Join(s.Root(), "tickets", "kon-abcd"))
	require.True(t, errors.Is(err, os.ErrNotExist))
}

func mustPath(t *testing.T, s *Store, id string, want Meta) string {
	t.Helper()
	path, err := s.Path("kon-abcd", "gen-1", id, want)
	require.NoError(t, err)
	return path
}

func TestPublishRefusesMissingOrOverQuotaUploads(t *testing.T) {
	s := newStore(t)
	now := time.Now()
	staged, err := s.Stage(bytes.NewReader(binaryZip), meta("a.zip", binaryZip), now)
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(s.Root(), "staging", staged.UploadID+".blob")))
	_, err = s.Publish("kon-abcd", "gen-1", map[string]Staged{"a": staged}, now)
	require.ErrorIs(t, err, ErrNotFound)
	_, err = os.Stat(filepath.Join(s.Root(), "tickets", "kon-abcd"))
	require.NoError(t, err)
	gens, err := os.ReadDir(filepath.Join(s.Root(), "tickets", "kon-abcd"))
	require.NoError(t, err)
	require.Empty(t, gens, "a failed publication leaves no generation")

	huge := Staged{UploadID: staged.UploadID, Meta: Meta{Name: "a", Size: MaxTicketBytes/2 + 1, SHA256: staged.Meta.SHA256}}
	_, err = s.Publish("kon-abcd", "gen-1", map[string]Staged{"a": huge, "b": huge}, now)
	require.ErrorIs(t, err, ErrTooLarge)
}

func TestSweepRemovesExpiredAndAbandonedFiles(t *testing.T) {
	s := newStore(t)
	now := time.Now()
	stage := func(name string) Staged {
		staged, err := s.Stage(bytes.NewReader(binaryZip), meta(name, binaryZip), now)
		require.NoError(t, err)
		return staged
	}
	expired := stage("old.zip")
	waiting := stage("new.zip")
	for _, suffix := range []string{".json", ".blob"} {
		old := now.Add(-2 * StagingTTL)
		require.NoError(t, os.Chtimes(filepath.Join(s.Root(), "staging", expired.UploadID+suffix), old, old))
	}
	_, err := s.Publish("kon-live", "gen", map[string]Staged{"a": stage("live.zip")}, now.Add(-time.Hour))
	require.NoError(t, err)
	_, err = s.Publish("kon-dead", "gen", map[string]Staged{"a": stage("dead.zip")}, now.Add(-time.Hour))
	require.NoError(t, err)
	_, err = s.Publish("kon-fresh", "gen", map[string]Staged{"a": stage("fresh.zip")}, now)
	require.NoError(t, err)
	_, err = s.Publish("kon-unread", "gen", map[string]Staged{"a": stage("unread.zip")}, now.Add(-time.Hour))
	require.NoError(t, err)
	_, err = s.Publish("kon-badmanifest", "gen", map[string]Staged{"a": stage("bad.zip")}, now.Add(-time.Hour))
	require.NoError(t, err)
	gens, err := os.ReadDir(filepath.Join(s.Root(), "tickets", "kon-badmanifest"))
	require.NoError(t, err)
	badDir := filepath.Join(s.Root(), "tickets", "kon-badmanifest", gens[0].Name())
	require.NoError(t, os.WriteFile(filepath.Join(badDir, "manifest.json"), []byte("{"), 0o600))
	old := now.Add(-time.Hour)
	require.NoError(t, os.Chtimes(badDir, old, old))

	err = s.Sweep(now, func(id, generation string) (bool, error) {
		if id == "kon-unread" {
			return false, errors.New("ticket file changed while reading")
		}
		return id == "kon-live" && generation == "gen", nil
	})
	require.ErrorContains(t, err, "kon-unread")
	require.ErrorContains(t, err, "manifest")
	_, err = s.Lookup(expired.UploadID, now)
	require.ErrorIs(t, err, ErrNotFound)
	_, err = s.Lookup(waiting.UploadID, now)
	require.NoError(t, err)
	for id, kept := range map[string]bool{"kon-live": true, "kon-dead": false, "kon-fresh": true, "kon-unread": true, "kon-badmanifest": true} {
		gens, _ := os.ReadDir(filepath.Join(s.Root(), "tickets", id))
		require.Equal(t, kept, len(gens) == 1, id)
	}
}

func TestLookupRefusesExpiredUploads(t *testing.T) {
	s := newStore(t)
	now := time.Now()
	staged, err := s.Stage(io.LimitReader(bytes.NewReader(binaryZip), int64(len(binaryZip))), meta("a.zip", binaryZip), now)
	require.NoError(t, err)
	_, err = s.Lookup(staged.UploadID, now.Add(StagingTTL+time.Second))
	require.ErrorIs(t, err, ErrNotFound)
	_, err = s.Lookup("../../etc", now)
	require.ErrorIs(t, err, ErrNotFound)
}
