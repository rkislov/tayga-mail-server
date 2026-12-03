package storage

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

var ErrSpamLearningLease = errors.New("spam learning lease expired or replaced")

func (s *Store) learningClock() string {
	if s.dialect == DialectPostgres {
		return `floor(extract(epoch FROM statement_timestamp()))::bigint`
	}
	return `CAST(strftime('%s','now') AS INTEGER)`
}

// SetSpamLearningPolicy must be called before accepting client connections.
// The callback may safely read a live immutable settings snapshot.
func (s *Store) SetSpamLearningPolicy(policy func() (bool, string)) { s.learningPolicy = policy }
func (s *Store) InsertCopiedMessage(ctx context.Context, msg *Message, sourceMailboxID string) (*Message, error) {
	return s.insertMessage(ctx, msg, "", "", sourceMailboxID)
}
func spamTransition(from, to, folder string) string {
	isSpam := func(v string) bool {
		return strings.EqualFold(v, "Junk") || strings.EqualFold(v, "Spam") || folder != "" && strings.EqualFold(v, folder)
	}
	if isSpam(from) == isSpam(to) {
		return ""
	}
	if isSpam(to) {
		return "spam"
	}
	if strings.EqualFold(to, "Trash") || strings.EqualFold(to, "Deleted Items") || strings.EqualFold(to, "Quarantine") {
		return ""
	}
	return "ham"
}

// Called in the move/copy transaction: initial SMTP/Sieve delivery never trains.
func (s *Store) queueSpamLearning(ctx context.Context, tx *sql.Tx, id, fromID, toID string) error {
	if s.learningPolicy == nil {
		return nil
	}
	enabled, folder := s.learningPolicy()
	if !enabled {
		return nil
	}
	var from, to, user, other, domain string
	if err := tx.QueryRowContext(ctx, s.rebind(`SELECT name,user_id FROM mailboxes WHERE id=?`), fromID).Scan(&from, &other); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, s.rebind(`SELECT m.name,m.user_id,u.domain_id FROM mailboxes m JOIN users u ON u.id=m.user_id WHERE m.id=?`), toID).Scan(&to, &user, &domain); err != nil {
		return err
	}
	if user != other {
		return nil
	}
	class := spamTransition(from, to, folder)
	if class == "" {
		return nil
	}
	clock := s.learningClock()
	_, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO spam_learning_jobs(message_id,user_id,domain_id,class,next_attempt,updated_at) VALUES(?,?,?,?,`+clock+`,`+clock+`) ON CONFLICT(message_id) DO UPDATE SET class=excluded.class,revision=spam_learning_jobs.revision+1,attempts=0,next_attempt=excluded.next_attempt,updated_at=excluded.updated_at,state='pending',last_error=''`), id, user, domain, class)
	return err
}

type SpamLearningJob struct {
	MessageID, UserID, DomainID, Class string
	Revision                           int64
	Attempts                           int
	LeaseToken                         string
}

func (s *Store) DueSpamLearning(ctx context.Context) ([]SpamLearningJob, error) {
	return s.dueSpamLearning(ctx, "", nil)
}

// DueSpamLearningForNode excludes foreign assignments before the page limit.
// Unassigned users still pass the writer gate, which resolves ownership.
func (s *Store) DueSpamLearningForNode(ctx context.Context, nodeID, incarnation string) ([]SpamLearningJob, error) {
	if s.dialect != DialectPostgres || nodeID == "" || incarnation == "" {
		return nil, ErrSpamLearningLease
	}
	return s.dueSpamLearning(ctx, ` AND NOT EXISTS(SELECT 1 FROM dynamic_cluster_accounts a WHERE a.account_id='mail:' || spam_learning_jobs.user_id AND (a.node_id<>? OR a.incarnation<>?))`, []any{nodeID, incarnation})
}

func (s *Store) dueSpamLearning(ctx context.Context, filter string, args []any) ([]SpamLearningJob, error) {
	clock := s.learningClock()
	rows, err := s.db.QueryContext(ctx, s.rebind(`SELECT message_id,user_id,domain_id,class,revision,attempts FROM spam_learning_jobs WHERE state='pending' AND lease_until<=`+clock+` AND next_attempt<=`+clock+filter+` ORDER BY next_attempt,message_id LIMIT 25`), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []SpamLearningJob
	for rows.Next() {
		var j SpamLearningJob
		if err = rows.Scan(&j.MessageID, &j.UserID, &j.DomainID, &j.Class, &j.Revision, &j.Attempts); err != nil {
			return nil, err
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}
func (s *Store) FinishSpamLearning(ctx context.Context, j SpamLearningJob, outcome, detail string) error {
	if j.LeaseToken == "" {
		return ErrSpamLearningLease
	}
	state := "done"
	next := int64(0)
	if outcome == "error" {
		state = "pending"
		next = int64(1<<min(j.Attempts, 8)) * 60
		if j.Attempts >= 7 {
			state = "failed"
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := `SELECT ` + s.learningClock() + ` FROM spam_learning_jobs WHERE message_id=? AND lease_token=? AND lease_until>` + s.learningClock()
	if s.dialect == DialectPostgres {
		q += ` FOR UPDATE`
	}
	var now int64
	if err = tx.QueryRowContext(ctx, s.rebind(q), j.MessageID, j.LeaseToken).Scan(&now); errors.Is(err, sql.ErrNoRows) {
		return ErrSpamLearningLease
	} else if err != nil {
		return err
	}
	if next > 0 {
		next += now
	}
	_, err = tx.ExecContext(ctx, s.rebind(`UPDATE spam_learning_jobs SET state=?,attempts=attempts+1,next_attempt=?,last_error=?,updated_at=? WHERE message_id=? AND revision=? AND lease_token=?`), state, next, detail, now, j.MessageID, j.Revision, j.LeaseToken)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, s.rebind(`UPDATE spam_learning_jobs SET lease_until=0,lease_token='' WHERE message_id=? AND lease_token=?`), j.MessageID, j.LeaseToken)
	if err != nil {
		return err
	}
	// Every acknowledged attempt is counted even if a newer correction arrived.
	_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO protection_counters(domain_id,kind,outcome,bucket,count) VALUES(?,'learning',?,?,1) ON CONFLICT(domain_id,kind,outcome,bucket) DO UPDATE SET count=protection_counters.count+1`), j.DomainID, outcome, now/3600*3600)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) CheckSpamLearningLease(ctx context.Context, j SpamLearningJob) error {
	if j.LeaseToken == "" {
		return ErrSpamLearningLease
	}
	var valid int
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT 1 FROM spam_learning_jobs WHERE message_id=? AND lease_token=? AND lease_until>`+s.learningClock()), j.MessageID, j.LeaseToken).Scan(&valid)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSpamLearningLease
	}
	return err
}
func (s *Store) RecordProtection(ctx context.Context, domain, kind, outcome string) error {
	_, err := s.db.ExecContext(ctx, s.rebind(`INSERT INTO protection_counters(domain_id,kind,outcome,bucket,count) VALUES(?,?,?,?,1) ON CONFLICT(domain_id,kind,outcome,bucket) DO UPDATE SET count=protection_counters.count+1`), domain, kind, outcome, time.Now().Unix()/3600*3600)
	return err
}
func (s *Store) ProtectionStatistics(ctx context.Context, domains []string, since int64) (map[string]any, error) {
	filter := ""
	args := []any{since}
	if domains != nil {
		if len(domains) == 0 {
			filter = " AND 1=0"
		} else {
			filter = " AND domain_id IN (" + strings.TrimSuffix(strings.Repeat("?,", len(domains)), ",") + ")"
			for _, d := range domains {
				args = append(args, d)
			}
		}
	}
	counts := map[string]map[string]int64{"learning": {}, "antivirus": {}}
	rows, err := s.db.QueryContext(ctx, s.rebind(`SELECT kind,outcome,SUM(count) FROM protection_counters WHERE bucket>=?`+filter+` GROUP BY kind,outcome`), args...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var kind, outcome string
		var n int64
		if err = rows.Scan(&kind, &outcome, &n); err != nil {
			rows.Close()
			return nil, err
		}
		if counts[kind] == nil {
			counts[kind] = map[string]int64{}
		}
		counts[kind][outcome] = n
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	rows, err = s.db.QueryContext(ctx, s.rebind(`SELECT state,COUNT(*) FROM spam_learning_jobs WHERE 1=1`+filter+` GROUP BY state`), args[1:]...)
	if err != nil {
		return nil, err
	}
	queue := map[string]int64{}
	for rows.Next() {
		var state string
		var n int64
		if err = rows.Scan(&state, &n); err != nil {
			rows.Close()
			return nil, err
		}
		queue[state] = n
	}
	err = rows.Err()
	rows.Close()
	return map[string]any{"counts": counts, "queue": queue}, err
}

// A short lease serializes retries and corrections across multiple processes.
func (s *Store) ClaimSpamLearning(ctx context.Context, j *SpamLearningJob) (bool, error) {
	if j == nil {
		return false, ErrSpamLearningLease
	}
	clock := s.learningClock()
	token := NewID()
	r, e := s.db.ExecContext(ctx, s.rebind(`UPDATE spam_learning_jobs SET lease_until=`+clock+`+60,lease_token=? WHERE message_id=? AND revision=? AND state='pending' AND lease_until<=`+clock+` AND next_attempt<=`+clock), token, j.MessageID, j.Revision)
	if e != nil {
		return false, e
	}
	n, e := r.RowsAffected()
	if e == nil && n == 1 {
		j.LeaseToken = token
	}
	return n == 1, e
}
func (s *Store) CleanupProtection(ctx context.Context) {
	_, _ = s.db.ExecContext(ctx, `DELETE FROM protection_counters WHERE bucket<`+s.learningClock()+`-7776000`)
	_, _ = s.db.ExecContext(ctx, `DELETE FROM spam_learning_jobs WHERE state='done' AND updated_at<`+s.learningClock()+`-604800`)
}
