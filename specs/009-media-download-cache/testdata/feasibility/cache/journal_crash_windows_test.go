package cache

import (
	"bufio"
	"context"
	"database/sql"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const journalChildEnv = "WA_CACHE_JOURNAL_CRASH_CHILD"

func TestWindowsSQLiteFillAndRemovalCrashMatrix(t *testing.T) {
	for _, step := range []string{"fill-reserved", "fill-unowned", "fill-staged", "fill-verified", "fill-renamed", "fill-ready", "fill-removing", "fill-removed"} {
		t.Run(step, func(t *testing.T) {
			dir := fixtureRoot(t)
			killJournalChild(t, dir, step)
			db := open(t, filepath.Join(dir, "journal.db"))
			defer db.Close()
			if n, l, a := totals(t, db); n != 1 || l != 3 || a != 3 {
				t.Fatalf("charge before recovery: %d/%d/%d", n, l, a)
			}
			var state string
			if err := db.QueryRow(`SELECT state FROM objects WHERE id='new'`).Scan(&state); err != nil {
				t.Fatal(err)
			}
			stage, final := filepath.Join(dir, "stage"), filepath.Join(dir, "final")
			wantPresent := ""
			for _, path := range []string{stage, final} {
				data, err := os.ReadFile(path)
				if os.IsNotExist(err) {
					continue
				}
				if err != nil || string(data) != "new" || wantPresent != "" {
					t.Fatalf("unexpected synthetic binding: %v", err)
				}
				wantPresent = path
			}
			keep := state == "ready" || state == "reserved" && wantPresent != ""
			if !keep {
				if wantPresent != "" {
					if err := os.Remove(wantPresent); err != nil {
						t.Fatal(err)
					}
				}
				exec(t, db, `DELETE FROM objects WHERE id='new'`)
			}
			for _, path := range []string{stage, final} {
				data, err := os.ReadFile(path)
				if step == "fill-unowned" && path == stage || step == "fill-ready" && path == final {
					if err != nil || string(data) != "new" {
						t.Fatalf("preserved file: %v", err)
					}
				} else if !os.IsNotExist(err) {
					t.Fatalf("expected absence: %v", err)
				}
			}
			want := 0
			if step == "fill-unowned" || step == "fill-ready" {
				want = 1
			}
			if n, l, a := totals(t, db); n != want || l != int64(3*want) || a != l {
				t.Fatalf("charge after recovery: %d/%d/%d", n, l, a)
			}
		})
	}
}

// The child uses only a private synthetic directory. Its names and bytes are
// test identifiers, not proof that a real cache object is safe to mutate.
func TestWindowsSQLiteJournalCrashMatrix(t *testing.T) {
	for _, checkpoint := range []string{"reserved", "staged", "verified", "old-moved", "new-moved", "committed", "old-removed"} {
		t.Run(checkpoint, func(t *testing.T) {
			dir := fixtureRoot(t)
			db := open(t, filepath.Join(dir, "journal.db"))
			exec(t, db, `CREATE TABLE outcome (committed INTEGER NOT NULL)`)
			exec(t, db, `INSERT INTO outcome VALUES (0)`)
			if err := reserve(db, "old", 3, 3, true); err != nil {
				t.Fatal(err)
			}
			exec(t, db, `UPDATE objects SET state='ready', journal=1 WHERE id='old'`)
			if err := os.WriteFile(filepath.Join(dir, "final"), []byte("old"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			killJournalChild(t, dir, checkpoint)
			db = open(t, filepath.Join(dir, "journal.db"))
			if n, l, a := totals(t, db); n != 2 || l != 6 || a != 6 {
				t.Fatalf("charges after crash: %d %d %d", n, l, a)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			// Kill a second process after its first recovery namespace operation.
			killJournalChild(t, dir, "recover")
			db = open(t, filepath.Join(dir, "journal.db"))
			if n, l, a := totals(t, db); n != 2 || l != 6 || a != 6 {
				t.Fatalf("charges after interrupted recovery: %d %d %d", n, l, a)
			}
			var committed int
			if err := db.QueryRow(`SELECT committed FROM outcome`).Scan(&committed); err != nil {
				t.Fatal(err)
			}
			recoverJournalFixture(t, dir, db, false)
			want := "old"
			if committed != 0 {
				want = "new"
			}
			got, err := os.ReadFile(filepath.Join(dir, "final"))
			if err != nil || string(got) != want {
				t.Fatalf("final = %q, %v; want %s", got, err, want)
			}
			if n, l, a := totals(t, db); n != 1 || l != 3 || a != 3 {
				t.Fatalf("recovered charges: %d %d %d", n, l, a)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func killJournalChild(t *testing.T, dir, checkpoint string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := osexec.CommandContext(ctx, exe, "-test.run=^TestWindowsSQLiteJournalCrashChild$")
	cmd.Env = append(os.Environ(), journalChildEnv+"="+checkpoint)
	cmd.Dir = dir
	cmd.Stderr = os.Stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, readErr := bufio.NewReader(pipe).ReadString('\n')
	killErr := cmd.Process.Kill()
	waitErr := cmd.Wait()
	if readErr != nil || line != "checkpoint\n" || killErr != nil || waitErr == nil || ctx.Err() != nil {
		t.Fatalf("checkpoint=%q read=%v kill=%v wait=%v context=%v", line, readErr, killErr, waitErr, ctx.Err())
	}
}

func TestWindowsSQLiteJournalCrashChild(t *testing.T) {
	step := os.Getenv(journalChildEnv)
	if step == "" {
		return
	}
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	db := open(t, filepath.Join(dir, "journal.db"))
	defer db.Close()
	if step == "recover" {
		recoverJournalFixture(t, dir, db, true)
		t.Fatal("recovery checkpoint did not stop")
	}
	checkpoint := func(name string) {
		if step == name || step == "fill-"+name {
			fmt.Println("checkpoint")
			<-time.After(time.Minute)
			t.Fatal("parent did not terminate checkpoint child")
		}
	}
	if err := reserve(db, "new", 3, 3, true); err != nil {
		t.Fatal(err)
	}
	checkpoint("reserved")
	if err := os.WriteFile(filepath.Join(dir, "stage"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	checkpoint("fill-unowned")
	exec(t, db, `UPDATE objects SET state='staged', journal=1 WHERE id='new'`)
	checkpoint("staged")
	exec(t, db, `UPDATE objects SET state='verified' WHERE id='new'`)
	checkpoint("verified")
	if strings.HasPrefix(step, "fill-") {
		if err := os.Rename(filepath.Join(dir, "stage"), filepath.Join(dir, "final")); err != nil {
			t.Fatal(err)
		}
		checkpoint("fill-renamed")
		exec(t, db, `UPDATE objects SET state='ready' WHERE id='new'`)
		checkpoint("fill-ready")
		exec(t, db, `UPDATE objects SET state='removing' WHERE id='new'`)
		checkpoint("fill-removing")
		if err := os.Remove(filepath.Join(dir, "final")); err != nil {
			t.Fatal(err)
		}
		checkpoint("fill-removed")
		t.Fatal("unknown fill checkpoint")
	}
	if err := os.Rename(filepath.Join(dir, "final"), filepath.Join(dir, "rollback")); err != nil {
		t.Fatal(err)
	}
	checkpoint("old-moved")
	if err := os.Rename(filepath.Join(dir, "stage"), filepath.Join(dir, "final")); err != nil {
		t.Fatal(err)
	}
	checkpoint("new-moved")
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`UPDATE outcome SET committed=1`); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`UPDATE objects SET state=CASE id WHEN 'new' THEN 'ready' ELSE 'removing' END`); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	checkpoint("committed")
	if err := os.Remove(filepath.Join(dir, "rollback")); err != nil {
		t.Fatal(err)
	}
	checkpoint("old-removed")
	t.Fatal("unknown checkpoint")
}

func recoverJournalFixture(t *testing.T, dir string, db *sql.DB, stop bool) {
	t.Helper()
	var committed int
	if err := db.QueryRow(`SELECT committed FROM outcome`).Scan(&committed); err != nil {
		t.Fatal(err)
	}
	// Identify these synthetic files by their exact fixture bytes. This is not
	// a substitute for native handle identity and protected ownership markers.
	for _, name := range []string{"stage", "final", "rollback"} {
		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || (string(data) != "old" && string(data) != "new") {
			t.Fatalf("unrecognized fixture at %s: %v", name, err)
		}
		remove := (committed == 0 && string(data) == "new") || (committed != 0 && string(data) == "old")
		if remove {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
	}
	if stop {
		fmt.Println("checkpoint")
		<-time.After(time.Minute)
		t.Fatal("parent did not terminate recovery child")
	}
	if committed == 0 {
		rollback := filepath.Join(dir, "rollback")
		if _, err := os.Stat(rollback); err == nil {
			if _, err := os.Stat(filepath.Join(dir, "final")); !os.IsNotExist(err) {
				t.Fatalf("final conflicts with rollback: %v", err)
			}
			if err := os.Rename(rollback, filepath.Join(dir, "final")); err != nil {
				t.Fatal(err)
			}
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	removeID := "new"
	if committed != 0 {
		removeID = "old"
	}
	if _, err = tx.Exec(`DELETE FROM objects WHERE id=?`, removeID); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`UPDATE objects SET journal=0`); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
}
