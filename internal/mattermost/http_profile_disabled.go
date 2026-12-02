//go:build !tmsprofile

package mattermost

import "net/http"

// Normal builds inline these no-ops; no clocks, wrappers or timing headers.
func profileHTTPWriter(w http.ResponseWriter, _ string) http.ResponseWriter { return w }
func profileHTTPStage(http.ResponseWriter, string)                          {}
func writeProfileJSON(http.ResponseWriter, int, any) bool                   { return false }
