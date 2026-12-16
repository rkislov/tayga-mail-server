package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
)

// Use one installation throughout. Debian and RPM server packages commonly
// put initdb and pg_ctl outside the service's PATH.
func postgresBin() (string, error) {
	if os.Geteuid() <= 0 {
		return "", errors.New("PostgreSQL backup verification requires an unprivileged Unix user")
	}
	var dirs []string
	if ctl, err := exec.LookPath("pg_ctl"); err == nil {
		dirs = append(dirs, filepath.Dir(ctl))
	}
	for _, pattern := range []string{"/usr/lib/postgresql/*/bin", "/usr/pgsql-*/bin"} {
		matches, _ := filepath.Glob(pattern)
		slices.Reverse(matches)
		dirs = append(dirs, matches...)
	}
next:
	for _, dir := range dirs {
		for _, name := range []string{"postgres", "pg_ctl", "initdb", "pg_restore", "pg_dump"} {
			if _, err := exec.LookPath(filepath.Join(dir, name)); err != nil {
				continue next
			}
		}
		return dir, nil
	}
	return "", errors.New("PostgreSQL backup requires pg_dump, pg_restore, pg_ctl, initdb and postgres in one installation")
}

// Parse exactly the URI and keyword DSNs used by the storage driver. Never
// return parse diagnostics, DSNs or client stderr: they can contain secrets.
func dumpEnv(dsn string) ([]string, error) {
	cfg, err := pq.NewConfig(dsn)
	if err != nil || strings.TrimSpace(dsn) == "" || cfg.Database == "" || cfg.Host == "" || cfg.User == "" ||
		cfg.SSLInline || len(cfg.Multi) != 0 {
		return nil, errors.New("invalid or unsupported PostgreSQL backup connection settings")
	}
	if cfg.SSLMode == "" {
		cfg.SSLMode = pq.SSLModeRequire // pq defaults to require, libpq to prefer
	}
	if cfg.ConnectTimeout <= 0 {
		cfg.ConnectTimeout = 10 * time.Second
	}
	env := []string{
		"LC_ALL=C", "PGHOST=" + cfg.Host, "PGPORT=" + strconv.Itoa(int(cfg.Port)),
		"PGUSER=" + cfg.User, "PGPASSWORD=" + cfg.Password, "PGDATABASE=" + cfg.Database,
		"PGSSLMODE=" + string(cfg.SSLMode),
		"PGCONNECT_TIMEOUT=" + strconv.Itoa(int(cfg.ConnectTimeout/time.Second)),
	}
	if cfg.Hostaddr.IsValid() {
		env = append(env, "PGHOSTADDR="+cfg.Hostaddr.String())
	}
	for key, value := range map[string]string{
		"PGPASSFILE": cfg.Passfile, "PGOPTIONS": cfg.Options,
		"PGSSLROOTCERT": cfg.SSLRootCert, "PGSSLCERT": cfg.SSLCert, "PGSSLKEY": cfg.SSLKey,
		"PGSSLMINPROTOCOLVERSION": string(cfg.SSLMinProtocolVersion),
		"PGSSLMAXPROTOCOLVERSION": string(cfg.SSLMaxProtocolVersion),
		"PGSSLNEGOTIATION":        string(cfg.SSLNegotiation),
		"PGTARGETSESSIONATTRS":    string(cfg.TargetSessionAttrs),
	} {
		if value != "" {
			env = append(env, key+"="+value)
		}
	}
	return env, nil
}

func dumpPostgres(ctx context.Context, dsn string, out *os.File) error {
	env, err := dumpEnv(dsn)
	if err != nil {
		return err
	}
	bin, err := postgresBin()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, filepath.Join(bin, "pg_dump"), "--format=custom", "--no-password")
	cmd.Env, cmd.Stdout = env, out
	return runTool(ctx, cmd)
}

func runTool(ctx context.Context, cmd *exec.Cmd) error {
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("PostgreSQL backup: %s failed: %w", filepath.Base(cmd.Path), err)
	}
	return nil
}

// trialCluster can only connect through its own short, private Unix socket.
// PGDATA, PGSERVICE, PGHOSTADDR and credentials are never inherited.
type trialCluster struct {
	bin, root, socket string
}

func (pg trialCluster) command(ctx context.Context, tool string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, filepath.Join(pg.bin, tool), args...)
	cmd.Dir = pg.root
	cmd.Env = []string{"LC_ALL=C", "PATH=/usr/bin:/bin", "HOME=" + pg.root, "PGPASSFILE=" + filepath.Join(pg.root, "no-passfile")}
	return cmd
}

func (pg trialCluster) open(user, database string) (*sql.DB, error) {
	connector, err := pq.NewConnectorConfig(pq.Config{
		Host: pg.socket, Port: 5432, Database: database, User: user,
		SSLMode: pq.SSLModeDisable, ConnectTimeout: 5 * time.Second, Passfile: filepath.Join(pg.root, "no-passfile"),
	})
	if err != nil {
		return nil, err
	}
	return sql.OpenDB(connector), nil
}

func withTrialCluster(ctx context.Context, work string, fn func(trialCluster) error) (err error) {
	bin, err := postgresBin()
	if err != nil {
		return err
	}
	root, err := os.MkdirTemp(work, ".tayga-restore-")
	if err != nil {
		return err
	}
	pg := trialCluster{bin: bin, root: root}
	// The server data can use a large TMPDIR. Keep the socket short even if
	// TMPDIR is long, with no user-controlled text in pg_ctl's shell options.
	pg.socket, err = os.MkdirTemp("/tmp", "tayga-pg-")
	if err != nil {
		_ = os.RemoveAll(root)
		return err
	}
	defer func() {
		if _, e := os.Lstat(filepath.Join(root, "data", "postmaster.pid")); !os.IsNotExist(e) {
			// Never remove files under a running server, even on cancellation.
			stopCtx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer cancel()
			if e := runTool(stopCtx, pg.command(stopCtx, "pg_ctl", "-D", "data", "-w", "-t", "20", "-m", "immediate", "stop")); e != nil {
				err = errors.Join(err, e)
				return
			}
		}
		err = errors.Join(err, os.RemoveAll(root), os.RemoveAll(pg.socket))
	}()
	// initdb starts its own single-user backend. Interrupt it gracefully so
	// it can wait for that child before we remove the temporary data files.
	initDB := pg.command(ctx, "initdb", "-D", "data", "-U", "trial_admin",
		"--encoding=UTF8", "--no-locale", "--no-sync", "--auth-local=trust", "--auth-host=reject")
	initDB.Cancel = func() error { return initDB.Process.Signal(os.Interrupt) }
	initDB.WaitDelay = 20 * time.Second
	if err := runTool(ctx, initDB); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	// Let pg_ctl finish its bounded startup before handling cancellation.
	// Killing it during fork can leave an orphan server without a PID file.
	startCtx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	opts := "-c listen_addresses= -k " + pg.socket + " -p 5432 -c unix_socket_permissions=0700 -c shared_buffers=16MB -c max_connections=12"
	if err := runTool(startCtx, pg.command(startCtx, "pg_ctl", "-D", "data", "-w", "-t", "20", "-l", os.DevNull, "-o", opts, "start")); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	admin, err := pg.open("trial_admin", "postgres")
	if err != nil {
		return err
	}
	defer admin.Close()
	if _, err := admin.ExecContext(ctx, "CREATE ROLE trial_user LOGIN NOSUPERUSER"); err != nil {
		return err
	}
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE trial OWNER trial_user"); err != nil {
		return err
	}
	return fn(pg)
}

func verifyPostgres(ctx context.Context, path, work string, check func(*sql.DB) error) error {
	in, err := os.Open(path)
	if err != nil {
		return err
	}
	defer in.Close()
	return withTrialCluster(ctx, work, func(pg trialCluster) error {
		cmd := pg.command(ctx, "pg_restore", "--format=custom", "--exit-on-error", "--no-owner", "--no-acl",
			"--no-tablespaces", "--no-password", "--host="+pg.socket, "--port=5432", "--username=trial_user", "--dbname=trial")
		cmd.Stdin = in
		if err := runTool(ctx, cmd); err != nil {
			return err
		}
		db, err := pg.open("trial_user", "trial")
		if err != nil {
			return err
		}
		defer db.Close()
		return checkDatabase(ctx, "postgres", db, check)
	})
}
