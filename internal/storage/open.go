package storage

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/maintenance"
	"github.com/tayga/tms/internal/storage/migrations"

	_ "github.com/lib/pq"
)

// Open creates a Driver for the configured backend and runs migrations.
func Open(ctx context.Context, cfg config.StorageConfig) (Driver, error) {
	return openDatabase(ctx, cfg, true, false)
}
func OpenOffline(ctx context.Context, cfg config.StorageConfig) (Driver, error) {
	return openDatabase(ctx, cfg, true, true)
}
func OpenExisting(ctx context.Context, cfg config.StorageConfig) (Driver, error) {
	return openDatabase(ctx, cfg, false, false)
}
func openDatabase(ctx context.Context, cfg config.StorageConfig, apply, offline bool) (Driver, error) {
	var (
		db       *sql.DB
		dialect  Dialect
		err      error
		lifeLock io.Closer
	)
	success := false
	defer func() {
		if !success && lifeLock != nil {
			lifeLock.Close()
		}
	}()

	switch cfg.Driver {
	case "sqlite":
		lifeLock, err = maintenance.SQLite(cfg.SQLite.Path, offline)
		if err != nil {
			return nil, err
		}
		db, err = sql.Open(sqliteDriverName, cfg.SQLite.Path)
		if err != nil {
			return nil, fmt.Errorf("open sqlite: %w", err)
		}
		db.SetMaxOpenConns(1)
		// Readers (including online backups) must not block writer commits.
		for _, pragma := range []string{"PRAGMA journal_mode = WAL"} {
			if _, err := db.ExecContext(ctx, pragma); err != nil {
				_ = db.Close()
				return nil, fmt.Errorf("configure sqlite: %w", err)
			}
		}
		dialect = DialectSQLite
	case "postgres":
		db, err = sql.Open("postgres", cfg.Postgres.DSN)
		if err != nil {
			return nil, fmt.Errorf("open postgres: %w", err)
		}
		db.SetMaxOpenConns(25)
		// Broadcast authorization and REST arrive in short concurrent waves.
		// Retain the bounded pool between waves instead of repeatedly closing
		// PostgreSQL sessions and discarding their prepared statements.
		db.SetMaxIdleConns(25)
		db.SetConnMaxIdleTime(5 * time.Minute)
		dialect = DialectPostgres
	default:
		return nil, fmt.Errorf("unknown storage driver %q", cfg.Driver)
	}

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}

	if dialect == DialectPostgres {
		lifeLock, err = maintenance.Postgres(ctx, db, offline)
		if err != nil {
			db.Close()
			return nil, err
		}
	}
	if err := migrationPlan(ctx, db, dialect, apply); err != nil {
		_ = db.Close()
		return nil, err
	}
	store := NewSQLStore(db, dialect)
	store.lifeLock = lifeLock
	success = true
	return store, nil
}

func migrate(ctx context.Context, db *sql.DB, dialect Dialect) error {
	return migrationPlan(ctx, db, dialect, true)
}

// CheckSchema verifies the registered application migrations without changing
// the database. It is also used by metadata-only cluster frontends.
func CheckSchema(ctx context.Context, db *sql.DB, dialect Dialect) error {
	return migrationPlan(ctx, db, dialect, false)
}

// Gaps in the version list are intentional. Historical chat tables can remain
// in upgraded installations but are not created or required by the server.
func migrationPlan(ctx context.Context, db *sql.DB, dialect Dialect, apply bool) error {
	var files []string
	switch dialect {
	case DialectSQLite:
		files = []string{
			"001_init.sqlite.sql",
			"002_mfa_oauth.sqlite.sql",
			"003_dav.sqlite.sql",
			"004_flowsync.sqlite.sql",
			"005_webauthn.sqlite.sql",
			"006_outbound.sqlite.sql",
			"007_sticky.sqlite.sql",
			"008_user_roles.sqlite.sql",
			"009_dmarc_reports.sqlite.sql",
			"010_greylist.sqlite.sql",
			"011_settings.sqlite.sql",
			"012_admin_roles.sqlite.sql",
			"013_file_shares.sqlite.sql",
			"014_acl_delegates.sqlite.sql",
			"015_service_classes.sqlite.sql",
			"018_mail_archive_search.sqlite.sql",
			"019_migration.sqlite.sql",
			"020_mail_log.sqlite.sql",
			"021_calendar_invites.sqlite.sql",
			"022_calendar_resources.sqlite.sql",
			"023_calendar_attachments.sqlite.sql",
			"024_notes.sqlite.sql",
			"025_note_acl.sqlite.sql",
			"026_calendar_properties.sqlite.sql",
			"027_file_share_permissions.sqlite.sql",
			"028_file_acl.sqlite.sql",
			"029_device_control.sqlite.sql",
			"030_flowsync_state.sqlite.sql",
			"031_metric_history.sqlite.sql",
			"032_ews_mail_metadata.sqlite.sql",
			"033_tasks.sqlite.sql",
			"037_task_properties.sqlite.sql",
			"038_webpush.sqlite.sql",
			"040_mail_collection.sqlite.sql",
			"042_inbox_rules.sqlite.sql",
			"044_spam_learning.sqlite.sql",
			"046_task_progress.sqlite.sql",
			"047_task_completion_time.sqlite.sql",
			"048_task_assignment.sqlite.sql",
			"049_calendar_invite_identity.sqlite.sql",
			"050_calendar_delivery.sqlite.sql",
			"051_travel.sqlite.sql",
			"052_directory_groups.sqlite.sql",
			"053_directory_source.sqlite.sql",
			"054_aliases.sqlite.sql",
			"055_note_versions.sqlite.sql",
			"062_calendar_occurrence_proposals.sqlite.sql",
			"063_calendar_sent_copy.sqlite.sql",
			"064_caldav_scheduling.sqlite.sql",
			"065_message_metadata_quarantine.sqlite.sql",
			"066_conversation_message_id.sqlite.sql",
			"067_chat.sqlite.sql",
			"068_chat_metadata.sqlite.sql",
			"069_chat_push.sqlite.sql",
			"070_chat_push_receipts.sqlite.sql",
			"071_chat_sessions.sqlite.sql",
			"072_chat_files.sqlite.sql",
			"073_chat_file_disk.sqlite.sql",
			"074_calendar_item_attachments.sqlite.sql",
			"075_calendar_embedded_items.sqlite.sql",
			"076_welcome_templates.sqlite.sql",
			"077_welcome_delivery.sqlite.sql",
			"078_file_spaces.sqlite.sql",
			"079_space_recovery.sqlite.sql",
			"080_secretary_delegation.sqlite.sql",
			"081_ews_delegates.sqlite.sql",
			"082_chat_federation.sqlite.sql",
			"083_chat_member_history.sqlite.sql",
			"084_sync_state_snapshots.sqlite.sql",
			"085_device_retirement.sqlite.sql",
			"086_message_header_bytes.sqlite.sql",
			"087_agent_jobs.sqlite.sql",
			"088_chat_collaboration.sqlite.sql",
			"089_spam_learning_lease.sqlite.sql",
			"090_imap_import_lease.sqlite.sql",
			"091_dav_import_receipts.sqlite.sql",
			"092_oidc_states.sqlite.sql",
			"093_notifications.sqlite.sql",
			"094_background_queues.sqlite.sql",
			"095_outbound_leases.sqlite.sql",
			"096_mail_reports.sqlite.sql",
			"097_runtime_observations.sqlite.sql",
			"098_chat_cluster_events.sqlite.sql",
			"099_mail_message_page.sqlite.sql",
			"100_calendar_ping.sqlite.sql",
			"101_sync_state_version.sqlite.sql",
			"102_chat_reply_count.sqlite.sql",
			"103_sip.sqlite.sql",
			"104_sip_trunk.sqlite.sql",
			"105_sip_named_trunk.sqlite.sql",
			"106_sip_routing.sqlite.sql",
			"107_sip_media.sqlite.sql",
			"108_sip_queue_agents.sqlite.sql",
			"109_sip_queue_pause.sqlite.sql",
			"110_sip_queue_stats.sqlite.sql",
			"111_sip_queue_wrapups.sqlite.sql",
			"112_sip_queue_callbacks.sqlite.sql",
			"113_sip_domain_routing.sqlite.sql",
			"114_sip_call_log.sqlite.sql",
			"115_calendar_video_meetings.sqlite.sql",
			"116_calendar_video_guests.sqlite.sql",
			"117_sip_call_preferences.sqlite.sql",
			"118_sip_conditional_forwarding.sqlite.sql",
			"119_sip_call_waiting.sqlite.sql",
			"120_client_certificate_auth.sqlite.sql",
			"121_mapi_sync.sqlite.sql",
			"122_mapi_cached.sqlite.sql",
			"123_mapi_replica_ids.sqlite.sql",
			"124_chat_conversation_state.sqlite.sql",
			"125_android_workspace.sqlite.sql",
			"126_mapi_folder_properties.sqlite.sql",
			"127_mapi_private_folders.sqlite.sql",
			"128_mapi_directory_certificates.sqlite.sql",
			"129_outlook_apps.sqlite.sql",
			"130_ews_streams.sqlite.sql",
			"131_mail_schedule.sqlite.sql",
			"132_vacation.sqlite.sql",
			"133_flowsync_diagnostics.sqlite.sql",
			"134_ews_folder_recovery.sqlite.sql",
			"135_flowsync_incidents.sqlite.sql",
			"136_reliability_alerts.sqlite.sql",
			"137_directory_access.sqlite.sql",
			"138_mapi_associated.sqlite.sql",
			"139_external_calendar_invites.sqlite.sql",
			"140_sip_retries.sqlite.sql",
			"141_sip_recording_chunks.sqlite.sql",
			"142_mapi_calendar_status.sqlite.sql",
			"143_mapi_mailbox_status.sqlite.sql",
			"144_mapi_pim_status.sqlite.sql",
			"145_mapi_addressbook_status.sqlite.sql",
		}
	case DialectPostgres:
		files = []string{
			"001_init.postgres.sql",
			"002_mfa_oauth.postgres.sql",
			"003_dav.postgres.sql",
			"004_flowsync.postgres.sql",
			"005_webauthn.postgres.sql",
			"006_outbound.postgres.sql",
			"007_sticky.postgres.sql",
			"008_user_roles.postgres.sql",
			"009_dmarc_reports.postgres.sql",
			"010_greylist.postgres.sql",
			"011_settings.postgres.sql",
			"012_admin_roles.postgres.sql",
			"013_file_shares.postgres.sql",
			"014_acl_delegates.postgres.sql",
			"015_service_classes.postgres.sql",
			"018_mail_archive_search.postgres.sql",
			"019_migration.postgres.sql",
			"020_mail_log.postgres.sql",
			"021_calendar_invites.postgres.sql",
			"022_calendar_resources.postgres.sql",
			"023_calendar_attachments.postgres.sql",
			"024_notes.postgres.sql",
			"025_note_acl.postgres.sql",
			"026_calendar_properties.postgres.sql",
			"027_file_share_permissions.postgres.sql",
			"028_file_acl.postgres.sql",
			"029_device_control.postgres.sql",
			"030_flowsync_state.postgres.sql",
			"031_metric_history.postgres.sql",
			"032_ews_mail_metadata.postgres.sql",
			"033_tasks.postgres.sql",
			"037_task_properties.postgres.sql",
			"038_webpush.postgres.sql",
			"040_mail_collection.postgres.sql",
			"042_inbox_rules.postgres.sql",
			"044_spam_learning.postgres.sql",
			"046_task_progress.postgres.sql",
			"047_task_completion_time.postgres.sql",
			"048_task_assignment.postgres.sql",
			"049_calendar_invite_identity.postgres.sql",
			"050_calendar_delivery.postgres.sql",
			"051_travel.postgres.sql",
			"052_directory_groups.postgres.sql",
			"053_directory_source.postgres.sql",
			"054_aliases.postgres.sql",
			"055_note_versions.postgres.sql",
			"062_calendar_occurrence_proposals.postgres.sql",
			"063_calendar_sent_copy.postgres.sql",
			"064_caldav_scheduling.postgres.sql",
			"065_message_metadata_quarantine.postgres.sql",
			"066_conversation_message_id.postgres.sql",
			"067_chat.postgres.sql",
			"068_chat_metadata.postgres.sql",
			"069_chat_push.postgres.sql",
			"070_chat_push_receipts.postgres.sql",
			"071_chat_sessions.postgres.sql",
			"072_chat_files.postgres.sql",
			"073_chat_file_disk.postgres.sql",
			"074_calendar_item_attachments.postgres.sql",
			"075_calendar_embedded_items.postgres.sql",
			"076_welcome_templates.postgres.sql",
			"077_welcome_delivery.postgres.sql",
			"078_file_spaces.postgres.sql",
			"079_space_recovery.postgres.sql",
			"080_secretary_delegation.postgres.sql",
			"081_ews_delegates.postgres.sql",
			"082_chat_federation.postgres.sql",
			"083_chat_member_history.postgres.sql",
			"084_sync_state_snapshots.postgres.sql",
			"085_device_retirement.postgres.sql",
			"086_message_header_bytes.postgres.sql",
			"087_agent_jobs.postgres.sql",
			"088_chat_collaboration.postgres.sql",
			"089_spam_learning_lease.postgres.sql",
			"090_imap_import_lease.postgres.sql",
			"091_dav_import_receipts.postgres.sql",
			"092_oidc_states.postgres.sql",
			"093_notifications.postgres.sql",
			"094_background_queues.postgres.sql",
			"095_outbound_leases.postgres.sql",
			"096_mail_reports.postgres.sql",
			"097_runtime_observations.postgres.sql",
			"098_chat_cluster_events.postgres.sql",
			"099_mail_message_page.postgres.sql",
			"100_calendar_ping.postgres.sql",
			"101_sync_state_version.postgres.sql",
			"102_chat_reply_count.postgres.sql",
			"103_sip.postgres.sql",
			"104_sip_trunk.postgres.sql",
			"105_sip_named_trunk.postgres.sql",
			"106_sip_routing.postgres.sql",
			"107_sip_media.postgres.sql",
			"108_sip_queue_agents.postgres.sql",
			"109_sip_queue_pause.postgres.sql",
			"110_sip_queue_stats.postgres.sql",
			"111_sip_queue_wrapups.postgres.sql",
			"112_sip_queue_callbacks.postgres.sql",
			"113_sip_domain_routing.postgres.sql",
			"114_sip_call_log.postgres.sql",
			"115_calendar_video_meetings.postgres.sql",
			"116_calendar_video_guests.postgres.sql",
			"117_sip_call_preferences.postgres.sql",
			"118_sip_conditional_forwarding.postgres.sql",
			"119_sip_call_waiting.postgres.sql",
			"120_client_certificate_auth.postgres.sql",
			"121_mapi_sync.postgres.sql",
			"122_mapi_cached.postgres.sql",
			"123_mapi_replica_ids.postgres.sql",
			"124_chat_conversation_state.postgres.sql",
			"125_android_workspace.postgres.sql",
			"126_mapi_folder_properties.postgres.sql",
			"127_mapi_private_folders.postgres.sql",
			"128_mapi_directory_certificates.postgres.sql",
			"129_outlook_apps.postgres.sql",
			"130_ews_streams.postgres.sql",
			"131_mail_schedule.postgres.sql",
			"132_vacation.postgres.sql",
			"133_flowsync_diagnostics.postgres.sql",
			"134_ews_folder_recovery.postgres.sql",
			"135_flowsync_incidents.postgres.sql",
			"136_reliability_alerts.postgres.sql",
			"137_directory_access.postgres.sql",
			"138_mapi_associated.postgres.sql",
			"139_external_calendar_invites.postgres.sql",
			"140_sip_retries.postgres.sql",
			"141_sip_recording_chunks.postgres.sql",
			"142_mapi_calendar_status.postgres.sql",
			"143_mapi_mailbox_status.postgres.sql",
			"144_mapi_pim_status.postgres.sql",
			"145_mapi_addressbook_status.postgres.sql",
		}
	default:
		return fmt.Errorf("unsupported dialect")
	}
	for _, filename := range files {
		if !apply {
			version := strings.TrimSuffix(filename, ".sql")
			applied, err := isApplied(ctx, db, dialect, version)
			if err != nil {
				return err
			}
			if !applied {
				return fmt.Errorf("database schema requires explicit provisioning: missing migration %s", version)
			}
			continue
		}
		if err := applyMigration(ctx, db, dialect, filename); err != nil {
			return err
		}
	}
	return nil
}

func applyMigration(ctx context.Context, db *sql.DB, dialect Dialect, filename string) error {
	version := strings.TrimSuffix(path.Base(filename), ".sql")

	applied, err := isApplied(ctx, db, dialect, version)
	if err != nil {
		return err
	}
	if applied {
		return nil
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if err := runMigration(ctx, tx, dialect, filename); err != nil {
		return err
	}
	return tx.Commit()
}

func runMigration(ctx context.Context, tx *sql.Tx, dialect Dialect, filename string) error {
	raw, err := migrations.FS.ReadFile(filename)
	if err != nil {
		return fmt.Errorf("read migration %s: %w", filename, err)
	}
	version := strings.TrimSuffix(path.Base(filename), ".sql")
	if err := execScript(ctx, tx, extractGooseUp(string(raw))); err != nil {
		return fmt.Errorf("apply migration %s: %w", version, err)
	}

	var insert string
	if dialect == DialectSQLite {
		insert = `INSERT OR IGNORE INTO schema_migrations(version) VALUES (?)`
	} else {
		insert = `INSERT INTO schema_migrations(version) VALUES ($1) ON CONFLICT DO NOTHING`
	}
	if _, err := tx.ExecContext(ctx, insert, version); err != nil {
		return fmt.Errorf("record migration %s: %w", version, err)
	}
	return nil
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func execScript(ctx context.Context, db execer, script string) error {
	for _, stmt := range splitSQL(script) {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("statement %q: %w", truncate(stmt, 80), err)
		}
	}
	return nil
}

func splitSQL(script string) []string {
	out := []string{}
	var chunk strings.Builder
	block := false
	flush := func() {
		if block {
			statement := strings.TrimSpace(chunk.String())
			if statement != "" {
				out = append(out, statement)
			}
		} else {
			out = append(out, splitSimpleSQL(chunk.String())...)
		}
		chunk.Reset()
	}
	for _, line := range strings.Split(script, "\n") {
		switch strings.TrimSpace(line) {
		case "-- +goose StatementBegin":
			flush()
			block = true
		case "-- +goose StatementEnd":
			flush()
			block = false
		default:
			chunk.WriteString(line)
			chunk.WriteByte('\n')
		}
	}
	flush()
	return out
}
func splitSimpleSQL(script string) []string {
	parts := strings.Split(script, ";")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		// skip pure comment blocks
		lines := strings.Split(p, "\n")
		var useful []string
		for _, line := range lines {
			trim := strings.TrimSpace(line)
			if trim == "" || strings.HasPrefix(trim, "--") {
				continue
			}
			useful = append(useful, line)
		}
		if len(useful) == 0 {
			continue
		}
		out = append(out, strings.Join(useful, "\n"))
	}
	return out
}

func truncate(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func isApplied(ctx context.Context, db *sql.DB, dialect Dialect, version string) (bool, error) {
	var q string
	if dialect == DialectSQLite {
		q = `SELECT 1 FROM schema_migrations WHERE version = ?`
	} else {
		q = `SELECT 1 FROM schema_migrations WHERE version = $1`
	}
	var one int
	err := db.QueryRowContext(ctx, q, version).Scan(&one)
	if err == nil {
		return true, nil
	}
	if err == sql.ErrNoRows {
		return false, nil
	}
	msg := err.Error()
	if strings.Contains(msg, "no such table") || strings.Contains(msg, "does not exist") {
		return false, nil
	}
	return false, err
}

func extractGooseUp(src string) string {
	const upMarker = "-- +goose Up"
	const downMarker = "-- +goose Down"
	start := strings.Index(src, upMarker)
	if start < 0 {
		return src
	}
	start += len(upMarker)
	end := strings.Index(src[start:], downMarker)
	if end < 0 {
		return strings.TrimSpace(src[start:])
	}
	return strings.TrimSpace(src[start : start+end])
}
