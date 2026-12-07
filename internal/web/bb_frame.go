package web

import (
	"net/http"
	"net/netip"
)

const bbFramePath = "/embed/bb"

type bbFrameOrigin string

func (origin bbFrameOrigin) allows(r *http.Request) bool {
	if origin == "" || r.Method != http.MethodGet || r.URL.EscapedPath() != bbFramePath {
		return false
	}
	host, _ := splitAuthority(r.Host)
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	return err == nil && peer.Addr().Unmap().IsLoopback() && LoopbackHost(host)
}

func (s *Server) serveBBFrame(w http.ResponseWriter, r *http.Request) {
	if !s.bbOrigin.allows(r) {
		http.NotFound(w, r)
		return
	}
	s.serveNamedAsset(w, r, "index.html", s.bbOrigin)
}
