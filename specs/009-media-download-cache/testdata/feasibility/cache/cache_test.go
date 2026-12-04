package cache

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

const (
	logicalCap = int64(1 << 30)
	allocCap   = int64(2 << 30)
	entryCap   = 1024
	maxFile    = int64(16 << 20)
)

var denied = errors.New("quota or unknown allocation")

// This is a synthetic accounting model, not a filesystem allocation oracle.
func open(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`PRAGMA journal_mode=WAL;
		CREATE TABLE IF NOT EXISTS objects (id TEXT PRIMARY KEY, state TEXT NOT NULL,
		 logical INTEGER NOT NULL, allocation INTEGER NOT NULL, journal INTEGER NOT NULL DEFAULT 0)`)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func reserve(db *sql.DB, id string, logical, allocation int64, known bool) error {
	if !known || logical < 0 || allocation < 0 {
		return denied
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var count int
	var l, a int64
	if err = tx.QueryRow(`SELECT count(*), coalesce(sum(logical),0), coalesce(sum(allocation),0) FROM objects`).Scan(&count, &l, &a); err != nil {
		return err
	}
	if count >= entryCap || logical > logicalCap-l || allocation > allocCap-a {
		return denied
	}
	if _, err = tx.Exec(`INSERT INTO objects(id,state,logical,allocation) VALUES(?, 'reserved', ?, ?)`, id, logical, allocation); err != nil {
		return err
	}
	return tx.Commit()
}

func exec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

func totals(t *testing.T, db *sql.DB) (int, int64, int64) {
	t.Helper()
	var n int
	var l, a int64
	if err := db.QueryRow(`SELECT count(*),coalesce(sum(logical),0),coalesce(sum(allocation),0) FROM objects`).Scan(&n, &l, &a); err != nil {
		t.Fatal(err)
	}
	return n, l, a
}

func TestTransactionalQuotaBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name                            string
		count                           int
		logical, allocation, addL, addA int64
		want                            bool
	}{
		{"count-under", 1022, 0, 0, 1, 1, true}, {"count-exact", 1023, 0, 0, 1, 1, true}, {"count-over", 1024, 0, 0, 1, 1, false},
		{"logical-under", 1, logicalCap - 2, 0, 1, 1, true}, {"logical-exact", 1, logicalCap - 1, 0, 1, 1, true}, {"logical-over", 1, logicalCap, 0, 1, 1, false},
		{"allocation-under", 1, 0, allocCap - 2, 1, 1, true}, {"allocation-exact", 1, 0, allocCap - 1, 1, 1, true}, {"allocation-over", 1, 0, allocCap, 1, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := open(t, filepath.Join(t.TempDir(), "quota.db"))
			defer db.Close()
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < tc.count; i++ {
				l, a := int64(0), int64(0)
				if i == 0 {
					l, a = tc.logical, tc.allocation
				}
				if _, err := tx.Exec(`INSERT INTO objects VALUES(?, 'ready', ?, ?, 0)`, fmt.Sprint(i), l, a); err != nil {
					t.Fatal(err)
				}
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			n, l, a := totals(t, db)
			err = reserve(db, "new", tc.addL, tc.addA, true)
			if (err == nil) != tc.want {
				t.Fatalf("reserve: %v", err)
			}
			n2, l2, a2 := totals(t, db)
			if tc.want {
				n++
				l += tc.addL
				a += tc.addA
			}
			if n2 != n || l2 != l || a2 != a {
				t.Fatalf("accounting: %d %d %d", n2, l2, a2)
			}
			if err := reserve(db, "unknown", 1, 1, false); !errors.Is(err, denied) {
				t.Fatalf("unknown allocation: %v", err)
			}
		})
	}
}

func TestRestartPendingAndReplacementAccounting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	db := open(t, path)
	if err := reserve(db, "old", 100, 150, true); err != nil {
		t.Fatal(err)
	}
	exec(t, db, `UPDATE objects SET state='ready', journal=1 WHERE id='old'`)
	if err := reserve(db, "new", 200, 300, true); err != nil {
		t.Fatal(err)
	}
	exec(t, db, `UPDATE objects SET state='verified', journal=1 WHERE id='new'`)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = open(t, path)
	if n, l, a := totals(t, db); n != 2 || l != 300 || a != 450 {
		t.Fatalf("restart lost charges: %d %d %d", n, l, a)
	}
	// An interrupted recovery transaction must not release either charge.
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`DELETE FROM objects WHERE id='new'`); err != nil {
		t.Fatal(err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db = open(t, path)
	defer db.Close()
	if n, l, a := totals(t, db); n != 2 || l != 300 || a != 450 {
		t.Fatalf("rollback lost charges: %d %d %d", n, l, a)
	}
	// Confirmed removal of the new object permits atomic rollback completion.
	tx, err = db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`DELETE FROM objects WHERE id='new'`); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`UPDATE objects SET journal=0 WHERE id='old'`); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if n, l, a := totals(t, db); n != 1 || l != 100 || a != 150 {
		t.Fatalf("rollback outcome: %d %d %d", n, l, a)
	}
}

func TestAbsenceOnlyAndBoundedProgress(t *testing.T) {
	db := open(t, filepath.Join(t.TempDir(), "sweep.db"))
	defer db.Close()
	for i := 0; i < 19; i++ {
		if err := reserve(db, fmt.Sprintf("%02d", i), 1, 1, true); err != nil {
			t.Fatal(err)
		}
	}
	exec(t, db, `UPDATE objects SET state='ready'`)
	exec(t, db, `UPDATE objects SET journal=1 WHERE id='01'`)
	// Synthetic classifier: absent, journalled absent, inaccessible, and present.
	class := func(id string) string {
		switch id {
		case "00", "01":
			return "absent"
		case "02":
			return "unknown"
		default:
			return "present"
		}
	}
	cursor := ""
	visited := 0
	for batch := 0; batch < 3; batch++ {
		rows, err := db.Query(`SELECT id,journal FROM objects WHERE id>? ORDER BY id LIMIT 16`, cursor)
		if err != nil {
			t.Fatal(err)
		}
		type row struct {
			id      string
			journal int
		}
		var items []row
		for rows.Next() {
			var r row
			if err = rows.Scan(&r.id, &r.journal); err != nil {
				t.Fatal(err)
			}
			items = append(items, r)
		}
		if err = rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		var used int64
		for _, r := range items {
			// Every present entry models a maximum-size verification read.
			cost := int64(0)
			if class(r.id) == "present" {
				cost = maxFile
			}
			if used+cost > maxFile {
				break
			}
			used += cost
			cursor = r.id
			visited++
			if class(r.id) == "absent" && r.journal == 0 {
				exec(t, db, `DELETE FROM objects WHERE id=?`, r.id)
			}
		}
	}
	if visited != 6 || cursor != "05" {
		t.Fatalf("bounded progress: visited=%d cursor=%s", visited, cursor)
	}
	if n, _, _ := totals(t, db); n != 18 {
		t.Fatalf("unexpected deletion count: %d", n)
	}
}

func TestRecoveryBudgetModel(t *testing.T) {
	for _, tc := range []struct {
		name    string
		sizes   []int64
		elapsed time.Duration
		ok      bool
	}{
		{"exact", []int64{maxFile, maxFile}, 9 * time.Second, true},
		{"over-bytes", []int64{maxFile, maxFile + 1}, 9 * time.Second, false},
		{"deadline", []int64{1}, 10 * time.Second, false},
		{"too-many-objects", []int64{1, 1, 1}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var used int64
			ok := len(tc.sizes) <= 2
			for _, size := range tc.sizes {
				if !ok || tc.elapsed >= 10*time.Second || size < 0 || size > 2*maxFile-used {
					ok = false
					break
				}
				used += size
			}
			if ok != tc.ok {
				t.Fatalf("ok=%v bytes=%d", ok, used)
			}
		})
	}
}

func TestCommittedReplacementRetainsRollbackCharge(t *testing.T) {
	path := filepath.Join(t.TempDir(), "replacement.db")
	db := open(t, path)
	if err := reserve(db, "old", 100, 150, true); err != nil {
		t.Fatal(err)
	}
	if err := reserve(db, "new", 200, 300, true); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`UPDATE objects SET state='removing', journal=1 WHERE id='old'`); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`UPDATE objects SET state='ready', journal=1 WHERE id='new'`); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db = open(t, path)
	defer db.Close()
	var state string
	if err := db.QueryRow(`SELECT state FROM objects WHERE id='new'`).Scan(&state); err != nil || state != "ready" {
		t.Fatalf("committed outcome: %q %v", state, err)
	}
	if n, l, a := totals(t, db); n != 2 || l != 300 || a != 450 {
		t.Fatalf("rollback charge lost: %d %d %d", n, l, a)
	}
	exec(t, db, `DELETE FROM objects WHERE id='old'`)
	if n, l, a := totals(t, db); n != 1 || l != 200 || a != 300 {
		t.Fatalf("post-removal: %d %d %d", n, l, a)
	}
}

func TestFreeSpaceAdmissionModel(t *testing.T) {
	const margin = int64(512<<20) + (1 << 20)
	remaining := int64(16 << 20)
	for _, delta := range []int64{-1, 0, 1} {
		free := margin + remaining + delta
		allowed := free >= margin && remaining <= free-margin
		if allowed != (delta >= 0) {
			t.Fatalf("delta %d: allowed=%v", delta, allowed)
		}
	}
}
