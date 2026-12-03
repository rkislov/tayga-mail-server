package httpapi

import (
	"github.com/tayga/tms/internal/mattermost"
	"net/http"
)

// MattermostServiceHandler retains the standard web app, integrations and
// administration when the workspace process has chat disabled.
func (s *Server) MattermostServiceHandler() http.Handler {
	api := s.mattermostHandler()
	mux := http.NewServeMux()
	mux.Handle("/api/v4/", api)
	mux.Handle("/mattermost/", mattermost.WebApp(s.cfgLive().Mattermost.WebAppDir, api))
	mux.HandleFunc("/mattermost", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/mattermost/", http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("/plugins/", api.ServePluginHTTP)
	mux.HandleFunc("/mm/", api.ServeScopedPluginHTTP)
	mux.HandleFunc("/hooks/", api.ServeIncomingHook)
	mux.HandleFunc("/api/v1/admin/mattermost/federation", s.handleMattermostFederation)
	mux.HandleFunc("/api/v1/admin/mattermost/federation/", s.handleMattermostFederation)
	mux.HandleFunc("/api/v1/admin/mattermost", s.handleMattermostSettings)
	mux.HandleFunc("/api/v1/admin/mattermost/", s.handleMattermostSettings)
	return mux
}
