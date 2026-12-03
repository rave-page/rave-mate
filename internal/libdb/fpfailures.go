package libdb

import "time"

// Fingerprint failure records: local bookkeeping for the library fingerprint sweep (libfp) so a
// file that fails deterministically is not re-fpcalc'd every pass. Keyed by path; Size+MTime are
// the file identity - a changed file is eligible again immediately. Not journaled (machine-local).

const fpFailuresSchema = `
CREATE TABLE IF NOT EXISTS fingerprint_failures (
  path         TEXT PRIMARY KEY,
  size         INTEGER NOT NULL,
  mtime_ns     INTEGER NOT NULL,
  class        TEXT NOT NULL,
  attempts     INTEGER NOT NULL,
  last_attempt INTEGER NOT NULL, -- unix ns
  next_attempt INTEGER NOT NULL  -- unix ns
);`

// FPFailure is one persisted fingerprint failure record.
type FPFailure struct {
	Path        string
	Size        int64
	MTimeNs     int64
	Class       string // normalized error text; a new class re-logs
	Attempts    int
	LastAttempt time.Time
	NextAttempt time.Time
}

// FingerprintFailures returns all failure records keyed by path.
func (d *DB) FingerprintFailures() (map[string]FPFailure, error) {
	out := map[string]FPFailure{}
	if d == nil || d.db == nil {
		return out, nil
	}
	rows, err := d.db.Query(`SELECT path, size, mtime_ns, class, attempts, last_attempt, next_attempt FROM fingerprint_failures`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var f FPFailure
		var last, next int64
		if err := rows.Scan(&f.Path, &f.Size, &f.MTimeNs, &f.Class, &f.Attempts, &last, &next); err != nil {
			return nil, err
		}
		f.LastAttempt, f.NextAttempt = time.Unix(0, last), time.Unix(0, next)
		out[f.Path] = f
	}
	return out, rows.Err()
}

// PutFingerprintFailure upserts a failure record.
func (d *DB) PutFingerprintFailure(f FPFailure) error {
	if d == nil || d.db == nil {
		return nil
	}
	_, err := d.db.Exec(`
		INSERT INTO fingerprint_failures (path, size, mtime_ns, class, attempts, last_attempt, next_attempt)
		VALUES (?,?,?,?,?,?,?)
		ON CONFLICT(path) DO UPDATE SET size=excluded.size, mtime_ns=excluded.mtime_ns, class=excluded.class,
		  attempts=excluded.attempts, last_attempt=excluded.last_attempt, next_attempt=excluded.next_attempt`,
		f.Path, f.Size, f.MTimeNs, f.Class, f.Attempts, f.LastAttempt.UnixNano(), f.NextAttempt.UnixNano())
	return err
}

// DeleteFingerprintFailure drops a path's failure record (file fingerprinted OK).
func (d *DB) DeleteFingerprintFailure(path string) error {
	if d == nil || d.db == nil {
		return nil
	}
	_, err := d.db.Exec(`DELETE FROM fingerprint_failures WHERE path=?`, path)
	return err
}
