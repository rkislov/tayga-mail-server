package httpapi

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/mail"

	"github.com/tayga/tms/internal/smime"
)

func smimeSecureTransport(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	return err == nil && net.ParseIP(host).IsLoopback()
}

func parseMailForViewer(raw []byte) parsedMsg {
	secured := smime.Open(raw)
	if secured.Info == (smime.Info{}) {
		return parseMIMEMessage(raw)
	}
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return parseMIMEMessage(raw)
	}
	parsed := readMailHeaders(msg.Header)
	parsed.SMIME = &secured.Info
	if secured.Entity != nil {
		mime := parseMIMEMessage(secured.Entity)
		parsed.Text, parsed.HTML, parsed.Attachments = mime.Text, mime.HTML, mime.Attachments
	}
	return parsed
}

func (s *Server) mailDecryptSMIME(w http.ResponseWriter, r *http.Request, au *authUser, messageID string) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !smimeSecureTransport(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "S/MIME requires HTTPS"})
		return
	}
	msg, _, code := s.messageOwned(r, au, messageID)
	if code != 0 {
		writeJSON(w, code, map[string]string{"error": http.StatusText(code)})
		return
	}
	var credentials smime.Credentials
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&credentials); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid S/MIME credentials"})
		return
	}
	raw, err := s.ms.Read(msg.FilePath)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "read failed"})
		return
	}
	secured, err := smime.Decrypt(raw, &credentials)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	parsed := parseMIMEMessage(secured.Entity)
	files := make(map[string][]byte, len(parsed.Attachments))
	for _, attachment := range parsed.Attachments {
		files[attachment.ID] = attachment.Data
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"smime": secured.Info, "html": parsed.HTML, "text": parsed.Text,
		"attachments": parsed.Attachments, "attachment_data": files,
	})
}
