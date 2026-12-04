package web

import (
	"errors"
	"net/http"

	"github.com/worksonmyai/kontora/internal/plugin/registry"
)

func (s *Server) handleListPlugins(w http.ResponseWriter, _ *http.Request) {
	svc, ok := s.svc.(PluginService)
	if !ok {
		writeJSONError(w, http.StatusServiceUnavailable, "plugin service unavailable")
		return
	}
	plugins := svc.ListPlugins()
	if plugins == nil {
		plugins = []registry.Status{}
	}
	writeJSON(w, http.StatusOK, plugins)
}

func (s *Server) handleReloadPlugin(w http.ResponseWriter, r *http.Request) {
	svc, ok := s.svc.(PluginService)
	if !ok {
		writeJSONError(w, http.StatusServiceUnavailable, "plugin service unavailable")
		return
	}
	switch err := svc.ReloadPlugin(r.Context(), r.PathValue("name")); {
	case errors.Is(err, ErrPluginNotFound):
		writeJSONError(w, http.StatusNotFound, err.Error())
	case err != nil:
		writeJSONError(w, http.StatusConflict, err.Error())
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
