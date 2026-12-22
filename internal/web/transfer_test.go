package web

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
)

const transferTestOperation = "12345678-1234-4abc-8123-123456789abc"

func transferTestRequest() TransferRequest {
	return TransferRequest{ID: "one", Source: "primary", Destination: "server-studio", Operation: transferTestOperation, Revision: "rev", Review: "review",
		Settings: ticket.TransferSettings{Agent: new("writer"), Notify: []string{}}}
}

type transferTestService struct {
	mockService
	mu      sync.Mutex
	client  string
	actions []string
	saved   *TransferPacket
	state   string
	refuse  string
}

func (s *transferTestService) calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.actions...)
}

func (s *transferTestService) PeerTransfer(_ context.Context, client, action string, packet TransferPacket) (TransferResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.actions = append(s.actions, action)
	var result TransferResult
	if client != s.client || action == s.refuse {
		return result, errors.New("refused " + action)
	}
	q := packet.Request
	detail := &TicketInfo{ID: q.ID, CanClaim: true, CanAnnotate: true, Title: "arrived"}
	switch action {
	case "prepare":
		if q.InvocationID != "stopped" {
			return result, errors.New("missing invocation")
		}
	case "snapshot":
		packet.Request.Revision = "rev"
		packet.Markdown = []byte("private markdown")
		packet.Reactions = []byte{}
		packet.Previous = "76543210-1234-4abc-8123-123456789abc"
		result.Packet = &packet
	case "preview", "stage", "withdraw":
		if string(packet.Markdown) != "private markdown" || packet.Previous == "" || packet.Reactions == nil || !reflect.DeepEqual(q.Settings, transferTestRequest().Settings) {
			return result, errors.New("missing transfer data")
		}
		if action == "preview" {
			result.Reply = TransferReply{Ticket: detail, Review: "review", Revision: q.Revision}
			break
		}
		if q.Review != "review" {
			return result, errors.New("wrong review")
		}
		s.saved = &packet
		s.state = map[string]string{"stage": "staged", "withdraw": "withdrawn"}[action]
		if s.refuse == "after-"+action {
			return result, errors.New("failed after writing receipt")
		}
	case "status":
		result.Packet = s.saved
	case "cancel":
		if s.state == "unknown" {
			s.saved, s.state = &packet, "aborted"
		}
	case "publish", "abort":
		if s.saved == nil || q.Operation != s.saved.Request.Operation || s.state != "staged" {
			return result, errors.New("not staged")
		}
		s.state = map[string]string{"publish": "completed", "abort": "aborted"}[action]
	default:
		return result, errors.New("unexpected action: " + action)
	}
	result.Reply.State = s.state
	if s.state == "completed" {
		result.Reply.Ticket = detail
	}
	return result, nil
}

func transferTestOwner(t *testing.T, svc TicketService) *Server {
	t.Helper()
	access := config.RemoteAccess{ID: "studio", Clients: []config.RemoteClient{
		{Name: "dashboard", TicketTransfer: "move", TokenFile: peerTokenFile(t, "secret-peer")},
		{Name: "reader", PluginAccess: "commands", TicketTransfer: "off", TokenFile: peerTokenFile(t, "other")},
	}}
	owner, err := New(svc, NewSSEBroker(), "127.0.0.1", 0, "operator", nil, "", slog.Default(), WithPeers(access, nil))
	require.NoError(t, err)
	t.Cleanup(owner.stopPeers)
	return owner
}

func transferTestBoards(t *testing.T, lose string, refuse string) (*Server, *transferTestService, *transferTestService) {
	t.Helper()
	local := &transferTestService{client: "server-studio", state: "unknown", refuse: refuse}
	remote := &transferTestService{client: "client-dashboard", state: "unknown", refuse: refuse}
	owner := transferTestOwner(t, remote)
	var lost atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "Bearer secret-peer" || r.Header.Get(peerBoardHeader) != "studio" {
			t.Error("wrong credentials on peer request")
		}
		if r.URL.Path == peerPrefix+"transfers/"+lose && !lost.Swap(true) {
			owner.httpSrv.Handler.ServeHTTP(httptest.NewRecorder(), r)
			panic(http.ErrAbortHandler)
		}
		owner.httpSrv.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return peerBoard(t, server.URL, local), local, remote
}

func transferTestPost(t *testing.T, srv *Server, path, token string, payload any, code int) TransferReply {
	t.Helper()
	data, err := json.Marshal(payload)
	require.NoError(t, err)
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+path, strings.NewReader(string(data)))
	r.RemoteAddr = "127.0.0.1:1234"
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set(peerBoardHeader, "studio")
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Cookie", "login=browser")
	w := httptest.NewRecorder()
	srv.httpSrv.Handler.ServeHTTP(w, r)
	require.Equal(t, code, w.Code, w.Body.String())
	require.NotContains(t, w.Body.String(), `"packet"`)
	var reply TransferReply
	if w.Code != http.StatusMethodNotAllowed {
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &reply))
	}
	return reply
}

func TestTicketTransfer(t *testing.T) {
	for _, direction := range []string{"send", "receive"} {
		t.Run(direction, func(t *testing.T) {
			s, local, remote := transferTestBoards(t, "", "")
			q := transferTestRequest()
			source, dest := local, remote
			wantSource := "server-studio"
			if direction == "receive" {
				q.Source, q.Destination = q.Destination, q.Source
				source, dest = dest, source
				wantSource = ""
			}
			caps := TransferRequest{Source: q.Source, Destination: q.Destination}
			require.True(t, transferTestPost(t, s, "/api/transfers/capabilities", "operator", caps, 200).Enabled)
			require.Empty(t, local.calls())
			require.Empty(t, remote.calls())
			prepare := caps
			prepare.ID = q.ID
			transferTestPost(t, s, "/api/transfers/prepare", "operator", prepare, 400)
			prepare.InvocationID = "stopped"
			transferTestPost(t, s, "/api/transfers/preview", "operator", prepare, 400)
			transferTestPost(t, s, "/api/transfers/prepare", "operator", prepare, 200)
			require.Equal(t, []string{"prepare"}, source.calls())
			require.Empty(t, dest.calls())
			preview := caps
			preview.ID, preview.Settings = q.ID, q.Settings
			r := transferTestPost(t, s, "/api/transfers/preview", "operator", preview, 200)
			require.Equal(t, q.Revision, r.Revision)
			require.Equal(t, q.Review, r.Review)
			require.NotNil(t, r.Ticket)
			require.Equal(t, wantSource, r.Ticket.Source)
			for range 2 {
				r = transferTestPost(t, s, "/api/transfers/confirm", "operator", q, 200)
				require.Equal(t, "completed", r.State)
				require.NotNil(t, r.Ticket)
				require.Equal(t, wantSource, r.Ticket.Source)
				if wantSource != "" {
					require.False(t, r.Ticket.CanClaim || r.Ticket.CanAnnotate)
				}
			}
			q.Settings.Notify = nil
			transferTestPost(t, s, "/api/transfers/confirm", "operator", q, 409)
			require.Equal(t, []string{"prepare", "snapshot", "status", "snapshot", "withdraw"}, source.calls())
			require.Equal(t, []string{"preview", "status", "stage", "publish", "status", "status"}, dest.calls())
		})
	}
}

func TestTicketTransferLostReply(t *testing.T) {
	for _, action := range []string{"stage", "withdraw", "publish"} {
		t.Run(action, func(t *testing.T) {
			s, source, dest := transferTestBoards(t, action, "")
			q := transferTestRequest()
			if action == "withdraw" {
				q.Source, q.Destination = q.Destination, q.Source
				source, dest = dest, source
			}
			require.Equal(t, "pending", transferTestPost(t, s, "/api/transfers/confirm", "operator", q, 200).State)
			status := TransferRequest{ID: q.ID, Source: q.Source, Destination: q.Destination, Operation: q.Operation}
			if action == "stage" {
				transferTestPost(t, s, "/api/transfers/status", "operator", status, 409)
				require.Contains(t, source.calls(), "cancel")
				require.Contains(t, dest.calls(), "abort")
				require.NotContains(t, source.calls(), "withdraw")
				require.NotContains(t, dest.calls(), "publish")
				return
			}
			r := transferTestPost(t, s, "/api/transfers/status", "operator", status, 200)
			require.Equal(t, "completed", r.State)
			require.NotContains(t, dest.calls(), "abort")
			require.Equal(t, 1, strings.Count(strings.Join(source.calls(), ","), "withdraw"))
			require.Equal(t, 1, strings.Count(strings.Join(dest.calls(), ","), "publish"))
		})
	}
}

func TestTicketTransferWithdrawalErrorAfterWrite(t *testing.T) {
	s, source, dest := transferTestBoards(t, "", "after-withdraw")
	q := transferTestRequest()
	require.Equal(t, "pending", transferTestPost(t, s, "/api/transfers/confirm", "operator", q, 200).State)
	require.NotContains(t, dest.calls(), "abort")
	status := TransferRequest{ID: q.ID, Source: q.Source, Destination: q.Destination, Operation: q.Operation}
	require.Equal(t, "completed", transferTestPost(t, s, "/api/transfers/status", "operator", status, 200).State)
	require.Equal(t, []string{"status", "snapshot", "withdraw", "status", "status"}, source.calls())
}

func TestTicketTransferConflictingReceipts(t *testing.T) {
	s, source, dest := transferTestBoards(t, "", "publish")
	q := transferTestRequest()
	require.Equal(t, "pending", transferTestPost(t, s, "/api/transfers/confirm", "operator", q, 200).State)
	source.mu.Lock()
	source.saved.Request.Review = "other"
	source.mu.Unlock()
	status := TransferRequest{ID: q.ID, Source: q.Source, Destination: q.Destination, Operation: q.Operation}
	require.Equal(t, "pending", transferTestPost(t, s, "/api/transfers/status", "operator", status, 200).State)
	require.Equal(t, []string{"status", "stage", "publish", "status"}, dest.calls())
}

func TestTicketTransferRefusal(t *testing.T) {
	for _, action := range []string{"stage", "withdraw"} {
		t.Run(action, func(t *testing.T) {
			s, local, remote := transferTestBoards(t, "", action)
			q := transferTestRequest()
			if action == "withdraw" {
				q.Source, q.Destination = q.Destination, q.Source
			}
			r := transferTestPost(t, s, "/api/transfers/confirm", "operator", q, 409)
			require.Equal(t, "refused "+action, r.Error)
			if action == "withdraw" {
				require.Contains(t, local.calls(), "abort")
			} else {
				require.NotContains(t, local.calls(), "withdraw")
			}
			require.NotContains(t, remote.calls(), "publish")
		})
	}
}

func TestTicketTransferAccess(t *testing.T) {
	remote := &transferTestService{}
	s := transferTestOwner(t, remote)
	q := transferTestRequest()
	packet := TransferPacket{Request: q, Markdown: []byte("ticket")}
	path := peerPrefix + "transfers/"
	transferTestPost(t, s, path+"stage", "operator", packet, 401)
	transferTestPost(t, s, path+"stage", "other", packet, 403)
	prepare := TransferPacket{Request: TransferRequest{ID: q.ID, Source: q.Source, Destination: q.Destination, InvocationID: "stopped"}}
	transferTestPost(t, s, path+"prepare", "secret-peer", prepare, 400)
	prepare.Request.Source, prepare.Request.Destination = q.Destination, q.Source
	transferTestPost(t, s, path+"prepare", "other", prepare, 403)
	for _, action := range []string{"snapshot", "withdraw", "confirm"} {
		transferTestPost(t, s, path+action, "secret-peer", packet, 400)
	}
	packet.Request.Destination = "server-third"
	transferTestPost(t, s, path+"stage", "secret-peer", packet, 400)
	packet.Request = q
	packet.Request.Operation = "../op"
	transferTestPost(t, s, path+"stage", "secret-peer", packet, 400)
	require.Empty(t, remote.calls())
	board, local, peer := transferTestBoards(t, "", "")
	transferTestPost(t, board, "/api/transfers/withdraw", "operator", q, 404)
	transferTestPost(t, board, "/api/transfers/confirm", "operator", packet, 400)
	transferTestPost(t, board, "/api/transfers/confirm", "operator", packet.Request, 400)
	transferTestPost(t, board, "/api/servers/server-studio/transfers/stage", "operator", packet, 405)
	for _, source := range []string{"server-third", "server-studio", "folder", ""} {
		q.Source = source
		transferTestPost(t, board, "/api/transfers/confirm", "operator", q, 400)
	}
	require.Empty(t, local.calls())
	require.Empty(t, peer.calls())
}

func TestTicketTransferOldPeer(t *testing.T) {
	owner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(peerBoardHeader, "studio")
		http.NotFound(w, r)
	}))
	defer owner.Close()
	local := &transferTestService{}
	s := peerBoard(t, owner.URL, local)
	q := transferTestRequest()
	caps := TransferRequest{Source: q.Source, Destination: q.Destination}
	r := transferTestPost(t, s, "/api/transfers/capabilities", "operator", caps, 409)
	require.False(t, r.Enabled)
	require.Contains(t, r.Error, "Upgrade")
	caps.ID = q.ID
	transferTestPost(t, s, "/api/transfers/preview", "operator", caps, 409)
	transferTestPost(t, s, "/api/transfers/confirm", "operator", q, 409)
	require.Empty(t, local.calls())
}
