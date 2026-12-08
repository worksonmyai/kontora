package web

import (
	"net/http"
	"net/netip"
)

const bbFramePath = "/embed/bb"

type bbFrameOrigin string

type bbFrame struct {
	origin bbFrameOrigin
	// tokenRequired allows the frame on any accepted host. Without a token
	// the API is open, so only a loopback client on a loopback host may load it.
	tokenRequired bool
}

func (f bbFrame) allows(r *http.Request) bool {
	if f.origin == "" || r.Method != http.MethodGet || r.URL.EscapedPath() != bbFramePath {
		return false
	}
	if f.tokenRequired {
		return true
	}
	host, _ := splitAuthority(r.Host)
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	return err == nil && peer.Addr().Unmap().IsLoopback() && LoopbackHost(host)
}

func (s *Server) serveBBFrame(w http.ResponseWriter, r *http.Request) {
	if !s.bbFrame.allows(r) {
		http.NotFound(w, r)
		return
	}
	if s.signIn(w, r, true) {
		return
	}
	s.serveNamedAsset(w, r, "index.html", s.bbFrame.origin)
}
