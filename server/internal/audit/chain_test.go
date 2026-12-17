package audit_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kagent-dev/kagent/go/core/pkg/migrations"
	"github.com/pressly/goose/v3"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
	wbmigrations "github.com/thehaymaker/kagent-porcelain/server/migrations"
)

var ctx = context.Background()

// seed appends n events with every field set, and returns them.
func seed(t *testing.T, s *store.Store, n int) []store.AuditEvent {
	t.Helper()
	var out []store.AuditEvent
	for i := range n {
		e, err := s.AppendAudit(ctx, store.AuditEvent{Type: "approval.decided", ActorID: "bob", OnBehalfOfID: "carol", SessionID: "s1",
			TaskID: "t1", AppID: "app1", ApprovalID: fmt.Sprintf("apr_%d", i), Summary: fmt.Sprintf("Approved — №%d", i), Surface: "web",
			// Keys whose JSONB order differs from Go's sorted order.
			Detail: map[string]any{"zeta": 1, "a": []any{"x", map[string]any{"nested": true}}, "bb": "ü"}})
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

// tamper runs SQL as the table owner with the append-only trigger lifted,
// standing in for someone with direct database access.
func tamper(t *testing.T, s *store.Store, sql string, args ...any) {
	t.Helper()
	tx, err := s.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, q := range []string{`ALTER TABLE audit_event DISABLE TRIGGER audit_event_no_update`, sql, `ALTER TABLE audit_event ENABLE TRIGGER audit_event_no_update`} {
		a := args
		if q != sql {
			a = nil
		}
		if _, err := tx.Exec(ctx, q, a...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func verify(t *testing.T, s *store.Store, anchors ...audit.Anchor) audit.ChainReport {
	t.Helper()
	r, err := audit.VerifyChain(ctx, s, anchors...)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestChainLinksEveryInsert(t *testing.T) {
	s := testdb.New(t)
	if r := verify(t, s); !r.OK || r.Checked != 0 {
		t.Fatalf("an empty chain is valid: %+v", r)
	}
	events := seed(t, s, 5)
	if !bytes.Equal(events[0].PrevHash, audit.Genesis) {
		t.Fatal("the first event follows the genesis hash")
	}
	for i := 1; i < len(events); i++ {
		if !bytes.Equal(events[i].PrevHash, events[i-1].Hash) {
			t.Fatalf("event %d does not follow %d", i, i-1)
		}
	}
	// The Go encoding agrees with the database's.
	links, err := s.ListAuditChain(ctx, 0, 10)
	if err != nil || len(links) != 5 {
		t.Fatal(err)
	}
	for _, l := range links {
		if !bytes.Equal(audit.LinkHash(l.PrevHash, l.AuditEvent, l.DetailJSON), l.Hash) {
			t.Fatalf("Go and SQL hashes differ for %s (detail %s)", l.ID, l.DetailJSON)
		}
	}
	// A writer cannot choose its own link.
	e, err := s.AppendAudit(ctx, store.AuditEvent{Type: "x", Summary: "y", PrevHash: []byte("forged"), Hash: []byte("forged")})
	if err != nil || bytes.Equal(e.Hash, []byte("forged")) || !bytes.Equal(e.PrevHash, events[4].Hash) {
		t.Fatalf("supplied hashes must be overwritten: %v %x", err, e.PrevHash)
	}
	r := verify(t, s)
	if e.Seq != events[4].Seq+1 {
		t.Fatalf("sequence numbers are not wasted: %d after %d", e.Seq, events[4].Seq)
	}
	if !r.OK || r.Checked != 6 || r.HeadSeq != e.Seq || !bytes.Equal(r.HeadHash, e.Hash) {
		t.Fatalf("%+v", r)
	}
	listed, _ := s.ListAudit(ctx, store.AuditFilter{}, store.Page{Size: 1})
	if !bytes.Equal(listed[0].Hash, e.Hash) {
		t.Fatal("listing carries the hash")
	}
}

func TestChainDetectsTampering(t *testing.T) {
	for _, tc := range []struct{ name, set string }{
		{"id", "id = id || 'x'"},
		{"time", "time = time + interval '1 microsecond'"},
		{"type", "type = 'approval.refused'"},
		{"actor", "actor_id = 'mallory'"},
		{"on behalf of", "on_behalf_of_id = ''"},
		{"session", "session_id = 's2'"},
		{"task", "task_id = 't2'"},
		{"app", "app_id = 'app2'"},
		{"approval", "approval_id = 'apr_x'"},
		{"summary", "summary = 'Refused'"},
		{"detail", `detail = detail || '{"zeta": 2}'`},
		{"surface", "surface = 'teams'"},
		{"hash", "hash = sha256(hash)"},
		{"prev hash", "prev_hash = sha256(prev_hash)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testdb.New(t)
			events := seed(t, s, 4)
			tamper(t, s, `UPDATE audit_event SET `+tc.set+` WHERE seq = $1`, events[2].Seq)
			r := verify(t, s)
			want := events[2].Seq
			if r.OK || r.BrokenAtSeq != want || r.Checked != 2 {
				t.Fatalf("want a break at %d: %+v", want, r)
			}
		})
	}
}

func TestChainDetectsDeletionAndReordering(t *testing.T) {
	t.Run("delete a middle event", func(t *testing.T) {
		s := testdb.New(t)
		events := seed(t, s, 4)
		tamper(t, s, `DELETE FROM audit_event WHERE seq = $1`, events[1].Seq)
		if r := verify(t, s); r.OK || r.BrokenAtSeq != events[2].Seq || !strings.Contains(r.Reason, "removed") {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("delete the newest event", func(t *testing.T) {
		s := testdb.New(t)
		events := seed(t, s, 3)
		tamper(t, s, `DELETE FROM audit_event WHERE seq = $1`, events[2].Seq)
		if r := verify(t, s); r.OK || !strings.Contains(r.Reason, "newer events were removed") {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("swap two events", func(t *testing.T) {
		s := testdb.New(t)
		events := seed(t, s, 4)
		a, b := events[1].Seq, events[2].Seq
		tamper(t, s, `UPDATE audit_event SET seq = CASE seq WHEN $1::bigint THEN $2::bigint ELSE $1::bigint END + 1000000 WHERE seq IN ($1, $2)`, a, b)
		tamper(t, s, `UPDATE audit_event SET seq = seq - 1000000 WHERE seq > 1000000`)
		if r := verify(t, s); r.OK || r.BrokenAtSeq != a {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("truncate is refused", func(t *testing.T) {
		s := testdb.New(t)
		seed(t, s, 1)
		if _, err := s.Pool().Exec(ctx, `TRUNCATE audit_event`); err == nil {
			t.Fatal("truncate must be refused")
		}
	})
}

// Someone with database access rewrites a row and recomputes every hash after
// it, and the head. The chain is self-consistent again; only an anchor kept
// outside the database shows it.
func TestAnchorsDetectARewrittenChain(t *testing.T) {
	s := testdb.New(t)
	events := seed(t, s, 4)
	anchor := audit.Anchor{Seq: events[3].Seq, Hash: events[3].Hash}
	if r := verify(t, s, anchor); !r.OK {
		t.Fatalf("%+v", r)
	}
	tamper(t, s, `UPDATE audit_event SET summary = 'Refused' WHERE seq = $1`, events[1].Seq)
	tamper(t, s, `DO $$
		DECLARE r RECORD; prev BYTEA := decode(repeat('00', 32), 'hex');
		BEGIN
			FOR r IN SELECT * FROM audit_event ORDER BY seq LOOP
				UPDATE audit_event SET prev_hash = prev, hash = audit_chain_hash(prev, r.seq, r.id, r.time, r.type, r.actor_id,
					r.on_behalf_of_id, r.session_id, r.task_id, r.app_id, r.approval_id, r.summary, r.detail, r.surface)
				WHERE seq = r.seq RETURNING hash INTO prev;
				UPDATE audit_chain_head SET seq = r.seq, hash = prev;
			END LOOP;
		END $$`)
	if r := verify(t, s); !r.OK {
		t.Fatalf("a full rewrite is self-consistent without anchors: %+v", r)
	}
	if r := verify(t, s, anchor); r.OK || r.BrokenAtSeq != events[3].Seq || !strings.Contains(r.Reason, "rewritten") {
		t.Fatalf("the anchor must catch the rewrite: %+v", r)
	}
	if r := verify(t, s, audit.Anchor{Seq: 999, Hash: events[0].Hash}); r.OK || r.BrokenAtSeq != 999 {
		t.Fatalf("a missing anchored event is a break: %+v", r)
	}
}

func TestConcurrentInsertsDoNotFork(t *testing.T) {
	s := testdb.New(t)
	var wg sync.WaitGroup
	errs := make(chan error, 200)
	for w := range 20 {
		wg.Go(func() {
			for i := range 10 {
				if _, err := s.AppendAudit(ctx, store.AuditEvent{Type: "x", ActorID: fmt.Sprint(w), Summary: fmt.Sprint(i)}); err != nil {
					errs <- err
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if r := verify(t, s); !r.OK || r.Checked != 200 {
		t.Fatalf("%+v", r)
	}
}

// Migration 000008 links rows that were written before it, so the chain is
// whole from the first event; and it goes down and up again cleanly.
func TestMigrationBackfillsExistingRows(t *testing.T) {
	s := testdb.New(t)
	var schema string
	if err := s.Pool().QueryRow(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(os.Getenv(testdb.EnvVar))
	if err != nil {
		t.Fatal(err)
	}
	src := migrations.Source{Name: "workbench", Schema: schema, TrackingTable: wbmigrations.TrackingTable, FS: wbmigrations.FS, Dir: "."}
	migrate := func(fn func(context.Context, *goose.Provider) error) {
		t.Helper()
		if err := migrations.WithProvider(ctx, cfg, src, func(p *goose.Provider) error { return fn(ctx, p) }); err != nil {
			t.Fatal(err)
		}
	}
	migrate(func(ctx context.Context, p *goose.Provider) error { _, err := p.DownTo(ctx, 1); return err })
	for i := range 3 {
		if _, err := s.Pool().Exec(ctx, `INSERT INTO audit_event (id, type, summary, detail) VALUES ($1, 'x', 'before the chain', '{"b": 1, "a": 2}')`,
			fmt.Sprintf("evt_old%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	migrate(func(ctx context.Context, p *goose.Provider) error { _, err := p.Up(ctx); return err })
	// The pool's connections cached statements for the old table shape.
	s.Pool().Reset()
	if r := verify(t, s); !r.OK || r.Checked != 3 {
		t.Fatalf("backfilled chain: %+v", r)
	}
	e, err := s.AppendAudit(ctx, store.AuditEvent{Type: "x", Summary: "after"})
	if err != nil {
		t.Fatal(err)
	}
	if r := verify(t, s); !r.OK || r.Checked != 4 || r.HeadSeq != e.Seq {
		t.Fatalf("new events continue the backfilled chain: %+v", r)
	}
}
