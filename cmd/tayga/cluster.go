package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/cluster"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/meetings"
	"github.com/tayga/tms/internal/storage"
)

// runClusterControl provisions and manages cluster metadata without starting
// frontend/backend serving roles.
func runClusterControl(args []string) error {
	if len(args) == 0 {
		return errors.New("expected init, status, coordinators, meeting-media, inspect, resolve, drain, resume, retire, recover, reassign or record-fence")
	}
	action := args[0]
	switch action {
	case "init", "status", "coordinators", "meeting-media", "inspect", "resolve", "drain", "resume", "retire", "recover", "reassign", "record-fence":
	default:
		return fmt.Errorf("unknown action %q", action)
	}
	fs := flag.NewFlagSet("cluster "+action, flag.ContinueOnError)
	cfgPath := fs.String("config", "configs/tayga.example.yaml", "TMS bootstrap YAML; PostgreSQL required")
	account := fs.String("account", "", "canonical account UUID")
	tenant := fs.String("tenant", "", "tenant identifier for meeting-media")
	room := fs.String("room", "", "room UUID or tms- identifier for meeting-media")
	node := fs.String("node", "", "backend node ID")
	incarnation := fs.String("incarnation", "", "exact backend boot UUID")
	evidence := fs.String("evidence", "", "operator fencing report/reference; records proof, does not power off a VM")
	confirmed := fs.Bool("confirmed-off", false, "old backend has already been fenced, including every background writer")
	helper := fs.String("fence-helper", "", "absolute fencing helper executable; JSON stdin/stdout, no shell")
	batch := fs.Int("batch", 256, "maximum verified-fenced assignments to reassign (1..1000)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	if action == "resolve" && *account == "" {
		return errors.New("-account is required")
	}
	if action == "meeting-media" {
		id, e := uuid.Parse(strings.TrimPrefix(*room, "tms-"))
		if *tenant == "" || e != nil || id == uuid.Nil || (*room != id.String() && *room != "tms-"+strings.ReplaceAll(id.String(), "-", "")) {
			return errors.New("meeting-media requires -tenant and -room (UUID or tms- identifier)")
		}
		*room = id.String()
	}
	if (action == "drain" || action == "resume" || action == "retire" || action == "record-fence" || action == "recover") && (*node == "" || *incarnation == "") {
		return errors.New("-node and -incarnation are required")
	}
	if action == "record-fence" && (!*confirmed || *evidence == "") {
		return errors.New("-confirmed-off and -evidence are required; fence the old VM before recording proof")
	}
	if (action == "recover" || action == "retire") && *helper == "" {
		return errors.New("recover/retire require -fence-helper; heartbeat expiry alone cannot release ownership")
	}
	if *batch < 1 || *batch > 1000 {
		return errors.New("-batch must be 1..1000")
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	if cfg.Storage.Driver != "postgres" {
		return errors.New("dynamic cluster requires PostgreSQL")
	}
	db, err := sql.Open("postgres", cfg.Storage.Postgres.DSN)
	if err != nil {
		return err
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if err = db.PingContext(ctx); err != nil {
		return err
	}
	d := &cluster.Directory{DB: db, Timeout: cfg.Cluster.Timeout}
	var result any = map[string]string{"status": "ok"}
	switch action {
	case "init":
		// Explicit provisioning creates the ordinary TMS schema as well;
		// frontend/backend serving processes do not provision application data.
		var store storage.Driver
		store, err = storage.Open(ctx, cfg.Storage)
		if err == nil {
			err = (&cluster.Directory{DB: store.DB()}).Init(ctx)
			if err == nil && cfg.Cluster.MailSharding {
				err = store.ImportLegacyMailReports(ctx)
			}
			store.Close()
		}
	case "status":
		result, err = d.Nodes(ctx)
	case "coordinators":
		result, err = d.Coordinators(ctx)
	case "meeting-media":
		if !cfg.Cluster.MeetingRouting || len(cfg.Meetings.Nodes) == 0 {
			return errors.New("meeting-media requires coordinator configuration with meetings.nodes")
		}
		// Inspection does not issue client credentials.
		media := cfg.Meetings
		media.TURNURLs, media.TURNSecretEnv = nil, ""
		s, e := meetings.Start(ctx, media)
		if e != nil {
			return e
		}
		defer s.Close()
		result, err = s.InspectMedia(ctx, db, *tenant, *room)
	case "inspect":
		result, err = d.Inspect(ctx, *account)
	case "reassign":
		result, err = d.ReassignFenced(ctx, *batch)
	case "resume":
		err = d.Resume(ctx, *node, *incarnation)
	case "retire":
		err = d.Retire(ctx, *node, *incarnation, cluster.CommandFencer{Path: *helper})
		result = map[string]string{"status": "fenced", "node_id": *node, "incarnation": *incarnation, "reassignment": "automatic on live backends"}
	case "resolve":
		result, err = d.Resolve(ctx, *account)
	case "drain":
		err = d.Drain(ctx, *node, *incarnation)
	case "recover":
		err = d.Recover(ctx, *node, *incarnation, cluster.CommandFencer{Path: *helper})
	case "record-fence":
		err = d.Fence(ctx, *node, *incarnation, *evidence)
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(result)
}
