package web

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/creack/pty/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/tmux"
)

func TestHandleTerminalWS_NoSession(t *testing.T) {
	svc := &mockTerminalService{hasSession: false}
	srv := startTerminalTestServer(t, svc, uniqueSession(t))

	// Attempt a plain HTTP GET — should get 404 before WebSocket upgrade.
	resp, err := http.Get(fmt.Sprintf("http://%s/ws/terminal/nonexistent", srv.Addr()))
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
}

func TestHandleTerminalWS_SessionExists_UpgradesWebSocket(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping tmux integration test in short mode")
	}
	requireTmux(t)
	isolateTmux(t)

	// A non-default session name also proves the handler attaches to the
	// session the server was given rather than probing "kontora".
	session := uniqueSession(t)
	taskID := "test-term-ws"
	startTmuxWindow(t, session, taskID)

	svc := &mockTerminalService{hasSession: true}
	srv := startTerminalTestServer(t, svc, session)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn, resp, err := websocket.Dial(ctx, fmt.Sprintf("ws://%s/ws/terminal/%s?cols=80&rows=24", srv.Addr(), taskID),
		&websocket.DialOptions{CompressionMode: websocket.CompressionContextTakeover})
	require.NoError(t, err)
	if resp != nil && resp.Body != nil {
		defer resp.Body.Close()
	}
	defer func() { _ = conn.CloseNow() }()
	assert.Contains(t, resp.Header.Get("Sec-WebSocket-Extensions"), "permessage-deflate")

	// Send some output to the tmux window. Through tmux.SendKeys, not a raw
	// send-keys: the viewer this test just dialled is a read-only client, and a
	// bare send-keys is refused while one is attached.
	require.NoError(t, tmux.SendKeys(session, taskID, "echo hello-from-tmux"))

	// Read until we see the expected output or timeout.
	var received strings.Builder
	readCtx, readCancel := context.WithTimeout(ctx, 3*time.Second)
	defer readCancel()

	for {
		_, data, err := conn.Read(readCtx)
		if err != nil {
			break
		}
		received.Write(data)
		if strings.Contains(received.String(), "hello-from-tmux") {
			break
		}
	}

	assert.Contains(t, received.String(), "hello-from-tmux")
	conn.Close(websocket.StatusNormalClosure, "")
}

func TestHandleTerminalWS_ViewerWindowIsolationAndCleanup(t *testing.T) {
	if testing.Short() {
		t.Skip("tmux integration")
	}
	requireTmux(t)
	isolateTmux(t)
	session, ticket := uniqueSession(t), "ticket"
	startTmuxWindow(t, session, ticket)
	startTmuxWindow(t, session+"-other", ticket)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	target, err := tmux.ResolveExactWindowIdentity(ctx, session, ticket)
	require.NoError(t, err)
	run := func(args ...string) string {
		return viewerTmux(t, AutomationTerminalTarget{Identity: target}, args...)
	}
	run("set-option", "-g", "base-index", "7")
	run("new-window", "-d", "-t", target.SessionID, "-n", "sibling", "--", "/bin/sleep", "30")
	original := run("list-windows", "-t", target.SessionID, "-F", "#{window_id}")
	require.Len(t, strings.Fields(original), 2)

	srv := startTerminalTestServer(t, &mockTerminalService{hasSession: true}, session)
	//nolint:bodyclose // websocket.Dial manages the handshake response body.
	conn, _, err := websocket.Dial(ctx, fmt.Sprintf("ws://%s/ws/terminal/%s?session=ignored&window=sibling", srv.Addr(), ticket), nil)
	require.NoError(t, err)
	defer func() { _ = conn.CloseNow() }()
	clientArgs := []string{"list-clients", "-f", "#{m:kontora-view-*,#{client_session}}", "-F", "#{session_id}"}
	var viewerID string
	require.Eventually(t, func() bool {
		viewerID = run(clientArgs...)
		return strings.HasPrefix(viewerID, "$")
	}, 3*time.Second, 20*time.Millisecond)
	assert.Equal(t, "7 "+target.WindowID, run("list-windows", "-t", viewerID, "-F", "#{window_index} #{window_id}"))
	assert.Equal(t, "0", run("display-message", "-p", "-t", viewerID+":", "#{session_grouped}"))

	require.NoError(t, conn.CloseNow())
	requireTmuxOutput(t, "", "list-sessions", "-f", "#{m:kontora-view-*,#{session_name}}", "-F", "#{session_id}")
	assert.Equal(t, original, run("list-windows", "-t", target.SessionID, "-F", "#{window_id}"))
}

func TestTicketTerminalUsesRecordedWindowInBothStreams(t *testing.T) {
	requireTmux(t)
	for _, stream := range []string{"attach", "pane"} {
		t.Run(stream, func(t *testing.T) {
			isolateTmux(t)
			const session, ticket, viewer = "agent", "ticket", "retained-link"
			startTmuxWindow(t, session, ticket)
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			target, err := tmux.ResolveExactWindowIdentity(ctx, session, ticket)
			require.NoError(t, err)
			run := func(args ...string) string { return viewerTmux(t, AutomationTerminalTarget{Identity: target}, args...) }
			run("new-session", "-d", "-s", viewer, "--", "/bin/sleep", "60")
			run("link-window", "-s", target.WindowID, "-t", "="+viewer+":")
			run("rename-window", "-t", target.WindowID, "renamed")
			run("kill-session", "-t", target.SessionID)
			startTmuxWindow(t, session, ticket)

			srv := startTerminalTestServer(t, &mockTerminalService{hasSession: true, target: target}, session)
			url := fmt.Sprintf("ws://%s/ws/terminal/%s?stream=%s", srv.Addr(), ticket, stream)
			//nolint:bodyclose // websocket.Dial manages the handshake response body.
			conn, _, err := websocket.Dial(ctx, url, nil)
			require.NoError(t, err)
			defer func() { _ = conn.CloseNow() }()
			run("send-keys", "-c", "/dev/null", "-t", target.WindowID, "echo recorded-window-output", "Enter")
			var received strings.Builder
			for !strings.Contains(received.String(), "recorded-window-output") {
				_, msg, err := conn.Read(ctx)
				require.NoError(t, err)
				received.Write(msg)
			}
			require.NoError(t, tmux.KillWindowIdentity(target))
			//nolint:bodyclose // websocket.Dial manages the handshake response body.
			unexpectedConn, resp, err := websocket.Dial(ctx, url, nil)
			if unexpectedConn != nil {
				_ = unexpectedConn.CloseNow()
			}
			require.Error(t, err)
			require.NotNil(t, resp)
			assert.Equal(t, http.StatusNotFound, resp.StatusCode)
			assert.True(t, tmux.HasWindow(session, ticket))
		})
	}
}

func TestRenderedViewerUnreportedIDSkipsCleanup(t *testing.T) {
	for _, tc := range []struct{ name, filter, wantCount string }{
		{"missing ID", `/usr/bin/sed 's/^.*$/invalid/'`, "2"},
		{"valid ID with bad index", `/usr/bin/cut -f 1`, "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := viewerTarget(t, 7)
			realTmux, err := exec.LookPath("tmux")
			require.NoError(t, err)
			dir := t.TempDir()
			quotedTmuxPath := tmuxCommandQuote(realTmux)
			script := "#!/bin/sh\ncase \"$*\" in *new-session*) " + quotedTmuxPath + " \"$@\" | " + tc.filter + "; exit;; esac\nexec " + quotedTmuxPath + " \"$@\"\n"
			require.NoError(t, os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755))
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			_, err = createRenderedViewer(context.Background(), target.Identity, "kontora-view-", 80, 24)
			require.Error(t, err)
			assert.Equal(t, tc.wantCount, viewerTmux(t, target, "display-message", "-p", "#{server_sessions}"))
		})
	}
}

func tmuxCommandQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

func TestStreamRenderedPTY(t *testing.T) {
	for _, disconnect := range []bool{false, true} {
		t.Run(fmt.Sprintf("disconnect=%t", disconnect), func(t *testing.T) {
			payload := strings.Repeat("x", 2*ptyReadBufSize) + "final-pty-output"
			if disconnect {
				payload = "ready"
			}
			type result struct {
				state *os.ProcessState
				err   error
			}
			done := make(chan result, 1)
			s := &Server{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := websocket.Accept(w, r, nil)
				if err != nil {
					done <- result{err: err}
					return
				}
				defer conn.Close(websocket.StatusNormalClosure, "")
				ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
				defer cancel()
				script := `printf '%s' "$1"`
				if disconnect {
					script += `; exec /bin/sleep 30`
				}
				cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script, "sh", payload)
				err = s.streamRenderedPTY(ctx, cancel, conn, cmd, pty.Winsize{Rows: 24, Cols: 80}, "test", false, nil)
				done <- result{cmd.ProcessState, err}
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			//nolint:bodyclose // websocket.Dial manages the handshake response body.
			conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
			require.NoError(t, err)
			defer func() { _ = conn.CloseNow() }()

			var received strings.Builder
			for {
				kind, data, err := conn.Read(ctx)
				if err != nil {
					require.False(t, disconnect, "reader closed before client disconnected: %v", err)
					require.Equal(t, websocket.StatusNormalClosure, websocket.CloseStatus(err))
					break
				}
				require.Equal(t, websocket.MessageBinary, kind)
				received.Write(data)
				if disconnect && received.String() == payload {
					require.NoError(t, conn.CloseNow())
					break
				}
			}
			require.NoError(t, ctx.Err())
			require.Equal(t, payload, received.String())
			select {
			case got := <-done:
				require.NoError(t, got.err)
				require.NotNil(t, got.state, "attach child must be reaped")
				assert.Equal(t, !disconnect, got.state.Success())
			case <-ctx.Done():
				t.Fatal("terminal did not reap child after stream ended")
			}
		})
	}
}

func TestHandleTerminalWS_ViewerSizing(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping tmux integration test in short mode")
	}
	requireTmux(t)

	tests := []struct {
		name            string
		rw              bool
		unrelatedClient bool
		resize          bool
		wantWidth       string
		wantReadOnly    string
	}{
		{"read-only alone", false, false, false, "200", "1"},
		{"read-only with unrelated client", false, true, false, "200", "1"},
		{"read-only resized with unrelated client", false, true, true, "210", "1"},
		{"read-write with unrelated client", true, true, false, "200", "0"},
	}
	for _, stream := range []struct {
		name, query, controlMode string
	}{
		{"attach", "", "0"},
		{"pane", "&stream=pane", "1"},
	} {
		t.Run(stream.name, func(t *testing.T) {
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					isolateTmux(t)
					session := uniqueSession(t)
					id := "sizing"
					startTmuxWindow(t, session, id)
					if tt.unrelatedClient {
						other := session + "-unrelated"
						startTmuxWindow(t, other, "other")
						attachNormalClient(t, other)
					}

					srv := startTerminalTestServer(t, &mockTerminalService{hasSession: true}, session)
					ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer cancel()
					url := fmt.Sprintf("ws://%s/ws/terminal/%s?cols=200&rows=50%s", srv.Addr(), id, stream.query)
					if tt.rw {
						url += "&rw=1"
					}
					conn, resp, err := websocket.Dial(ctx, url, nil)
					require.NoError(t, err)
					if resp != nil && resp.Body != nil {
						defer resp.Body.Close()
					}
					defer func() { _ = conn.CloseNow() }()
					go func() {
						for {
							if _, _, err := conn.Read(ctx); err != nil {
								return
							}
						}
					}()

					requireTmuxOutput(t, tt.wantReadOnly+" "+stream.controlMode, "list-clients", "-F", "#{client_readonly} #{client_control_mode}",
						"-f", "#{m:kontora-view-*,#{client_session}}")
					if tt.resize {
						require.NoError(t, conn.Write(ctx, websocket.MessageText, []byte(`{"type":"resize","cols":210,"rows":55}`)))
					}
					requireTmuxOutput(t, tt.wantWidth, "display-message", "-p", "-t", tmux.WindowTarget(session, id), "#{pane_width}")
				})
			}
		})
	}
}

func TestClampDim(t *testing.T) {
	tests := []struct {
		name string
		in   int
		want uint16
	}{
		{"negative", -1, 1},
		{"zero", 0, 1},
		{"minimum", 1, 1},
		{"below the cap", 240, 240},
		{"at the cap", maxTerminalDim, maxTerminalDim},
		{"above the cap", maxTerminalDim + 1, maxTerminalDim},
		// uint16(65536) is 0, which would leave tmux and the pty with no columns.
		{"past uint16", 65536, maxTerminalDim},
		{"maximum int", int(^uint(0) >> 1), maxTerminalDim},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, clampDim(tt.in))
		})
	}
}

// stubWriter records the payload of every websocket write, and blocks until the
// write context expires once blocked is set.
type stubWriter struct {
	blocked bool
	writes  [][]byte
}

func (w *stubWriter) Write(ctx context.Context, _ websocket.MessageType, p []byte) error {
	if w.blocked {
		<-ctx.Done()
		return ctx.Err()
	}
	w.writes = append(w.writes, append([]byte(nil), p...))
	return nil
}

func TestPipeOutput(t *testing.T) {
	tests := []struct {
		name         string
		payload      []byte
		blocked      bool
		writeTimeout time.Duration
		wantWrites   [][]byte
	}{
		{
			name:         "burst filling the read buffer becomes one frame",
			payload:      bytes.Repeat([]byte("x"), ptyReadBufSize),
			writeTimeout: time.Second,
			wantWrites:   [][]byte{bytes.Repeat([]byte("x"), ptyReadBufSize)},
		},
		{
			name:         "echo-sized output is forwarded without waiting",
			payload:      []byte("ls\r\n"),
			writeTimeout: time.Second,
			wantWrites:   [][]byte{[]byte("ls\r\n")},
		},
		{
			name:         "a client that stops reading is dropped at the deadline",
			payload:      []byte("hello"),
			blocked:      true,
			writeTimeout: 50 * time.Millisecond,
			wantWrites:   nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := &Server{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
			w := &stubWriter{blocked: tt.blocked}

			done := make(chan struct{})
			go func() {
				defer close(done)
				srv.pipeOutput(context.Background(), w, bytes.NewReader(tt.payload), "tst-001", tt.writeTimeout)
			}()

			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("pipeOutput did not return; a stalled client would hold the pty read loop")
			}
			assert.Equal(t, tt.wantWrites, w.writes)
		})
	}
}

// mockTerminalService is a minimal TicketService mock for terminal tests.
type mockTerminalService struct {
	hasSession bool
	session    string
	target     tmux.WindowIdentity
}

func (m *mockTerminalService) ListTickets(ListTicketsOptions) []TicketInfo { return nil }
func (m *mockTerminalService) RunningAgents() int                          { return 0 }
func (m *mockTerminalService) GetTicket(_ string) (TicketInfo, error) {
	return TicketInfo{}, ErrTicketNotFound
}
func (m *mockTerminalService) CreateTicket(_ CreateTicketRequest) (TicketInfo, error) {
	return TicketInfo{}, nil
}
func (m *mockTerminalService) GetConfig() ConfigInfo   { return ConfigInfo{} }
func (m *mockTerminalService) ThemePreference() string { return "system" }
func (m *mockTerminalService) PutThemePreference(theme string) (ThemeSnapshot, error) {
	return ThemeSnapshot{Preference: theme}, nil
}
func (m *mockTerminalService) DeleteTicket(_ string) error                            { return nil }
func (m *mockTerminalService) PauseTicket(_ string) error                             { return nil }
func (m *mockTerminalService) RetryTicket(_ string) error                             { return nil }
func (m *mockTerminalService) WorkflowRestart(_ string) error                         { return nil }
func (m *mockTerminalService) WorkflowRecover(_, _ string, _ uint64) error            { return nil }
func (m *mockTerminalService) RunTicket(_ string) error                               { return nil }
func (m *mockTerminalService) SkipStage(_ string) error                               { return nil }
func (m *mockTerminalService) SetStage(_ string, _ string) error                      { return nil }
func (m *mockTerminalService) ScheduleTicket(_ string, _ ScheduleTicketRequest) error { return nil }
func (m *mockTerminalService) MoveTicket(_ string, _ string) error                    { return nil }
func (m *mockTerminalService) ListArchivedTickets() []ArchivedTicketInfo              { return nil }
func (m *mockTerminalService) ArchiveTicket(_ string, _ string) error                 { return nil }
func (m *mockTerminalService) RestoreTicket(_ string) error                           { return nil }
func (m *mockTerminalService) AddNote(_ string, _ AddNoteRequest) error               { return nil }
func (m *mockTerminalService) EditNote(_, _, _ string) error                          { return nil }
func (m *mockTerminalService) DeleteNote(_, _ string) error                           { return nil }
func (m *mockTerminalService) SetReaction(_, _, _, _ string, _ bool) error            { return nil }
func (m *mockTerminalService) SetSummary(_ string, _ string) error                    { return nil }
func (m *mockTerminalService) GetChanges(_ string) (ChangesInfo, error)               { return ChangesInfo{}, nil }
func (m *mockTerminalService) GetChain(_ string) (ChainInfo, error)                   { return ChainInfo{}, nil }
func (m *mockTerminalService) InitTicket(_ string, _ InitTicketRequest) error         { return nil }
func (m *mockTerminalService) AddDependency(_ string, _ string) error                 { return nil }
func (m *mockTerminalService) RemoveDependency(_ string, _ string) error              { return nil }
func (m *mockTerminalService) LinkTickets(_ string, _ []string) error                 { return nil }
func (m *mockTerminalService) UnlinkTickets(_ string, _ []string) error               { return nil }
func (m *mockTerminalService) SetParent(_ string, _ string) error                     { return nil }
func (m *mockTerminalService) ClearParent(_ string) error                             { return nil }
func (m *mockTerminalService) SetChildOrder(_ string, _ []string) error               { return nil }
func (m *mockTerminalService) UpdateTicket(_ string, _ UpdateTicketRequest) error     { return nil }
func (m *mockTerminalService) UploadTicket(_ []byte) (TicketInfo, error)              { return TicketInfo{}, nil }
func (m *mockTerminalService) GetLogs(LogQuery) (string, error) {
	return "", nil
}
func (m *mockTerminalService) GetActivity(ActivityQuery) (ActivityInfo, error) {
	return ActivityInfo{}, nil
}
func (m *mockTerminalService) GetStats(StatsQuery) (StatsInfo, error) { return StatsInfo{}, nil }
func (m *mockTerminalService) GetTicketCost(string) (TicketCostInfo, error) {
	return TicketCostInfo{}, nil
}
func (m *mockTerminalService) GetRawConfig() (string, error) { return "", nil }
func (m *mockTerminalService) PutRawConfig(_ string) error   { return nil }
func (m *mockTerminalService) Subscribe() (<-chan TicketEvent, func()) {
	return nil, func() {}
}
func (m *mockTerminalService) ResolveTicketTerminal(id string) (tmux.WindowIdentity, error) {
	if !m.hasSession {
		return tmux.WindowIdentity{}, ErrTicketNotFound
	}
	if m.target != (tmux.WindowIdentity{}) {
		present, err := tmux.InspectWindowIdentity(m.target)
		if err != nil || !present {
			return tmux.WindowIdentity{}, ErrTicketNotFound
		}
		return m.target, nil
	}
	return tmux.ResolveExactWindowIdentity(context.Background(), m.session, id)
}
func (m *mockTerminalService) StartPlannotatorReview(_ string) error {
	return nil
}
func (m *mockTerminalService) StartPlannotatorAnnotate(_ string) error {
	return nil
}
func (m *mockTerminalService) AssistantConfig() AssistantConfigInfo { return AssistantConfigInfo{} }
func (m *mockTerminalService) ListAssistantThreads() ([]AssistantThreadInfo, error) {
	return nil, nil
}
func (m *mockTerminalService) CreateAssistantThread(_ CreateAssistantThreadRequest) (AssistantThreadInfo, error) {
	return AssistantThreadInfo{}, ErrAssistantDisabled
}
func (m *mockTerminalService) GetAssistantThread(_ string) (AssistantThreadInfo, error) {
	return AssistantThreadInfo{}, ErrAssistantNotFound
}
func (m *mockTerminalService) DeleteAssistantThread(_ string) error { return nil }
func (m *mockTerminalService) AssistantActivity(_ AssistantActivityQuery) (AssistantActivityInfo, error) {
	return AssistantActivityInfo{}, nil
}
func (m *mockTerminalService) AssistantPartial(_ string) (AssistantPartialInfo, error) {
	return AssistantPartialInfo{}, nil
}
func (m *mockTerminalService) PostAssistantMessage(_ string, _ AssistantMessageRequest) error {
	return nil
}
func (m *mockTerminalService) StopAssistantTurn(_ string) error            { return nil }
func (m *mockTerminalService) ResolveAssistantGate(_ string, _ bool) error { return nil }
func (m *mockTerminalService) AskAssistantGate(_ AssistantGateAskRequest) (AssistantGateAskResponse, error) {
	return AssistantGateAskResponse{}, nil
}

// uniqueSession names a tmux session no other test binary or running daemon
// can share, so these tests never attach to or tear down real agent windows.
func uniqueSession(t *testing.T) string {
	t.Helper()
	return fmt.Sprintf("kontora-webtest-%d-%s", os.Getpid(), strings.ToLower(t.Name()))
}

func startTerminalTestServer(t *testing.T, svc *mockTerminalService, tmuxSession string) *Server {
	t.Helper()
	svc.session = tmuxSession
	return startTestServer(t, svc, NewSSEBroker(), "", tmuxSession)
}

func requireTmux(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not found, skipping")
	}
}

func isolateTmux(t *testing.T) {
	t.Helper()
	// tmux sockets must fit the Unix socket path limit, so avoid t.TempDir's test name.
	dir, err := os.MkdirTemp("", "kt")
	require.NoError(t, err)
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_TMPDIR", dir)
	t.Cleanup(func() {
		_ = exec.Command("tmux", "-N", "kill-server").Run()
		require.NoError(t, os.RemoveAll(dir))
	})
}

func attachNormalClient(t *testing.T, session string) {
	t.Helper()
	cmd := exec.Command("tmux", "attach-session", "-t", "="+session)
	cmd.Env = append(os.Environ(), "TERM=xterm-256color", "LANG=en_US.UTF-8")
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 24, Cols: 80})
	require.NoError(t, err)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(io.Discard, ptmx)
	}()
	t.Cleanup(func() {
		_ = ptmx.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		<-done
	})
	requireTmuxOutput(t, session+" 0", "list-clients", "-F", "#{client_session} #{client_readonly}")
}

func requireTmuxOutput(t *testing.T, want string, args ...string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var out []byte
	var err error
	for time.Now().Before(deadline) {
		out, err = exec.Command("tmux", args...).CombinedOutput()
		if err == nil && strings.TrimSpace(string(out)) == want {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("tmux %v: wanted %q, got %q (error: %v)", args, want, strings.TrimSpace(string(out)), err)
}

func startTmuxWindow(t *testing.T, session, window string) {
	t.Helper()
	newSession := exec.Command("tmux", "-f", "/dev/null", "new-session", "-d", "-s", session, "-n", window, "-x", "80", "-y", "24")
	newSession.Env = append(os.Environ(), "TERM=xterm")
	out, err := newSession.CombinedOutput()
	require.NoError(t, err, "failed to create tmux session: %s", out)

	t.Cleanup(func() {
		_ = exec.Command("tmux", "kill-session", "-t", "="+session).Run()
	})
}
