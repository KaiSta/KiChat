package store

import (
	"database/sql"
	"errors"
	"time"
)

// HubDownload is one file the model store was asked to download.
//
// It is the intent, not the bytes: the bytes live in `<target>.part` and this row says
// which repo and revision they came from, what they must hash to, and how far the
// transfer got. `ETag` is the validator of the response the bytes came from, which a
// resume hands back as `If-Range` so a file replaced upstream restarts instead of being
// spliced onto the old part.
//
// `Done` is written while the transfer runs, so a crash leaves a row whose byte count is
// at worst a little behind the file on disk — which is the safe direction: the loader
// re-reads the part's real size.
type HubDownload struct {
	ID        string `json:"id"`
	Repo      string `json:"repo"`
	Revision  string `json:"revision"`
	Path      string `json:"path"`
	TargetDir string `json:"targetDir"`
	Size      int64  `json:"size"`
	Digest    string `json:"digest"`
	ETag      string `json:"etag"`
	Done      int64  `json:"done"`
	// State is the store's own vocabulary (queued, downloading, paused, failed). A row
	// is never written as done: a finished download is a file in the folder, and the
	// queue is only what is not finished.
	State     string    `json:"state"`
	Error     string    `json:"error"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// SaveHubDownload inserts or updates one queue row.
func (s *Store) SaveHubDownload(e HubDownload) error {
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now()
	}
	if e.UpdatedAt.IsZero() {
		e.UpdatedAt = e.CreatedAt
	}
	_, err := s.db.Exec(`
INSERT INTO hub_downloads (id,repo,revision,path,target_dir,size,digest,etag,done,state,error,created_at,updated_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET repo=excluded.repo,revision=excluded.revision,path=excluded.path,
  target_dir=excluded.target_dir,size=excluded.size,digest=excluded.digest,etag=excluded.etag,
  done=excluded.done,state=excluded.state,error=excluded.error,updated_at=excluded.updated_at`,
		e.ID, e.Repo, e.Revision, e.Path, e.TargetDir, e.Size, e.Digest, e.ETag,
		e.Done, e.State, e.Error, millis(e.CreatedAt), millis(e.UpdatedAt))
	return err
}

// HubDownloads returns every queue row, oldest first.
//
// The order is the order the user added them, which is also the order the queue drains
// in: `created_at` is written once and never updated, so a download that has been
// running for an hour does not move to the back.
func (s *Store) HubDownloads() ([]HubDownload, error) {
	rows, err := s.db.Query(`
SELECT id,repo,revision,path,target_dir,size,digest,etag,done,state,error,created_at,updated_at
FROM hub_downloads ORDER BY created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]HubDownload, 0, 8)
	for rows.Next() {
		var e HubDownload
		var created, updated int64
		if err := rows.Scan(&e.ID, &e.Repo, &e.Revision, &e.Path, &e.TargetDir, &e.Size,
			&e.Digest, &e.ETag, &e.Done, &e.State, &e.Error, &created, &updated); err != nil {
			return nil, err
		}
		e.CreatedAt = fromMillis(created)
		e.UpdatedAt = fromMillis(updated)
		out = append(out, e)
	}
	return out, rows.Err()
}

// DeleteHubDownload removes one queue row.
func (s *Store) DeleteHubDownload(id string) error {
	_, err := s.db.Exec(`DELETE FROM hub_downloads WHERE id=?`, id)
	return err
}

// HubFileDigest returns a remembered content hash when the file still has the same
// size and modification time. A nil or changed entry is a miss, not an error.
func (s *Store) HubFileDigest(path string, size, mtimeNS int64) (string, bool, error) {
	var digest string
	var cachedSize, cachedMtime int64
	err := s.db.QueryRow(`SELECT size, mtime_ns, digest FROM hub_file_digests WHERE path=?`, path).
		Scan(&cachedSize, &cachedMtime, &digest)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if cachedSize != size || cachedMtime != mtimeNS {
		return "", false, nil
	}
	return digest, true, nil
}

// SaveHubFileDigest remembers one verified content hash for the file on disk.
func (s *Store) SaveHubFileDigest(path string, size, mtimeNS int64, digest string) error {
	_, err := s.db.Exec(`
INSERT INTO hub_file_digests (path,size,mtime_ns,digest)
VALUES (?,?,?,?)
ON CONFLICT(path) DO UPDATE SET size=excluded.size, mtime_ns=excluded.mtime_ns, digest=excluded.digest`,
		path, size, mtimeNS, digest)
	return err
}
