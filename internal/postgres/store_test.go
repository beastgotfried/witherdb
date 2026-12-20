package postgres

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/beastgotfried/witherdb/internal/search"
)

func isolatedDB(t *testing.T, migrate bool) *sql.DB {
	t.Helper()
	raw := os.Getenv("WITHERDB_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("WITHERDB_TEST_DATABASE_URL is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, err := Open(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	var suffix [12]byte
	if _, err = rand.Read(suffix[:]); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	schema := "witherdb_test_" + hex.EncodeToString(suffix[:])
	if _, err = admin.ExecContext(ctx, `CREATE SCHEMA "`+schema+`"`); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(ctx, `DROP SCHEMA "`+schema+`" CASCADE`); err != nil {
			t.Error(err)
		}
		admin.Close()
	})
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatal("invalid test URL")
	}
	query := parsed.Query()
	query.Set("search_path", schema)
	parsed.RawQuery = query.Encode()
	db, err := Open(ctx, parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if migrate {
		if err = Apply(ctx, db); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func testStore(t *testing.T) (Store, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	s := Store{DB: isolatedDB(t, true)}
	if err := s.Register(ctx, "p", "/canonical/repo", "/checkout/one"); err != nil {
		t.Fatal(err)
	}
	return s, ctx
}

func put(t *testing.T, s Store, ctx context.Context, branch string, m Memory) Memory {
	t.Helper()
	result, err := s.Put(ctx, "p", branch, m)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func fork(t *testing.T, s Store, ctx context.Context, parent, name string) Branch {
	t.Helper()
	result, err := s.Fork(ctx, "p", parent, name, "task")
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func lookup(t *testing.T, s Store, ctx context.Context, branch, key string) Memory {
	t.Helper()
	result, err := s.Lookup(ctx, "p", branch, key)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestRegisterAndIsolation(t *testing.T) {
	s, ctx := testStore(t)
	if err := s.Register(ctx, "p", "/canonical/repo", "/checkout/two"); err != nil {
		t.Fatal(err)
	}
	if err := s.Register(ctx, "p", "/another/repo", "/checkout/two"); !errors.Is(err, ErrRepositoryMismatch) {
		t.Fatalf("mismatch: %v", err)
	}
	var count int
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM worktrees WHERE project_id='p'`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("worktrees %d, %v", count, err)
	}
	if err := s.Register(ctx, "other", "/canonical/repo", "/checkout/one"); err != nil {
		t.Fatal(err)
	}
	put(t, s, ctx, "main", Memory{ID: "local-id", Key: "secret", Text: "private"})
	if _, err := s.Lookup(ctx, "other", "main", "secret"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("cross-project lookup: %v", err)
	}
	if _, err := s.Put(ctx, "other", "main", Memory{ID: "local-id", Key: "unrelated"}); err != nil {
		t.Fatalf("project-local IDs: %v", err)
	}
	branches, err := s.Branches(ctx, "p")
	if err != nil || len(branches) != 1 || branches[0].Name != "main" || branches[0].Parent != "" {
		t.Fatalf("branches %#v, %v", branches, err)
	}
	if _, err = s.Branches(ctx, "missing"); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("unknown project: %v", err)
	}
	if _, err = s.Lookup(ctx, "p", "missing", "secret"); !errors.Is(err, ErrBranchNotFound) {
		t.Fatalf("unknown branch: %v", err)
	}
	if _, err = s.Lookup(ctx, "p", "main", "missing"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing key: %v", err)
	}
	if _, err = s.Fork(ctx, "p", "main", "main", ""); !errors.Is(err, ErrReservedBranch) {
		t.Fatalf("reserved fork: %v", err)
	}
	if err = s.Drop(ctx, "p", "main"); !errors.Is(err, ErrReservedBranch) {
		t.Fatalf("reserved drop: %v", err)
	}
	if _, err = s.Merge(ctx, "p", "main"); !errors.Is(err, ErrReservedBranch) {
		t.Fatalf("reserved merge: %v", err)
	}
}

func TestNestedSnapshotsAndDrop(t *testing.T) {
	s, ctx := testStore(t)
	base := put(t, s, ctx, "main", Memory{Key: "shared", Text: "original", Verified: true})
	child := fork(t, s, ctx, "main", "child")
	put(t, s, ctx, "main", Memory{Key: "shared", Text: "new parent", Verified: true})
	fork(t, s, ctx, "main", "sibling")
	put(t, s, ctx, "sibling", Memory{Key: "hidden", Text: "sibling private"})
	if got := lookup(t, s, ctx, "child", "shared"); got.Seq != base.Seq {
		t.Fatalf("parent snapshot: %#v", got)
	}
	if _, err := s.Lookup(ctx, "p", "child", "hidden"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("sibling leak: %v", err)
	}
	v1 := put(t, s, ctx, "child", Memory{Key: "local", Text: "child version", Verified: true})
	grand := fork(t, s, ctx, "child", "grandchild")
	put(t, s, ctx, "child", Memory{Key: "local", Text: "later child", Verified: true})
	if got := lookup(t, s, ctx, "grandchild", "local"); got.Seq != v1.Seq {
		t.Fatalf("nested child cutoff: %#v", got)
	}
	if got := lookup(t, s, ctx, "grandchild", "shared"); got.Seq != base.Seq {
		t.Fatalf("nested ancestor cutoff: %#v", got)
	}
	historical, err := s.Visible(ctx, "p", "main", base.Seq)
	if err != nil || len(historical) != 1 || historical[0].Text != "original" {
		t.Fatalf("as-of: %#v, %v", historical, err)
	}
	if _, err = s.Visible(ctx, "p", "grandchild", grand.ForkSeq-1); !errors.Is(err, ErrSnapshot) {
		t.Fatalf("before fork: %v", err)
	}
	if _, err = s.Visible(ctx, "p", "main", 99999); !errors.Is(err, ErrSnapshot) {
		t.Fatalf("future snapshot: %v", err)
	}
	if err = s.Drop(ctx, "p", "child"); !errors.Is(err, ErrBranchHasChildren) {
		t.Fatalf("drop active ancestor: %v", err)
	}
	if err = s.Drop(ctx, "p", "grandchild"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Visible(ctx, "p", "grandchild", 0); !errors.Is(err, ErrBranchState) {
		t.Fatalf("dropped visibility: %v", err)
	}
	if _, err = s.Put(ctx, "p", "grandchild", Memory{Key: "no"}); !errors.Is(err, ErrBranchState) {
		t.Fatalf("dropped write: %v", err)
	}
	if _, err = s.Fork(ctx, "p", "grandchild", "no", ""); !errors.Is(err, ErrBranchState) {
		t.Fatalf("dropped fork: %v", err)
	}
	if err = s.Drop(ctx, "p", "child"); err != nil {
		t.Fatal(err)
	}
	branches, err := s.Branches(ctx, "p")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range branches {
		if b.Name == child.Name && b.State != "DROPPED" {
			t.Fatalf("state: %#v", b)
		}
	}
}

func TestAtomicThreeWayMerge(t *testing.T) {
	s, ctx := testStore(t)
	for _, key := range []string{"a", "z"} {
		put(t, s, ctx, "main", Memory{Key: key, Text: "base", Verified: true})
	}
	fork(t, s, ctx, "main", "child")
	for _, key := range []string{"z", "a"} {
		put(t, s, ctx, "child", Memory{Key: key, Text: "ours", Verified: true})
		put(t, s, ctx, "main", Memory{Key: key, Text: "theirs", Verified: true})
	}
	evidence := Memory{Key: "new", Kind: "INVARIANT", Text: "promote me", Verified: true, Source: "event-id", Files: map[string]string{"a.go": strings.Repeat("a", 64)}, Symbols: []string{"pkg.A"}}
	written := put(t, s, ctx, "child", evidence)
	put(t, s, ctx, "child", Memory{Key: "unverified", Text: "do not promote"})
	var seqBefore int64
	if err := s.DB.QueryRowContext(ctx, `SELECT seq FROM projects WHERE id='p'`).Scan(&seqBefore); err != nil {
		t.Fatal(err)
	}
	conflicts, err := s.Merge(ctx, "p", "child")
	if err != nil || !reflect.DeepEqual(conflicts, []string{"a", "z"}) {
		t.Fatalf("conflicts %#v, %v", conflicts, err)
	}
	var seqAfter int64
	if err = s.DB.QueryRowContext(ctx, `SELECT seq FROM projects WHERE id='p'`).Scan(&seqAfter); err != nil || seqBefore != seqAfter {
		t.Fatalf("conflicting merge mutated sequence: %d -> %d, %v", seqBefore, seqAfter, err)
	}
	if _, err = s.Lookup(ctx, "p", "main", "new"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("partial promotion: %v", err)
	}
	for _, key := range []string{"a", "z"} {
		put(t, s, ctx, "main", Memory{Key: key, Text: "ours", Verified: true})
	}
	conflicts, err = s.Merge(ctx, "p", "child")
	if err != nil || len(conflicts) != 0 {
		t.Fatalf("merge: %#v, %v", conflicts, err)
	}
	got := lookup(t, s, ctx, "main", "new")
	if got.ID != written.ID || got.Branch != "main" || got.Source != evidence.Source || !reflect.DeepEqual(got.Files, evidence.Files) || !reflect.DeepEqual(got.Symbols, evidence.Symbols) {
		t.Fatalf("promoted evidence: %#v", got)
	}
	if _, err = s.Lookup(ctx, "p", "main", "unverified"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unverified promoted: %v", err)
	}
	if _, err = s.Merge(ctx, "p", "child"); !errors.Is(err, ErrBranchState) {
		t.Fatalf("merge twice: %v", err)
	}
	if _, err = s.Put(ctx, "p", "child", Memory{Key: "no"}); !errors.Is(err, ErrBranchState) {
		t.Fatalf("write merged: %v", err)
	}
	if _, err = s.Visible(ctx, "p", "child", 0); err != nil {
		t.Fatalf("merged history: %v", err)
	}
}

func TestNestedMergeAndNoUnverifiedFallback(t *testing.T) {
	s, ctx := testStore(t)
	original := put(t, s, ctx, "main", Memory{Key: "base", Text: "old", Verified: true})
	fork(t, s, ctx, "main", "parent")
	fork(t, s, ctx, "parent", "nested")
	put(t, s, ctx, "main", Memory{Key: "base", Text: "new", Verified: true})
	put(t, s, ctx, "nested", Memory{Key: "base", Text: "nested", Verified: true})
	put(t, s, ctx, "nested", Memory{Key: "hidden", Text: "verified earlier", Verified: true})
	put(t, s, ctx, "nested", Memory{Key: "hidden", Text: "unverified replacement"})
	if conflicts, err := s.Merge(ctx, "p", "nested"); err != nil || len(conflicts) != 0 {
		t.Fatalf("nested merge: %#v, %v", conflicts, err)
	}
	if got := lookup(t, s, ctx, "parent", "base"); got.Text != "nested" {
		t.Fatalf("nested promotion: %#v", got)
	}
	if _, err := s.Lookup(ctx, "p", "parent", "hidden"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("obsolete verified version promoted: %v", err)
	}
	historical, err := s.Visible(ctx, "p", "parent", original.Seq)
	if err != nil || len(historical) != 1 || historical[0].Text != "old" {
		t.Fatalf("ancestor history after nested merge: %#v, %v", historical, err)
	}
	if conflicts, err := s.Merge(ctx, "p", "parent"); err != nil || !reflect.DeepEqual(conflicts, []string{"base"}) {
		t.Fatalf("ancestor cutoff lost: %#v, %v", conflicts, err)
	}
}

func TestCandidatesSnapshotStatisticsAndScope(t *testing.T) {
	s, ctx := testStore(t)
	d1 := put(t, s, ctx, "main", Memory{ID: "a", Key: "a", Text: "alpha alpha beta", Files: map[string]string{"auth/token.go": strings.Repeat("a", 64)}, Symbols: []string{"pkg.Refresh"}})
	d2 := put(t, s, ctx, "main", Memory{ID: "b", Key: "b", Text: "beta gamma", Files: map[string]string{"other.go": strings.Repeat("b", 64)}})
	put(t, s, ctx, "main", Memory{ID: "c", Key: "c", Text: ""})
	fork(t, s, ctx, "main", "child")
	fork(t, s, ctx, "main", "sibling")
	put(t, s, ctx, "sibling", Memory{ID: "private", Key: "private", Text: strings.Repeat("alpha ", 100)})
	put(t, s, ctx, "main", Memory{Key: "a", Text: "replacement gamma"})
	candidates, err := s.Candidates(ctx, "p", "child", 0, []string{"alpha", "alpha", "beta", "missing"}, nil, nil, 20)
	if err != nil {
		t.Fatal(err)
	}
	if candidates.N != 3 || candidates.TotalLength != 5 || candidates.DF["alpha"] != 1 || candidates.DF["beta"] != 2 || candidates.DF["missing"] != 0 || candidates.Partial || len(candidates.Documents) != 2 {
		t.Fatalf("statistics: %#v", candidates)
	}
	if candidates.Documents[0].Seq != d1.Seq || candidates.Documents[1].Seq != d2.Seq {
		t.Fatalf("snapshot docs: %#v", candidates.Documents)
	}
	scoped, err := s.Candidates(ctx, "p", "child", 0, []string{"beta"}, []string{"auth/token.go"}, nil, 20)
	if err != nil || scoped.N != 3 || scoped.DF["beta"] != 2 || len(scoped.Documents) != 1 || scoped.Documents[0].ID != "a" {
		t.Fatalf("scope corpus: %#v, %v", scoped, err)
	}
	union, err := s.Candidates(ctx, "p", "child", 0, []string{"beta"}, []string{"other.go"}, []string{"pkg.Refresh"}, 20)
	if err != nil || len(union.Documents) != 2 {
		t.Fatalf("scope union: %#v, %v", union, err)
	}
	exact, err := s.Candidates(ctx, "p", "child", 0, []string{"beta"}, []string{"token.go"}, []string{"Refresh"}, 20)
	if err != nil || len(exact.Documents) != 0 {
		t.Fatalf("non-exact scopes: %#v, %v", exact, err)
	}
	partial, err := s.Candidates(ctx, "p", "child", 0, []string{"beta"}, nil, nil, 1)
	if err != nil || len(partial.Documents) != 1 || !partial.Partial || partial.Documents[0].ID != "a" {
		t.Fatalf("budget: %#v, %v", partial, err)
	}
	empty, err := s.Candidates(ctx, "p", "child", 0, nil, nil, nil, 20)
	if err != nil || len(empty.Documents) != 0 || empty.N != 3 || empty.Partial {
		t.Fatalf("empty query: %#v, %v", empty, err)
	}
	latest, err := s.Candidates(ctx, "p", "main", 0, []string{"alpha", "gamma"}, nil, nil, 20)
	if err != nil || latest.DF["alpha"] != 0 || latest.DF["gamma"] != 2 || latest.TotalLength != 4 {
		t.Fatalf("replaced postings: %#v, %v", latest, err)
	}
	past, err := s.Candidates(ctx, "p", "main", d1.Seq, []string{"alpha"}, nil, nil, 20)
	if err != nil || past.N != 1 || past.TotalLength != 3 || past.DF["alpha"] != 1 {
		t.Fatalf("past corpus: %#v, %v", past, err)
	}
}

func TestPutTxRollbackAndEmptyValues(t *testing.T) {
	s, ctx := testStore(t)
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.PutTx(ctx, tx, "p", "main", Memory{Key: "rollback", Text: "words"}); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Lookup(ctx, "p", "main", "rollback"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("rollback: %v", err)
	}
	nils := put(t, s, ctx, "main", Memory{Key: "nil"})
	empty := put(t, s, ctx, "main", Memory{Key: "empty", Files: map[string]string{}, Symbols: []string{}})
	for _, written := range []Memory{nils, empty} {
		got := lookup(t, s, ctx, "main", written.Key)
		if !reflect.DeepEqual(written, got) {
			t.Fatalf("roundtrip: %#v -> %#v", written, got)
		}
	}
	if nils.Seq != 1 {
		t.Fatalf("rolled back sequence: %d", nils.Seq)
	}
	if _, err = s.Put(ctx, "p", "main", Memory{ID: "different", Key: "nil"}); !errors.Is(err, ErrMemoryIdentity) {
		t.Fatalf("key identity changed: %v", err)
	}
	tx, err = s.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	write, err := s.PutTx(ctx, tx, "p", "main", Memory{Key: "committed", Source: "source-without-event"})
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := lookup(t, s, ctx, "main", "committed"); got.ID != write.ID || got.Source != "source-without-event" {
		t.Fatalf("commit: %#v", got)
	}
}

func TestConcurrentForkAndWrite(t *testing.T) {
	s, ctx := testStore(t)
	put(t, s, ctx, "main", Memory{Key: "value", Text: "old"})
	for i := 0; i < 12; i++ {
		branch := fmt.Sprintf("fork-%02d", i)
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		var child Branch
		var written Memory
		var forkErr, writeErr error
		go func() { defer wg.Done(); <-start; child, forkErr = s.Fork(ctx, "p", "main", branch, "") }()
		go func() {
			defer wg.Done()
			<-start
			written, writeErr = s.Put(ctx, "p", "main", Memory{Key: "value", Text: fmt.Sprint(i)})
		}()
		close(start)
		wg.Wait()
		if forkErr != nil || writeErr != nil {
			t.Fatalf("fork %v, write %v", forkErr, writeErr)
		}
		visible := lookup(t, s, ctx, branch, "value")
		if (visible.Seq == written.Seq) != (written.Seq <= child.ForkSeq) {
			t.Fatalf("fork/write race: branch %#v write %#v visible %#v", child, written, visible)
		}
	}
}

func TestDurablePostingsUseOnlyText(t *testing.T) {
	s, ctx := testStore(t)
	m := put(t, s, ctx, "main", Memory{Key: "notindexed", Kind: "notindexed", Text: "RefreshToken expired_token TS2345", Symbols: []string{"notindexed"}, Files: map[string]string{"notindexed.go": strings.Repeat("0", 64)}})
	var length int
	if err := s.DB.QueryRowContext(ctx, `SELECT document_length FROM memory_versions WHERE project_id='p' AND seq=$1`, m.Seq).Scan(&length); err != nil {
		t.Fatal(err)
	}
	if length != len(search.Tokenize(m.Text)) {
		t.Fatalf("length=%d", length)
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT term,frequency FROM memory_postings WHERE project_id='p' AND seq=$1`, m.Seq)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for rows.Next() {
		var term string
		var frequency int
		if err = rows.Scan(&term, &frequency); err != nil {
			t.Fatal(err)
		}
		got[term] = frequency
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	want := map[string]int{}
	for _, term := range search.Tokenize(m.Text) {
		want[term]++
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("postings %#v want %#v", got, want)
	}
}

func TestValidateMemory(t *testing.T) {
	for _, m := range []Memory{
		{Key: ""}, {Key: "key", Text: "\x00"}, {Key: "key", Files: map[string]string{"../a": "x"}},
		{Key: "key", Files: map[string]string{"a": "bad"}}, {Key: "key", Files: map[string]string{"a/../b": strings.Repeat("0", 64)}},
		{Key: "key", Files: map[string]string{"/absolute": strings.Repeat("0", 64)}},
	} {
		if err := validateMemory(m); err == nil {
			t.Fatalf("accepted %#v", m)
		}
	}
	if err := validateMemory(Memory{Key: "key"}); err != nil {
		t.Fatal(err)
	}
}

func TestPublicJSON(t *testing.T) {
	raw, err := json.Marshal(struct {
		Branch     Branch     `json:"branch"`
		Candidates Candidates `json:"candidates"`
	}{})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"fork_seq", "head_seq", "total_length", "documents", "df", "partial"} {
		if !strings.Contains(string(raw), `"`+key+`"`) {
			t.Fatalf("missing %s: %s", key, raw)
		}
	}
}

func TestConcurrentMergeAndParentWrite(t *testing.T) {
	s, ctx := testStore(t)
	for i := 0; i < 8; i++ {
		key := fmt.Sprintf("key-%d", i)
		branch := fmt.Sprintf("merge-%d", i)
		put(t, s, ctx, "main", Memory{Key: key, Text: "base", Verified: true})
		fork(t, s, ctx, "main", branch)
		put(t, s, ctx, branch, Memory{Key: key, Text: "child", Verified: true})
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		var conflicts []string
		var mergeErr, writeErr error
		go func() { defer wg.Done(); <-start; conflicts, mergeErr = s.Merge(ctx, "p", branch) }()
		go func() {
			defer wg.Done()
			<-start
			_, writeErr = s.Put(ctx, "p", "main", Memory{Key: key, Text: "parent", Verified: true})
		}()
		close(start)
		wg.Wait()
		if mergeErr != nil || writeErr != nil {
			t.Fatalf("merge=%v write=%v", mergeErr, writeErr)
		}
		if len(conflicts) > 0 && !reflect.DeepEqual(conflicts, []string{key}) {
			t.Fatalf("conflicts: %#v", conflicts)
		}
		if got := lookup(t, s, ctx, "main", key); got.Text != "parent" {
			t.Fatalf("lost parent write: %#v", got)
		}
	}
}

func TestLineageAfterAncestorMerge(t *testing.T) {
	s, ctx := testStore(t)
	base := put(t, s, ctx, "main", Memory{Key: "global", Text: "base", Verified: true})
	fork(t, s, ctx, "main", "parent")
	original := put(t, s, ctx, "parent", Memory{Key: "local", Text: "before nested fork", Verified: true})
	fork(t, s, ctx, "parent", "nested")
	put(t, s, ctx, "parent", Memory{Key: "local", Text: "after nested fork", Verified: true})
	if conflicts, err := s.Merge(ctx, "p", "nested"); err != nil || len(conflicts) != 0 {
		t.Fatalf("nested merge: %#v %v", conflicts, err)
	}
	if conflicts, err := s.Merge(ctx, "p", "parent"); err != nil || len(conflicts) != 0 {
		t.Fatalf("parent merge: %#v %v", conflicts, err)
	}
	put(t, s, ctx, "main", Memory{Key: "global", Text: "new global", Verified: true})
	if got := lookup(t, s, ctx, "nested", "local"); got.Seq != original.Seq {
		t.Fatalf("parent merge changed nested snapshot: %#v", got)
	}
	if got := lookup(t, s, ctx, "nested", "global"); got.Seq != base.Seq {
		t.Fatalf("ancestor merge changed root cutoff: %#v", got)
	}
	if got := lookup(t, s, ctx, "main", "local"); got.Text != "after nested fork" {
		t.Fatalf("latest parent not promoted: %#v", got)
	}
}

func TestPutTxAfterForeignKeyEventInsert(t *testing.T) {
	s, ctx := testStore(t)
	if _, err := s.DB.ExecContext(ctx, `CREATE TABLE test_events(id text PRIMARY KEY,project_id text NOT NULL REFERENCES projects(id))`); err != nil {
		t.Fatal(err)
	}
	first, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback()
	second, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Rollback()
	for i, tx := range []*sql.Tx{first, second} {
		if _, err = tx.ExecContext(ctx, `INSERT INTO test_events(id,project_id) VALUES($1,'p')`, fmt.Sprint(i)); err != nil {
			t.Fatal(err)
		}
	}
	results := make(chan error, 2)
	for i, tx := range []*sql.Tx{first, second} {
		go func(i int, tx *sql.Tx) {
			_, err := s.PutTx(ctx, tx, "p", "main", Memory{Key: fmt.Sprintf("event-%d", i), Source: fmt.Sprint(i)})
			if err != nil {
				tx.Rollback()
				results <- err
				return
			}
			results <- tx.Commit()
		}(i, tx)
	}
	for i := 0; i < 2; i++ {
		if err = <-results; err != nil {
			t.Fatalf("event transaction: %v", err)
		}
	}
	for i := 0; i < 2; i++ {
		if got := lookup(t, s, ctx, "main", fmt.Sprintf("event-%d", i)); got.Source != fmt.Sprint(i) {
			t.Fatalf("event source: %#v", got)
		}
	}
}
