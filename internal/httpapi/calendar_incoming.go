// SPDX-License-Identifier: Apache-2.0
package httpapi

import (
	"io"
	"net/http"

	"github.com/tayga/tms/internal/calutil"
)

// Each request reads a bounded page on the authenticated mailbox's node.
// The continuation is a message ID, never a filesystem path from the client.
func (s *Server) importCalendarMail(w http.ResponseWriter, r *http.Request, au *authUser) {
	if s.ms == nil {
		writeJSON(w, 503, map[string]string{"error": "mail storage unavailable"})
		return
	}
	const pageSize = 50
	after := r.URL.Query().Get("after")
	if len(after) > 128 {
		writeJSON(w, 400, map[string]string{"error": "invalid cursor"})
		return
	}
	ctx := r.Context()
	page, err := s.store.CalendarMailPage(ctx, au.ID, after, pageSize+1)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "cannot list messages"})
		return
	}
	checked, changed, failed := 0, 0, 0
	var bytesRead int64
	next := ""
	for i, m := range page {
		if i == pageSize || bytesRead >= calutil.MaxInvitationMail {
			next = page[i-1].ID
			break
		}
		if ctx.Err() != nil {
			return
		}
		if m.FilePath == "" {
			continue
		}
		checked++
		file, err := s.ms.Open(m.FilePath)
		if err != nil {
			failed++
			continue
		}
		data, e := io.ReadAll(io.LimitReader(file, calutil.MaxInvitationMail+1))
		file.Close()
		bytesRead += int64(len(data))
		if e != nil || len(data) > calutil.MaxInvitationMail {
			failed++
			continue
		}
		ok, e := s.store.ImportCalendarMail(ctx, au.ID, data)
		if e != nil {
			failed++
		} else if ok {
			changed++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"checked": checked, "changed": changed, "failed": failed, "next": next})
}
