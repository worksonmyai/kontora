package daemon

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

const transferLaptop = "server-laptop"

type transferBoard struct {
	*testHarness
	daemon *Daemon
	source string
}

func startTransferBoards(t *testing.T, permission string, opts ...Option) (transferBoard, transferBoard, remoteActionAPI) {
	t.Helper()
	laptop, studio := remoteActionHarnesses(t)
	connectRemote(t, studio, laptop, "")
	laptop.cfg.RemoteAccess.Clients[0].TicketTransfer = permission
	for _, h := range []*testHarness{studio, laptop} {
		h.cfg.Agents["agent1"] = config.Agent{Binary: writeScript(t, "echo run-on-"+h.cfg.InstanceName+"\n")}
	}
	md := strings.Replace(studio.taskMD("trip", "done", "one-stage"), "\n---\n", `
custom: keep-me
stage: step1
history:
  - {stage: step1, summary: original run, raw_log_id: original}
---
`, 1)
	studio.writeTicket("trip.md", md+"\n## Notes\n\n**2026-08-26T09:26:55Z · operator · q88f**\n\nKeep this note.\n")
	require.NoError(t, ticket.SetNoteReaction(studio.tasksDir, "trip", "q88f", "👍", "operator", true))
	old := session.RawLogPath(studio.logsDir, "trip", "original", "step1")
	require.NoError(t, os.MkdirAll(filepath.Dir(old), 0o700))
	require.NoError(t, os.WriteFile(old, []byte("old studio output\n"), 0o600))

	peer := laptop.newDaemon(laptop.cfg, opts...)
	runDaemon(t, peer)
	studio.cfg.RemoteServers[0].URL = "http://" + *peer.webAddr.Load()
	board := studio.newDaemon(studio.cfg, opts...)
	runDaemon(t, board)
	require.Eventually(t, func() bool {
		_, live := board.RemoteCards(transferLaptop)
		return live
	}, 5*time.Second, 20*time.Millisecond)
	api := remoteActionAPI{base: "http://" + *board.webAddr.Load() + "/api/", token: studio.cfg.Web.Token.Literal}
	return transferBoard{studio, board, "primary"}, transferBoard{laptop, peer, transferLaptop}, api
}

func transferPOST(t *testing.T, api remoteActionAPI, action string, req web.TransferRequest, status int) web.TransferReply {
	t.Helper()
	var reply web.TransferReply
	api.request(t, "POST", "transfers/"+action, req, status, &reply)
	if status != http.StatusOK {
		require.NotEmpty(t, reply.Error)
		require.Nil(t, reply.Ticket)
	}
	return reply
}

func reviewTransfer(t *testing.T, api remoteActionAPI, from, to transferBoard, op int) web.TransferRequest {
	t.Helper()
	req := web.TransferRequest{Source: from.source, Destination: to.source, ID: "trip",
		Settings: ticket.TransferSettings{Path: &to.repoDir, Branch: new("")}}
	preview := transferPOST(t, api, "preview", req, http.StatusOK)
	require.NotEmpty(t, preview.Revision)
	require.NotEmpty(t, preview.Review)
	require.NotNil(t, preview.Ticket)
	require.Equal(t, req.ID, preview.Ticket.ID)
	require.Equal(t, "open", preview.Ticket.Status)
	require.Empty(t, preview.Ticket.Stage)
	require.NotNil(t, preview.Ticket.RunPreview)
	require.Empty(t, preview.Ticket.RunPreview.Error)
	require.Equal(t, to.repoDir, preview.Ticket.RunPreview.Repo)
	if to.source == transferLaptop {
		require.Equal(t, to.source, preview.Ticket.Source)
	} else {
		require.Empty(t, preview.Ticket.Source)
	}
	require.FileExists(t, from.taskPath("trip.md"))
	require.NoFileExists(t, to.taskPath("trip.md"))
	req.Revision, req.Review = preview.Revision, preview.Review
	req.Operation = fmt.Sprintf("ba000000-0000-4000-8000-%012d", op)
	return req
}

func TestPeerTransferRoundTrip(t *testing.T) {
	started := make(chan RunnerParams, 2)
	finish := make(chan struct{}, 2)
	runner := func(ctx context.Context, p RunnerParams) (process.Result, error) {
		started <- p
		select {
		case <-finish:
			return DirectRunner(ctx, p)
		case <-ctx.Done():
			return process.Result{}, ctx.Err()
		}
	}
	studio, laptop, api := startTransferBoards(t, "", WithRunner(runner))
	reactions := mustRead(t, studio.taskPath("trip.notes.json"))
	from, to := studio, laptop
	for leg := 1; leg <= 3; leg++ {
		direction := web.TransferRequest{Source: from.source, Destination: to.source}
		require.True(t, transferPOST(t, api, "capabilities", direction, http.StatusOK).Enabled)
		before := from.readTask("trip.md")
		require.Len(t, before.History, leg)
		req := reviewTransfer(t, api, from, to, leg)
		moved := transferPOST(t, api, "confirm", req, http.StatusOK)
		require.Equal(t, "completed", moved.State, moved.Error)
		require.NotNil(t, moved.Ticket)
		require.Equal(t, req.ID, moved.Ticket.ID)
		require.Equal(t, "open", moved.Ticket.Status)
		require.Equal(t, to.repoDir, moved.Ticket.Path)
		isTrip := func(card web.TicketInfo) bool { return card.ID == req.ID }
		require.Eventually(t, func() bool {
			remote, live := studio.daemon.RemoteCards(transferLaptop)
			return live && slices.ContainsFunc(remote, isTrip) == (to == laptop) &&
				slices.ContainsFunc(studio.daemon.PrimaryCards(), isTrip) == (to == studio)
		}, 5*time.Second, 20*time.Millisecond, "only the destination should show the ticket")
		direction.ID, direction.Operation = req.ID, req.Operation
		require.Equal(t, "completed", transferPOST(t, api, "status", direction, http.StatusOK).State)
		require.NoFileExists(t, from.taskPath("trip.md"))
		require.NoFileExists(t, from.taskPath("trip.notes.json"))
		require.Equal(t, reactions, mustRead(t, to.taskPath("trip.notes.json")))
		require.Contains(t, string(mustRead(t, to.taskPath("trip.md"))), "custom: keep-me")
		arrived := to.readTask("trip.md")
		require.Equal(t, before.Body, arrived.Body)
		require.Equal(t, before.History, arrived.History)
		require.Equal(t, leg, arrived.ImportedHistoryCount)
		require.Equal(t, ticket.StatusOpen, arrived.Status)
		require.Empty(t, arrived.Stage)
		require.Empty(t, to.daemon.queuedIDs())
		require.Empty(t, started)
		for run := range leg {
			q := web.LogQuery{ID: req.ID, Stage: "step1", Run: &run}
			_, err := to.daemon.GetLogs(q)
			require.ErrorIs(t, err, web.ErrLogNotFound)
			for _, h := range []transferBoard{from, to} {
				require.NoFileExists(t, session.RawLogPath(h.logsDir, req.ID, arrived.History[run].RawLogID, "step1"))
			}
		}
		if leg == 3 {
			break
		}

		path := "tickets/trip/run"
		if to.source == transferLaptop {
			path = "servers/" + to.source + "/" + path
		}
		api.request(t, "POST", path, nil, http.StatusOK, nil)
		select {
		case p := <-started:
			require.Equal(t, req.ID, p.TicketID)
			require.Equal(t, mustEvalDir(t, to.tasksDir), p.Env[config.TicketsDirEnvVar])
		case <-time.After(5 * time.Second):
			t.Fatal("destination did not start the requested run")
		}
		reverse := web.TransferRequest{Source: to.source, Destination: from.source, ID: req.ID}
		transferPOST(t, api, "preview", reverse, http.StatusConflict)
		require.Equal(t, ticket.StatusInProgress, to.readTask("trip.md").Status)
		require.NoFileExists(t, from.taskPath("trip.md"))
		finish <- struct{}{}
		done := to.waitForStatus("trip.md", ticket.StatusDone, 10*time.Second)
		require.Eventually(t, func() bool { return to.daemon.RunningAgents() == 0 }, 5*time.Second, 20*time.Millisecond)
		require.Len(t, done.History, leg+1)
		require.Equal(t, arrived.History, done.History[:leg])
		require.Equal(t, leg, done.ImportedHistoryCount)
		require.NotEmpty(t, done.History[leg].RawLogID)
		log, err := to.daemon.GetLogs(web.LogQuery{ID: req.ID, Stage: "step1", Run: &leg})
		require.NoError(t, err)
		require.Equal(t, "run-on-"+to.cfg.InstanceName+"\n", log)
		from, to = to, from
	}
}

func TestPeerTransferRequiresFreshReview(t *testing.T) {
	studio, laptop, api := startTransferBoards(t, "move")
	for i, tc := range []struct {
		name   string
		change func(*web.TransferRequest)
	}{
		{"source note", func(*web.TransferRequest) {
			require.NoError(t, studio.daemon.AddNote("trip", web.AddNoteRequest{Author: "operator", Text: "New instructions"}))
		}},
		{"reaction only", func(*web.TransferRequest) {
			require.NoError(t, ticket.SetNoteReaction(studio.tasksDir, "trip", "q88f", "👍", "reviewer", true))
		}},
		{"unreviewed pipeline", func(req *web.TransferRequest) { req.Settings.Pipeline = new("two-stage") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := reviewTransfer(t, api, studio, laptop, i+1)
			tc.change(&req)
			md := mustRead(t, studio.taskPath("trip.md"))
			reactions := mustRead(t, studio.taskPath("trip.notes.json"))
			transferPOST(t, api, "confirm", req, http.StatusConflict)
			require.Equal(t, md, mustRead(t, studio.taskPath("trip.md")))
			require.Equal(t, reactions, mustRead(t, studio.taskPath("trip.notes.json")))
			require.NoFileExists(t, laptop.taskPath("trip.md"))
			require.NoFileExists(t, laptop.taskPath("trip.notes.json"))
		})
	}
	t.Run("destination acquired the ID after preview", func(t *testing.T) {
		req := reviewTransfer(t, api, studio, laptop, 4)
		local := laptop.taskMD("trip", "open", "two-stage")
		path := laptop.writeTicket("trip.md", local)
		transferPOST(t, api, "confirm", req, http.StatusConflict)
		require.Equal(t, local, string(mustRead(t, path)))
		require.FileExists(t, studio.taskPath("trip.md"))
		require.FileExists(t, studio.taskPath("trip.notes.json"))
	})
	t.Run("same ID on both boards", func(t *testing.T) {
		for _, pair := range [][2]transferBoard{{studio, laptop}, {laptop, studio}} {
			req := web.TransferRequest{Source: pair[0].source, Destination: pair[1].source, ID: "same"}
			transferPOST(t, api, "preview", req, http.StatusConflict)
			require.Equal(t, "studio same", studio.readTask("same.md").Title())
			require.Equal(t, "laptop same", laptop.readTask("same.md").Title())
		}
	})
}

func TestPeerTransferStatusOnlyPublishesAfterWithdrawal(t *testing.T) {
	studio, laptop, api := startTransferBoards(t, "move")
	req := reviewTransfer(t, api, studio, laptop, 1)
	status := web.TransferRequest{Source: req.Source, Destination: req.Destination, ID: req.ID, Operation: req.Operation}

	// Stop between daemon calls to simulate a coordinator that lost the reply.
	snapshot, err := studio.daemon.PeerTransfer(t.Context(), laptop.source, "snapshot", web.TransferPacket{Request: req})
	require.NoError(t, err)
	require.NotNil(t, snapshot.Packet)
	staged, err := laptop.daemon.PeerTransfer(t.Context(), "client-studio", "stage", *snapshot.Packet)
	require.NoError(t, err)
	require.Equal(t, "staged", staged.Reply.State)
	require.FileExists(t, studio.taskPath("trip.md"))
	require.NoFileExists(t, laptop.taskPath("trip.md"))

	withdrawn, err := studio.daemon.PeerTransfer(t.Context(), laptop.source, "withdraw", *snapshot.Packet)
	require.NoError(t, err)
	require.Equal(t, "withdrawn", withdrawn.Reply.State)
	require.NoFileExists(t, studio.taskPath("trip.md"))
	require.NoFileExists(t, laptop.taskPath("trip.md"))
	completed := transferPOST(t, api, "status", status, http.StatusOK)
	require.Equal(t, "completed", completed.State, completed.Error)
	require.Equal(t, ticket.StatusOpen, laptop.readTask("trip.md").Status)
	require.NoError(t, laptop.daemon.AddNote("trip", web.AddNoteRequest{Author: "operator", Text: "After recovery"}))
	updated := mustRead(t, laptop.taskPath("trip.md"))
	require.Equal(t, "completed", transferPOST(t, api, "confirm", req, http.StatusOK).State)
	require.Equal(t, updated, mustRead(t, laptop.taskPath("trip.md")))
}

func TestPeerTransferRecoveryRejectsLateWithdrawal(t *testing.T) {
	studio, laptop, api := startTransferBoards(t, "move")
	for i, pair := range [][2]transferBoard{{studio, laptop}, {laptop, studio}} {
		from, to := pair[0], pair[1]
		if i == 1 {
			req := reviewTransfer(t, api, studio, laptop, 10)
			require.Equal(t, "completed", transferPOST(t, api, "confirm", req, http.StatusOK).State)
		}
		client, peer := laptop.source, "client-studio"
		if i == 1 {
			client, peer = peer, client
		}
		req := reviewTransfer(t, api, from, to, i+1)
		snapshot, err := from.daemon.PeerTransfer(t.Context(), client, "snapshot", web.TransferPacket{Request: req})
		require.NoError(t, err)
		_, err = to.daemon.PeerTransfer(t.Context(), peer, "stage", *snapshot.Packet)
		require.NoError(t, err)
		query := web.TransferRequest{Source: req.Source, Destination: req.Destination, ID: req.ID, Operation: req.Operation}
		result := transferPOST(t, api, "status", query, http.StatusConflict)
		require.Contains(t, result.Error, "did not start")
		_, err = from.daemon.PeerTransfer(t.Context(), client, "withdraw", *snapshot.Packet)
		require.Error(t, err)
		require.FileExists(t, from.taskPath("trip.md"))
		require.NoFileExists(t, to.taskPath("trip.md"))
		reviewTransfer(t, api, from, to, i+20)
	}
}

func TestPeerTransferExplicitlyDisabled(t *testing.T) {
	studio, laptop, api := startTransferBoards(t, "off")
	req := web.TransferRequest{Source: studio.source, Destination: laptop.source}
	require.False(t, transferPOST(t, api, "capabilities", req, http.StatusConflict).Enabled)
	req.ID = "trip"
	transferPOST(t, api, "preview", req, http.StatusConflict)
	require.FileExists(t, studio.taskPath("trip.md"))
	require.NoFileExists(t, laptop.taskPath("trip.md"))
}
