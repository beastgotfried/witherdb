package cleanup

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/beastgotfried/witherdb/internal/postgres"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

func database(t *testing.T) *sql.DB {
	t.Helper()
	url := os.Getenv("WITHERDB_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("WITHERDB_TEST_DATABASE_URL is not set")
	}
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal("invalid test database configuration")
	}
	admin := stdlib.OpenDB(*cfg)
	schema := fmt.Sprintf("cleanup_test_%d", time.Now().UnixNano())
	if _, err = admin.Exec(`CREATE SCHEMA ` + schema); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	cfg.RuntimeParams["search_path"] = schema
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { db.Close(); _, _ = admin.Exec(`DROP SCHEMA ` + schema + ` CASCADE`); admin.Close() })
	if err = postgres.Apply(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	if err = (postgres.Store{DB: db}).Register(context.Background(), "p", "repo", "tree"); err != nil {
		t.Fatal(err)
	}
	return db
}

func exec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}
func count(t *testing.T, db *sql.DB, q string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
func cutoff() time.Time { return time.Date(2020, 1, 3, 0, 0, 0, 0, time.UTC) }
func event(t *testing.T, db *sql.DB, id, retention string) {
	t.Helper()
	exec(t, db, `INSERT INTO event_log VALUES('2020-01-01 12:00Z','p','main',$1,'tool','test',$1,'tree','{}',$2)`, id, retention)
}
func action(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	exec(t, db, `INSERT INTO action_attempts VALUES('p','main',$1,'fp','hash','shell','failed',1,'2020-01-01 12:00Z')`, id)
}
func memory(t *testing.T, db *sql.DB, seq int, branch, source string, verified bool) {
	t.Helper()
	exec(t, db, `INSERT INTO memories VALUES('p',$1,$1)`, fmt.Sprint(seq))
	exec(t, db, `INSERT INTO memory_versions VALUES('p',$1,$2,$3,'EPISODE','evidence',$4,'{}','[]',$5,1,'2020-01-01Z')`, seq, branch, fmt.Sprint(seq), verified, source)
}
func run(t *testing.T, db *sql.DB, apply bool) Report {
	t.Helper()
	r, err := Run(context.Background(), db, cutoff(), 100, apply)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRetentionPreservesEvidenceAndDryRun(t *testing.T) {
	db := database(t)
	exec(t, db, `SELECT wither_partitions('2020-01-01')`)
	for _, id := range []string{"ordinary", "protected", "receipt", "memory", "open", "verification", "unused"} {
		ret := "operational"
		if id == "protected" {
			ret = "protected"
		}
		event(t, db, id, ret)
	}
	for _, id := range []string{"receipt", "memory", "verification", "unused", "protected"} {
		action(t, db, id)
	}
	exec(t, db, `INSERT INTO failure_receipts VALUES('p','receipt','fp','sig','target','test failed',0,'{}'); INSERT INTO verification_events VALUES('p','verification','verified'); INSERT INTO agent_sessions VALUES('p','test','open','run','tree','main','2020-01-01Z',NULL,'lease')`)
	memory(t, db, 1, "main", "memory", true)
	exec(t, db, `INSERT INTO code_facts(project,repository,language,parser_version,content_hash,facts,created_at) VALUES('p','repo','go','v','orphan','{}','2020-01-01Z')`)
	dry := run(t, db, false)
	if dry.Applied || dry.Partitions != 2 || dry.Events != 7 || dry.ProtectedEvents != 6 || dry.Actions != 0 || dry.Facts != 1 {
		t.Fatalf("dry: %+v", dry)
	}
	if count(t, db, `SELECT count(*) FROM event_log`) != 7 || count(t, db, `SELECT count(*) FROM protected_events`) != 0 {
		t.Fatal("dry run changed data")
	}
	applied := run(t, db, true)
	if !applied.Applied || applied.Partitions != dry.Partitions || applied.ProtectedEvents != 6 || applied.Facts != 1 {
		t.Fatalf("apply: %+v", applied)
	}
	if count(t, db, `SELECT count(*) FROM protected_events`) != 6 || count(t, db, `SELECT count(*) FROM event_log`) != 0 || count(t, db, `SELECT count(*) FROM action_attempts`) != 5 {
		t.Fatal("evidence lost")
	}
	exec(t, db, `UPDATE agent_sessions SET ended_at=now()`)
	again := run(t, db, true)
	if again.Partitions != 0 || again.Actions != 0 || again.Facts != 0 {
		t.Fatalf("repeat: %+v", again)
	}
	if count(t, db, `SELECT count(*) FROM memory_versions WHERE source='memory'`) != 1 {
		t.Fatal("knowledge lost")
	}
}

func TestDroppedVersionsAndLimits(t *testing.T) {
	db := database(t)
	exec(t, db, `INSERT INTO branches(project_id,name,parent,workflow,state,fork_seq,head_seq,closed_at,closed_seq) VALUES
 ('p','leaf','main','main','DROPPED',0,10,'2020-01-01Z',10),
 ('p','ancestor','main','main','DROPPED',0,10,'2020-01-01Z',10),
 ('p','child','ancestor','main','ACTIVE',5,5,NULL,NULL),
 ('p','session','main','main','DROPPED',0,10,'2020-01-01Z',10),
 ('p','merged','main','main','MERGED',0,10,'2020-01-01Z',10)`)
	memory(t, db, 1, "leaf", "", false)
	memory(t, db, 2, "leaf", "", false)
	memory(t, db, 3, "leaf", "", true)
	memory(t, db, 4, "ancestor", "", false)
	memory(t, db, 5, "session", "", false)
	memory(t, db, 6, "merged", "", false)
	exec(t, db, `INSERT INTO agent_sessions VALUES('p','test','s','r','tree','session','2020-01-01Z',NULL,'lease')`)
	for i := 0; i < 2; i++ {
		r, err := Run(context.Background(), db, cutoff(), 1, true)
		if err != nil || r.Versions != 1 {
			t.Fatalf("batch %+v %v", r, err)
		}
	}
	if count(t, db, `SELECT count(*) FROM memory_versions`) != 4 || count(t, db, `SELECT count(*) FROM memories`) != 6 {
		t.Fatal("lineage, verified evidence or record keys lost")
	}
	if r := run(t, db, true); r.Versions != 0 {
		t.Fatalf("repeat %+v", r)
	}
}

func TestCollisionRollsBackBeforeDrop(t *testing.T) {
	db := database(t)
	exec(t, db, `SELECT wither_partitions('2020-01-01')`)
	event(t, db, "collision", "protected")
	exec(t, db, `INSERT INTO protected_events SELECT * FROM event_log; UPDATE protected_events SET payload='{"different":true}'`)
	if _, err := Run(context.Background(), db, cutoff(), 100, true); err == nil {
		t.Fatal("accepted conflicting evidence")
	}
	if count(t, db, `SELECT count(*) FROM event_log`) != 1 {
		t.Fatal("partition removed before successful copy")
	}
}

func TestPartitionBoundsAndCurrentDays(t *testing.T) {
	db := database(t)
	exec(t, db, `SELECT wither_partitions('2020-01-01'); CREATE TABLE event_log_20190101 PARTITION OF event_log FOR VALUES FROM ('2019-01-01Z') TO ('2019-01-03Z')`)
	at := time.Date(2020, 1, 2, 12, 0, 0, 0, time.UTC)
	r, err := Run(context.Background(), db, at, 100, true)
	if err != nil || r.Partitions != 1 {
		t.Fatalf("partial day %+v %v", r, err)
	}
	if count(t, db, `SELECT count(*) FROM pg_class WHERE oid=to_regclass('event_log_20190101')`) != 1 {
		t.Fatal("non-daily partition removed")
	}
	if count(t, db, `SELECT count(*) FROM pg_inherits WHERE inhparent='event_log'::regclass`) != 6 {
		t.Fatal("unexpected partition retention")
	}
}

func TestBusyAndLockTimeout(t *testing.T) {
	db := database(t)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`SELECT pg_advisory_xact_lock($1)`, lockID); err != nil {
		t.Fatal(err)
	}
	r, err := Run(context.Background(), db, cutoff(), 1, true)
	if err != nil || !r.Busy || r.Applied {
		t.Fatalf("busy %+v %v", r, err)
	}
	tx.Rollback()
	tx, err = db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`SELECT pg_advisory_xact_lock_shared(78239164120829334)`); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err = Run(context.Background(), db, cutoff(), 1, true); err == nil {
		t.Fatal("expected lock timeout")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("lock timeout exceeded")
	}
}

func TestValidation(t *testing.T) {
	for _, test := range []struct {
		db     *sql.DB
		before time.Time
		limit  int
	}{{nil, cutoff(), 1}, {&sql.DB{}, time.Time{}, 1}, {&sql.DB{}, time.Now().Add(time.Hour), 1}, {&sql.DB{}, cutoff(), 0}, {&sql.DB{}, cutoff(), 10001}} {
		if _, err := Run(context.Background(), test.db, test.before, test.limit, false); err == nil {
			t.Fatal("invalid arguments accepted")
		}
	}
}

func TestUnreferencedActionsAndDerivedRows(t *testing.T) {
	db := database(t)
	exec(t, db, `SELECT wither_partitions('2020-01-01')`)
	event(t, db, "unused", "operational")
	action(t, db, "unused")
	event(t, db, "receipt", "operational")
	action(t, db, "receipt")
	exec(t, db, `INSERT INTO failure_receipts VALUES('p','receipt','fp','sig','target','test failed',0,'{}')`)
	exec(t, db, `INSERT INTO branches(project_id,name,parent,workflow,state,fork_seq,head_seq,closed_at,closed_seq) VALUES('p','leaf','main','main','DROPPED',0,1,'2020-01-01Z',1)`)
	memory(t, db, 1, "leaf", "", false)
	exec(t, db, `INSERT INTO memory_postings VALUES('p',1,'term',1); INSERT INTO memory_files VALUES('p',1,'a.go','hash'); INSERT INTO memory_symbols VALUES('p',1,'Thing')`)
	dry := run(t, db, false)
	if dry.Actions != 1 || dry.Versions != 1 || dry.ProtectedEvents != 1 {
		t.Fatalf("dry %+v", dry)
	}
	if count(t, db, `SELECT count(*) FROM action_attempts`) != 2 || count(t, db, `SELECT count(*) FROM memory_postings`) != 1 {
		t.Fatal("dry changed rows")
	}
	applied := run(t, db, true)
	if applied.Actions != dry.Actions || applied.Versions != dry.Versions || applied.ProtectedEvents != dry.ProtectedEvents {
		t.Fatalf("apply %+v dry %+v", applied, dry)
	}
	if count(t, db, `SELECT count(*) FROM memory_postings`) != 0 || count(t, db, `SELECT count(*) FROM memory_files`) != 0 || count(t, db, `SELECT count(*) FROM memory_symbols`) != 0 {
		t.Fatal("derived rows retained")
	}
	if count(t, db, `SELECT count(*) FROM memories`) != 1 || count(t, db, `SELECT count(*) FROM failure_receipts`) != 1 {
		t.Fatal("record identity or receipt removed")
	}
}

func TestASTGCReferencesAndSingleConnection(t *testing.T) {
	db := database(t)
	exec(t, db, `INSERT INTO code_facts(id,project,repository,language,parser_version,content_hash,facts,created_at) OVERRIDING SYSTEM VALUE VALUES
 (1,'p','repo','go','v','orphan','{}','2020-01-01Z'),
 (2,'p','repo','go','v','active','{}','2020-01-01Z'),
 (3,'p','repo','go','v','obsolete-base','{}','2020-01-01Z');
 INSERT INTO code_snapshots(id,project,repository,commit_hash,created_at) OVERRIDING SYSTEM VALUE VALUES
 (1,'p','repo','old','2020-01-01Z'),(2,'p','repo','active','2020-01-01Z');
 INSERT INTO code_base_files VALUES(1,'old.go',3),(2,'active.go',2);
 INSERT INTO code_worktrees(project,root,repository,snapshot_id) VALUES('p','tree','repo',2);
 INSERT INTO code_files VALUES('p','tree','active.go','.',2,false,false)`)
	db.SetMaxOpenConns(1)
	dry := run(t, db, false)
	if dry.Facts != 2 {
		t.Fatalf("dry %+v", dry)
	}
	r := run(t, db, true)
	if r.Facts != 2 || count(t, db, `SELECT count(*) FROM code_facts`) != 1 || count(t, db, `SELECT count(*) FROM code_snapshots`) != 1 {
		t.Fatalf("GC %+v", r)
	}
}

func TestCopyFailureRollsBackActionRemoval(t *testing.T) {
	db := database(t)
	exec(t, db, `SELECT wither_partitions('2020-01-01')`)
	event(t, db, "protected", "protected")
	event(t, db, "unused", "operational")
	action(t, db, "unused")
	exec(t, db, `CREATE FUNCTION reject_copy() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected copy failure'; END $$;
 CREATE TRIGGER reject_copy BEFORE INSERT ON protected_events FOR EACH ROW EXECUTE FUNCTION reject_copy()`)
	if _, err := Run(context.Background(), db, cutoff(), 100, true); err == nil {
		t.Fatal("copy failure ignored")
	}
	if count(t, db, `SELECT count(*) FROM event_log`) != 2 || count(t, db, `SELECT count(*) FROM action_attempts`) != 1 {
		t.Fatal("copy failure did not roll back retention")
	}
}

func TestASTFailureReportsCommittedRetention(t *testing.T) {
	db := database(t)
	exec(t, db, `SELECT wither_partitions('2020-01-01')`)
	hold, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback()
	if _, err = hold.Exec(`SELECT pg_advisory_xact_lock(hashtextextended('witherdb:codeindex:gc:v1',0))`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	r, err := Run(ctx, db, cutoff(), 100, true)
	if err == nil || !r.Applied || r.Partitions != 2 {
		t.Fatalf("partial completion %+v %v", r, err)
	}
	if count(t, db, `SELECT count(*) FROM pg_class WHERE oid=to_regclass('event_log_20200101')`) != 0 {
		t.Fatal("retention not committed before AST failure")
	}
}
