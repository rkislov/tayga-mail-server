// SPDX-License-Identifier: Apache-2.0
// Copyright 2024-2026 Кислов Роман Сергеевич.
package flowsync

import (
	"context"
	"github.com/tayga/tms/internal/storage"
	"io"
	"log/slog"
	"net/http"
	"time"
)

type traceKey struct{}
type requestTrace struct {
	diagnostics                                        *Diagnostics
	mapiRoles                                          map[int]string
	mapiFolders                                        map[int]uint64
	easCollections                                     []easSyncResult
	collection, collectionID                           string
	deviceRow, easCode                                 string
	EWSFolderErrors                                    []string
	EWSSubscriptionEvents                              []string
	EWSCursorRecovered, EWSFirstPageReused             bool
	EWSStreamRecovered, EWSStreamNewMail               bool
	EWSFolderRefresh                                   string
	MAPIWaitDisconnected                               bool
	EWSItemProjection                                  []string
	EWSItemDateFilter                                  string
	EWSPeopleInvalidPage                               string
	AppRequestFields                                   []string
	AppDiscoveryFlags                                  map[string]bool
	AppAPIVersion, AppSchemaVersion, AppDiscoveryError string
	AppManifestRequested                               *bool // nil until GetAppManifests arguments have been validated
	AppManifestCount                                   int
	AppChatOffered                                     bool
	EWSChatLinks                                       int
	EWSPersonalContacts, EWSContactWrites              int
	EWSRejectedContactFields                           []string
	User, Command, Result, Folders                     string
	MAPIEndpoint                                       string
	MAPIPropertyReads                                  []*mapiPropertyRead
	MAPIPropertyReadsTruncated                         bool
	MAPIPayloadStatus                                  string
	MAPIFolderOpens                                    []string
	MAPICopySources                                    []string
	MAPIEmptyListSettings                              *bool
	MAPISettingsDuplicates                             int
	MAPISettingsRetired                                int
	MAPIMessageCreates                                 []string
	MAPIDeleteConflicts, MAPICreateTargets             []string
	MAPIRecipientErrors                                []string
	MAPITransportRows                                  []string
	MAPIViewStreams                                    []string
	MAPIMessageOpenErrors                              []string
	mapiReadTags                                       int
	MAPIOperations                                     []string
	MAPIFolderProperties                               []string
	MAPICreateFolders                                  []string
	MAPIHierarchyImports                               []mapiHierarchyImportTrace
	MAPIMessageImports                                 []string
	MAPITableCategories                                []int
	ItemCount                                          int
	RecoveredMIMEItems                                 int
	DeleteMode                                         string
	RequestBytes, RequestLimit                         int64
}
type loggedResponse struct {
	http.ResponseWriter
	status, bytes int
	capture       *traceBuffer
	writeFailed   bool
}

func (w *loggedResponse) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
		// Protocol responses without an explicit media type must not be sniffed as HTML.
		if w.Header().Get("Content-Type") == "" {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.ResponseWriter.WriteHeader(status)
	}
}
func (w *loggedResponse) Write(p []byte) (int, error) {
	// Keep the body write explicitly typed, including callers using implicit headers.
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	}
	if w.status == 0 {
		w.WriteHeader(200)
	}
	n, err := w.ResponseWriter.Write(p)
	if err != nil {
		w.writeFailed = true
	}
	w.bytes += n
	if w.capture != nil {
		w.capture.Write(p[:n])
	}
	return n, err
}
func (w *loggedResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func traceRequest(r *http.Request) *requestTrace {
	return traceRequestFromContext(r.Context())
}

func traceRequestFromContext(ctx context.Context) *requestTrace {
	trace, _ := ctx.Value(traceKey{}).(*requestTrace)
	return trace
}
func boundedLog(s string) string {
	if len(s) > 256 {
		return s[:256]
	}
	return s
}

// Log metadata only: never record credentials, query strings, or message bodies.
func logRequests(log *slog.Logger, protocol string, next http.Handler, debug ...bool) http.Handler {
	return (*Diagnostics)(nil).logRequests(log, protocol, next, debug...)
}
func (d *Diagnostics) logRequests(log *slog.Logger, protocol string, next http.Handler, debug ...bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		requestID := storage.NewID()
		var requestData, responseData traceBuffer
		debugEnabled := len(debug) > 0 && debug[0]
		if debugEnabled && r.Body != nil {
			r.Body = &traceBody{Reader: io.TeeReader(r.Body, &requestData), Closer: r.Body}
		}
		t := &requestTrace{diagnostics: d, Command: boundedLog(r.URL.Query().Get("Cmd"))}
		rw := &loggedResponse{ResponseWriter: w}
		if debugEnabled {
			rw.capture = &responseData
		}
		w.Header().Set("X-FlowSync-Request-ID", requestID)
		defer func() {
			status := rw.status
			if status == 0 {
				status = 200
			}
			level := slog.LevelInfo
			if rw.writeFailed {
				t.Result = "response_write_failed"
			}
			if status >= 400 || t.Result != "" {
				level = slog.LevelWarn
			}
			if d != nil && t.User != "" {
				d.record(t, protocol, requestID, r.UserAgent(), status, start)
			}
			fields := []any{"request_id", requestID, "protocol", protocol, "method", r.Method, "command", t.Command, "user_id", t.User, "device_id", boundedLog(r.URL.Query().Get("DeviceId")), "client", boundedLog(r.UserAgent()), "peer", r.RemoteAddr, "version", boundedLog(r.Header.Get("MS-ASProtocolVersion")), "status", status, "result", t.Result, "folders", t.Folders, "item_count", t.ItemCount, "delete_mode", t.DeleteMode, "request_content_length", r.ContentLength, "request_bytes", t.RequestBytes, "request_limit_bytes", t.RequestLimit, "response_bytes", rw.bytes, "duration_ms", time.Since(start).Milliseconds()}
			if len(t.EWSFolderErrors) > 0 {
				fields = append(fields, "ews_folder_errors", t.EWSFolderErrors)
			}
			if len(t.EWSSubscriptionEvents) > 0 {
				fields = append(fields, "ews_subscription_events", t.EWSSubscriptionEvents)
			}
			if t.EWSFirstPageReused {
				fields = append(fields, "ews_first_page_reused", true)
			}
			if t.EWSFolderRefresh != "" {
				fields = append(fields, "ews_folder_refresh", t.EWSFolderRefresh)
			}
			if t.MAPIWaitDisconnected {
				fields = append(fields, "mapi_wait_disconnected", true)
			}
			if t.EWSCursorRecovered {
				fields = append(fields, "ews_cursor_recovered", true)
			}
			if t.EWSStreamRecovered {
				fields = append(fields, "ews_stream_recovered", true)
			}
			if t.EWSStreamNewMail {
				fields = append(fields, "ews_stream_new_mail", true)
			}
			if len(t.EWSItemProjection) > 0 {
				fields = append(fields, "ews_item_projection", t.EWSItemProjection)
			}
			if t.EWSItemDateFilter != "" {
				fields = append(fields, "ews_item_date_filter", t.EWSItemDateFilter)
			}
			if t.EWSPeopleInvalidPage != "" {
				fields = append(fields, "ews_people_invalid_page", t.EWSPeopleInvalidPage)
			}
			if len(t.AppRequestFields) > 0 || t.AppDiscoveryError != "" {
				fields = append(fields, "app_request_fields", t.AppRequestFields, "app_api_version", t.AppAPIVersion, "app_schema_version", t.AppSchemaVersion, "app_discovery_error", t.AppDiscoveryError)
			}
			if t.AppManifestRequested != nil {
				fields = append(fields, "app_manifest_requested", *t.AppManifestRequested)
				if len(t.AppDiscoveryFlags) != 0 {
					fields = append(fields, "app_discovery_flags", t.AppDiscoveryFlags)
				}
				if t.Result == "" && status == http.StatusOK {
					fields = append(fields, "app_manifest_count", t.AppManifestCount, "app_chat_offered", t.AppChatOffered)
				}
			}
			if t.EWSPersonalContacts > 0 {
				fields = append(fields, "ews_personal_contacts", t.EWSPersonalContacts)
			}
			if t.EWSContactWrites > 0 {
				fields = append(fields, "ews_contact_writes", t.EWSContactWrites)
			}
			if len(t.EWSRejectedContactFields) > 0 {
				fields = append(fields, "ews_rejected_contact_fields", t.EWSRejectedContactFields)
			}
			if t.EWSChatLinks > 0 {
				fields = append(fields, "ews_chat_links", t.EWSChatLinks)
			}
			if t.RecoveredMIMEItems > 0 {
				fields = append(fields, "recovered_mime_items", t.RecoveredMIMEItems)
			}
			if t.MAPIEndpoint != "" {
				fields = append(fields, "mapi_endpoint", t.MAPIEndpoint)
			}
			if len(t.MAPIOperations) > 0 {
				fields = append(fields, "mapi_operations", t.MAPIOperations[:min(16, len(t.MAPIOperations))])
			}
			if len(t.MAPIPropertyReads) > 0 {
				fields = append(fields, "mapi_property_reads", t.MAPIPropertyReads)
			}
			if t.MAPIPropertyReadsTruncated {
				fields = append(fields, "mapi_property_reads_truncated", true)
			}
			if t.MAPIPayloadStatus != "" {
				fields = append(fields, "mapi_payload_status", t.MAPIPayloadStatus)
			}
			if len(t.MAPIFolderOpens) > 0 {
				fields = append(fields, "mapi_folder_opens", t.MAPIFolderOpens)
			}
			if t.MAPIEmptyListSettings != nil {
				fields = append(fields, "mapi_list_settings_empty", *t.MAPIEmptyListSettings)
			}
			if t.MAPISettingsDuplicates > 0 {
				fields = append(fields, "mapi_settings_duplicates", t.MAPISettingsDuplicates, "mapi_settings_retired", t.MAPISettingsRetired)
			}
			if len(t.MAPICopySources) > 0 {
				fields = append(fields, "mapi_copy_sources", t.MAPICopySources)
			}
			if len(t.MAPIMessageOpenErrors) > 0 {
				fields = append(fields, "mapi_message_open_errors", t.MAPIMessageOpenErrors)
			}
			if len(t.MAPIFolderProperties) > 0 {
				fields = append(fields, "mapi_folder_properties", t.MAPIFolderProperties)
			}
			if len(t.MAPICreateFolders) > 0 {
				fields = append(fields, "mapi_create_folders", t.MAPICreateFolders)
			}
			if len(t.MAPIHierarchyImports) > 0 {
				fields = append(fields, "mapi_hierarchy_imports", t.MAPIHierarchyImports)
			}
			if len(t.MAPIViewStreams) > 0 {
				fields = append(fields, "mapi_view_streams", t.MAPIViewStreams)
			}
			if len(t.MAPITransportRows) > 0 {
				fields = append(fields, "mapi_transport_rows", t.MAPITransportRows)
			}
			if len(t.MAPIRecipientErrors) > 0 {
				fields = append(fields, "mapi_recipient_errors", t.MAPIRecipientErrors)
			}
			if len(t.MAPIDeleteConflicts) > 0 {
				fields = append(fields, "mapi_delete_conflicts", t.MAPIDeleteConflicts)
			}
			if len(t.MAPICreateTargets) > 0 {
				fields = append(fields, "mapi_create_targets", t.MAPICreateTargets)
			}
			if len(t.MAPIMessageCreates) > 0 {
				fields = append(fields, "mapi_message_creates", t.MAPIMessageCreates)
			}
			if len(t.MAPIMessageImports) > 0 {
				fields = append(fields, "mapi_message_imports", t.MAPIMessageImports)
			}
			if len(t.MAPITableCategories) > 0 {
				fields = append(fields, "mapi_table_categories", t.MAPITableCategories)
			}
			log.Log(r.Context(), level, "flowsync request", fields...)
			if debugEnabled {
				log.Info("flowsync protocol trace", "request_id", requestID, "protocol", protocol, "command", t.Command, "http_version", r.Proto, "request_content_type", boundedLog(r.Header.Get("Content-Type")), "accept_multipart", boundedLog(r.Header.Get("MS-ASAcceptMultiPart")), "response_content_type", boundedLog(w.Header().Get("Content-Type")), "response_content_length", boundedLog(w.Header().Get("Content-Length")), "request_structure", protocolStructure(requestData.data), "response_structure", protocolStructure(responseData.data), "request_truncated", requestData.truncated, "response_truncated", responseData.truncated)
			}
		}()
		next.ServeHTTP(rw, r.WithContext(context.WithValue(r.Context(), traceKey{}, t)))
	})
}
