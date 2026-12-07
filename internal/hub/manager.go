package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	rt "kichat/internal/runtime"
	"kichat/internal/store"
)

const (
	// partSuffix is what a download in progress is called. The final name never exists
	// half-written, so a folder scan (which matches `.gguf`) cannot list a partial file
	// as a model — and a model that fails to load because its weights are missing is a
	// bug report nobody can read.
	partSuffix = ".part"
	// copyBuffer is one read from the body. 128 KiB is large enough that a 20 GB file is
	// a few hundred thousand writes rather than millions, and small enough that a pause
	// takes effect promptly.
	copyBuffer = 128 << 10
	// persistEvery bounds how often the row's byte count is written. A crash loses at
	// most this much progress, and the loader re-reads the part's real size anyway, so
	// this is about keeping the database out of the copy loop rather than about accuracy.
	persistEvery = time.Second
)

// State is what one download is doing.
type State string

const (
	// StateQueued is waiting for the one download slot.
	StateQueued State = "queued"
	// StateDownloading holds the slot and is transferring bytes.
	StateDownloading State = "downloading"
	// StatePaused is stopped with its bytes kept: the user paused it, the connection
	// dropped, the disk filled, or the app closed while it ran.
	StatePaused State = "paused"
	// StateFailed is a download that cannot be retried as it stands: a digest mismatch,
	// a missing file, a repository the account may not read.
	StateFailed State = "failed"
	// StateDone is a file in the folder. It is never written to the database — the
	// queue is what is *not* finished — and it stays in memory for the session so the
	// window can say a download it was watching is over.
	StateDone State = "done"
	// StateCancelled is only ever the *answer* to a Cancel call, never a state an item
	// holds: by the time the caller reads it the item and its row are gone. It exists so
	// the returned snapshot does not claim the download is still running.
	StateCancelled State = "cancelled"
)

// DownloadRequest is one file to fetch.
type DownloadRequest struct {
	Repo     string
	Revision string
	Path     string
	// TargetDir is the folder the `<org>/<repo>/` directory is created under.
	TargetDir string
	// Size and Digest come from the tree listing. Both are optional; a download without
	// them still lands, it just cannot be verified. `Size` is expected to be the real
	// object size, which for an LFS file is `lfs.size` and not the pointer's.
	Size   int64
	Digest string
}

// Status is one row as the window reads it.
type Status struct {
	ID        string `json:"id"`
	Repo      string `json:"repo"`
	Revision  string `json:"revision"`
	Path      string `json:"path"`
	TargetDir string `json:"targetDir"`
	Target    string `json:"target"`
	Size      int64  `json:"size"`
	Done      int64  `json:"done"`
	Digest    string `json:"digest"`
	State     State  `json:"state"`
	Error     string `json:"error,omitempty"`
}

// Store is the queue's memory across restarts. A nil Store is allowed and means the queue
// lives only as long as the process, which is what the tests use when persistence is not
// the question.
type Store interface {
	SaveHubDownload(store.HubDownload) error
	HubDownloads() ([]store.HubDownload, error)
	DeleteHubDownload(id string) error
}

type stopKind int

const (
	stopNone stopKind = iota
	stopPause
	stopCancel
)

type item struct {
	id     string
	req    DownloadRequest
	url    string
	target string
	size   int64
	etag   string
	done   int64
	state  State
	err    string

	ctx      context.Context
	cancel   context.CancelFunc
	stopped  chan struct{}
	stopping stopKind

	// savedAt is when the row was last written, guarded by the manager's mutex.
	savedAt time.Time
}

// Manager owns the queue: one download at a time, the rest waiting, and every state
// change surviving a restart.
type Manager struct {
	client *Client
	rows   Store

	mu      sync.Mutex
	items   map[string]*item
	order   []string
	active  string
	closed  bool
	persist error

	base context.Context
	stop context.CancelFunc
	wg   sync.WaitGroup
}

// NewManager builds the queue and reads back whatever the last session left.
//
// Every unfinished row comes back **paused**, including one that was queued or was
// downloading when the app closed. Starting a 20 GB download because the app was
// launched is not a decision this app makes on the user's behalf; continuing one they
// queued is a click away, and the bytes are already on disk.
func NewManager(client *Client, rows Store) *Manager {
	m := &Manager{client: client, rows: rows, items: map[string]*item{}}
	m.base, m.stop = context.WithCancel(context.Background())
	if rows == nil {
		return m
	}
	saved, err := rows.HubDownloads()
	if err != nil {
		m.persist = err
		return m
	}
	for _, row := range saved {
		it := &item{
			id:    row.ID,
			req:   DownloadRequest{Repo: row.Repo, Revision: row.Revision, Path: row.Path, TargetDir: row.TargetDir, Size: row.Size, Digest: row.Digest},
			size:  row.Size,
			etag:  row.ETag,
			done:  row.Done,
			state: loadedState(row.State),
			err:   row.Error,
		}
		target, targetErr := TargetPath(row.TargetDir, row.Repo, row.Path)
		if targetErr != nil {
			// A row whose folder no longer names a usable path is a failure with a
			// reason, not a row that looks ready and fails at the first write.
			it.state = StateFailed
			it.err = targetErr.Error()
		} else {
			it.target = target
		}
		it.url = client.ResolveURL(row.Repo, row.Revision, row.Path)
		m.items[it.id] = it
		m.order = append(m.order, it.id)
	}
	return m
}

// loadedState maps a stored state onto the one a fresh session may hold. Only a failure
// is carried over as itself: it has an error worth showing, and it is not waiting to run.
func loadedState(state string) State {
	if State(state) == StateFailed {
		return StateFailed
	}
	return StatePaused
}

// Add queues one file and starts it when the slot is free.
//
// It is idempotent by file: the id is the repository and path, so asking twice for the
// same file returns the row that already exists instead of a second 20 GB download
// beside it. A *finished* row is matched by what it holds, not only by that name: a
// different revision, folder or digest is fetched again over the old file (see
// superseded).
func (m *Manager) Add(req DownloadRequest) (Status, error) {
	req.Repo = strings.TrimSpace(req.Repo)
	req.Path = strings.TrimSpace(req.Path)
	req.TargetDir = strings.TrimSpace(req.TargetDir)
	req.Revision = strings.TrimSpace(req.Revision)
	if req.Revision == "" {
		req.Revision = "main"
	}
	target, err := TargetPath(req.TargetDir, req.Repo, req.Path)
	if err != nil {
		return Status{}, err
	}
	if req.Digest != "" {
		// The tree only ever writes `sha256:<hex>`. Treating anything else as "no digest"
		// would quietly switch verification off, which is the one thing a digest is for.
		if _, ok := sha256Of(req.Digest); !ok {
			return Status{}, fmt.Errorf("hub: %q is not a sha256 digest", req.Digest)
		}
	}

	id := DownloadID(req.Repo, req.Path)
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return Status{}, ErrClosed
	}
	it, ok := m.items[id]
	if ok && !superseded(it, req, target) {
		status := it.status()
		m.mu.Unlock()
		return status, nil
	}
	if !ok {
		it = &item{id: id}
		m.items[id] = it
		m.order = append(m.order, id)
	}
	// The row takes on the new request: the old bytes are either gone from the queue's
	// point of view (never downloaded), or still on disk as the finished file, which stays
	// there until the new part is verified and replaces it.
	it.req = req
	it.url = m.client.ResolveURL(req.Repo, req.Revision, req.Path)
	it.target = target
	it.size = req.Size
	it.etag = ""
	it.done = 0
	it.err = ""
	it.state = StateQueued
	m.persistLocked(it)
	next := m.pumpLocked()
	status := it.status()
	m.mu.Unlock()
	if next != nil {
		go m.run(next)
	}
	return status, nil
}

// superseded reports whether a finished row no longer stands for the file a request asks
// for, so it has to be fetched again.
//
// Only a finished row can be superseded. A queued, running or paused one is the same
// download still in progress, and a second request for it is a double click or a retried
// call — restarting it would throw away the bytes it already has.
//
// A finished row stands for the exact bytes it verified, and `main` moves: a model
// re-uploaded upstream keeps its path and gets a new digest, and a caller asking for a tag
// or a commit names different bytes at the same path. Returning the finished row there
// would tell the window that a file nobody downloaded is ready. A request carrying no
// digest makes no claim about the content, so it is answered as it stands: re-fetching a
// verified 20 GB file on suspicion is worse than keeping it.
func superseded(it *item, req DownloadRequest, target string) bool {
	if it.state != StateDone {
		return false
	}
	if it.req.Revision != req.Revision || it.target != target {
		return true
	}
	if req.Digest == "" {
		return false
	}
	return !strings.EqualFold(it.req.Digest, req.Digest)
}

// splitSet is the shard set a download belongs to, read from its name.
type splitSet struct {
	prefix string
	dir    string
	count  int
}

// setOf reads the split set a request belongs to, and false for a file that is not a
// shard — which is every download the queue had before split sets existed, so every rule
// below leaves an ordinary file alone.
func setOf(req DownloadRequest) (splitSet, bool) {
	prefix, _, count, ok := rt.SplitShard(path.Base(req.Path))
	if !ok {
		return splitSet{}, false
	}
	return splitSet{prefix: prefix, dir: path.Dir(req.Path), count: count}, true
}

// DownloadID is the queue's key for one file: the repository and its path.
//
// A revision is not part of it. Two revisions of one file would write to the same local
// path, and a queue that let both in would have one overwrite the other's bytes.
func DownloadID(repo, path string) string { return repo + ":" + path }

// Resume continues a paused or failed download from the bytes on disk.
//
// A split set resumes together: a resumed shard 2 whose shard 1 is still paused would
// fetch a file the model cannot load, so every unfinished member of the set is queued and
// they drain in order through the one slot.
func (m *Manager) Resume(id string) (Status, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return Status{}, ErrClosed
	}
	it := m.items[id]
	if it == nil {
		m.mu.Unlock()
		return Status{}, ErrUnknownDownload
	}
	resumed := false
	for _, member := range m.setMembersLocked(it) {
		if member.state != StatePaused && member.state != StateFailed {
			continue
		}
		member.state = StateQueued
		member.err = ""
		member.stopping = stopNone
		m.persistLocked(member)
		resumed = true
	}
	if !resumed {
		status := it.status()
		m.mu.Unlock()
		return status, nil
	}
	next := m.pumpLocked()
	status := it.status()
	m.mu.Unlock()
	if next != nil {
		go m.run(next)
	}
	return status, nil
}

// Pause stops a download and keeps what it has.
//
// A split set pauses as one install: the running shard stops and the queued shards are
// marked paused, because pausing one file of a 35 GB set while the next starts is a pause
// that downloads.
//
// It returns once the transfer has really stopped, so the caller's next read of the
// queue is the answer rather than a guess: the state after this call is `paused`, and
// the part file holds every byte that was written.
func (m *Manager) Pause(id string) (Status, error) {
	for {
		m.mu.Lock()
		it := m.items[id]
		if it == nil {
			m.mu.Unlock()
			return Status{}, ErrUnknownDownload
		}
		var running *item
		for _, member := range m.setMembersLocked(it) {
			switch member.state {
			case StateQueued:
				member.state = StatePaused
				m.persistLocked(member)
			case StateDownloading:
				member.stopping = stopPause
				running = member
			}
		}
		status := it.status()
		if running == nil {
			m.mu.Unlock()
			return status, nil
		}
		// pumpLocked sets both before it marks the state, so a downloading item has them.
		cancel, stopped := running.cancel, running.stopped
		m.mu.Unlock()
		cancel()
		<-stopped
		// Round again: a resume on another row between the halves would have queued a
		// shard, and the set is paused when this returns, not when the first pass ran.
	}
}

// Cancel removes a download and everything it wrote.
//
// This is the one that deletes bytes: the part file goes, and so does the row. Pause is
// the one that keeps them, and the two are separate calls because they are separate
// intentions — "not now" and "not at all".
//
// A split set cancels as one install, and that includes the shards already finished: a
// 35 GB set is one model, the folder scan hides it until every file is there, so a
// finished shard left behind is tens of gigabytes nobody can see or use (§13.1).
func (m *Manager) Cancel(id string) (Status, error) {
	m.mu.Lock()
	it := m.items[id]
	if it == nil {
		m.mu.Unlock()
		return Status{}, ErrUnknownDownload
	}
	members := m.setMembersLocked(it)
	var active *item
	for _, member := range members {
		member.stopping = stopCancel
		if member.state == StateDownloading {
			active = member
		}
	}
	status := it.status()
	var cancel func()
	var stopped chan struct{}
	if active != nil {
		cancel, stopped = active.cancel, active.stopped
	}
	m.mu.Unlock()

	if cancel != nil {
		cancel()
		<-stopped
	}
	if err := removeSet(members); err != nil {
		return status, err
	}

	m.mu.Lock()
	for _, member := range members {
		m.forgetLocked(member)
	}
	m.mu.Unlock()
	status.State = StateCancelled
	return status, nil
}

// setMembersLocked is the downloads that are one install with it: the same repository,
// the same folder and the same `-NNNNN-of-MMMMM` set. The index is deliberately not part
// of the comparison — that is what tells two shards of one set apart. It is the item alone
// for an ordinary file, so Pause, Resume and Cancel read the same either way.
func (m *Manager) setMembersLocked(it *item) []*item {
	set, ok := setOf(it.req)
	if !ok {
		return []*item{it}
	}
	members := make([]*item, 0, set.count)
	for _, id := range m.order {
		member := m.items[id]
		if member == nil {
			continue
		}
		other, ok := setOf(member.req)
		if !ok || member.req.Repo != it.req.Repo ||
			other.prefix != set.prefix || other.dir != set.dir || other.count != set.count {
			continue
		}
		members = append(members, member)
	}
	// it is in m.order and matches itself, so the list is never empty.
	return members
}

// removeSet deletes every file the set occupies: each member's part, and — for a split
// set — every shard by name, finished or not.
//
// The names are rebuilt from the prefix rather than taken from the members, because a
// finished shard has no member left after a restart: its row was deleted when it verified,
// and only the file on disk remembers it.
func removeSet(members []*item) error {
	var firstErr error
	keep := func(err error) {
		if err != nil && !errors.Is(err, fs.ErrNotExist) && firstErr == nil {
			firstErr = err
		}
	}
	for _, member := range members {
		if member.target != "" {
			keep(os.Remove(partPath(member.target)))
		}
	}
	if len(members) == 0 || members[0].target == "" {
		return firstErr
	}
	set, ok := setOf(members[0].req)
	if !ok {
		return firstErr
	}
	dir := filepath.Dir(members[0].target)
	for i := 1; i <= set.count; i++ {
		shard := filepath.Join(dir, rt.ShardName(set.prefix, i, set.count))
		keep(os.Remove(shard))
		keep(os.Remove(partPath(shard)))
	}
	return firstErr
}

// Statuses is the whole queue in the order it was added, active first only by state.
//
// A done row stays in the list for the session so a window that was watching it can say
// it finished; nothing writes it anywhere, because a finished download is a file in the
// folder and the queue is what is not finished.
func (m *Manager) Statuses() []Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Status, 0, len(m.order))
	for _, id := range m.order {
		if it := m.items[id]; it != nil {
			out = append(out, it.status())
		}
	}
	return out
}

// PersistError is the last failure to write the queue to the database, nil when the last
// write worked.
//
// It is kept rather than returned from every state change: a database that has gone away
// must not kill a download in progress, but it must not be silent either — the window
// reads this and says the queue will not survive a restart.
func (m *Manager) PersistError() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.persist
}

// Close stops the queue and waits for the transfer goroutine to finish.
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.stop()
	m.mu.Lock()
	for _, it := range m.items {
		if it.cancel != nil {
			it.cancel()
		}
	}
	m.mu.Unlock()
	m.wg.Wait()
}

// ErrUnknownDownload is the answer to a pause, resume or cancel of an id that is gone.
var ErrUnknownDownload = errors.New("hub: no such download")

// ErrClosed is the answer to queueing work on a manager that has been closed. It is a
// programming error rather than a user-visible one: the app builds one queue and keeps it.
var ErrClosed = errors.New("hub: the queue is closed")

// --- the queue's machinery -------------------------------------------------

// pumpLocked starts the next queued item when the slot is free, and returns it for the
// caller to run outside the lock. It also allocates the item's context, so a pause that
// arrives before the goroutine is scheduled has something to cancel.
func (m *Manager) pumpLocked() *item {
	if m.closed || m.active != "" {
		return nil
	}
	for _, id := range m.order {
		it := m.items[id]
		if it == nil || it.state != StateQueued {
			continue
		}
		it.ctx, it.cancel = context.WithCancel(m.base)
		it.stopped = make(chan struct{})
		it.stopping = stopNone
		it.state = StateDownloading
		it.err = ""
		m.active = id
		m.wg.Add(1)
		m.persistLocked(it)
		return it
	}
	return nil
}

func (m *Manager) run(it *item) {
	defer m.wg.Done()
	defer close(it.stopped)
	err := m.transfer(it)
	m.finish(it, err)
}

// finish records how the transfer ended and gives the slot to the next queued file.
func (m *Manager) finish(it *item, err error) {
	m.mu.Lock()
	defer func() {
		next := m.pumpLocked()
		m.mu.Unlock()
		if next != nil {
			go m.run(next)
		}
	}()
	if m.active == it.id {
		m.active = ""
	}
	if it.stopping == stopCancel {
		// Cancel removes the item itself, once this goroutine has stopped writing.
		return
	}
	switch {
	case err == nil:
		it.state = StateDone
		it.err = ""
		if m.rows != nil {
			if del := m.rows.DeleteHubDownload(it.id); del != nil {
				m.persist = del
			}
		}
	case errors.Is(err, context.Canceled):
		it.state = StatePaused
		it.err = ""
		m.persistLocked(it)
	case isFatal(err):
		it.state = StateFailed
		it.err = err.Error()
		m.persistLocked(it)
	default:
		// A dropped connection, a full disk, a 5xx: paused with the reason shown, because
		// every one of those is worth continuing from rather than starting over.
		it.state = StatePaused
		it.err = err.Error()
		m.persistLocked(it)
	}
}

// persistLocked writes the row. A failure is kept for PersistError rather than returned:
// no signature in this file can carry it without turning a working download into a
// failed call.
func (m *Manager) persistLocked(it *item) {
	if m.rows == nil || it.state == StateDone {
		return
	}
	row := store.HubDownload{
		ID:        it.id,
		Repo:      it.req.Repo,
		Revision:  it.req.Revision,
		Path:      it.req.Path,
		TargetDir: it.req.TargetDir,
		Size:      m.sizeLocked(it),
		Digest:    it.req.Digest,
		ETag:      it.etag,
		Done:      it.done,
		State:     string(it.state),
		Error:     it.err,
	}
	if err := m.rows.SaveHubDownload(row); err != nil {
		m.persist = err
		return
	}
	m.persist = nil
	it.savedAt = time.Now()
}

// forgetLocked drops one item from memory and from the database.
func (m *Manager) forgetLocked(it *item) {
	if it.cancel != nil {
		it.cancel()
	}
	delete(m.items, it.id)
	kept := m.order[:0]
	for _, id := range m.order {
		if id != it.id {
			kept = append(kept, id)
		}
	}
	m.order = kept
	if m.rows != nil {
		if err := m.rows.DeleteHubDownload(it.id); err != nil {
			m.persist = err
		}
	}
}

// --- one transfer ----------------------------------------------------------

func (m *Manager) transfer(it *item) error {
	if it.target == "" {
		return fatal{errors.New("hub: a download has no target")}
	}
	part := partPath(it.target)
	if err := os.MkdirAll(filepath.Dir(it.target), 0o755); err != nil {
		return fatal{err}
	}

	file, err := os.OpenFile(part, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return fatal{err}
	}
	closed := false
	closeFile := func() error {
		if closed {
			return nil
		}
		closed = true
		return file.Close()
	}
	defer func() { _ = closeFile() }()

	offset := int64(0)
	if info, err := file.Stat(); err == nil {
		offset = info.Size()
	}
	expected := m.expectedSize(it)
	if expected > 0 && offset > expected {
		// A part longer than the object cannot be a prefix of it. Starting over is the
		// only honest reading; keeping it would splice rubbish onto the front.
		if err := file.Truncate(0); err != nil {
			return fatal{err}
		}
		offset = 0
	}

	digest := sha256.New()
	if offset > 0 {
		// Rehash the bytes already on disk so the digest is of one file rather than of
		// this session's share of it. Reading `offset` bytes costs less than the pass over
		// the whole file a separate verification would, and it is the same read the OS
		// just did for the part that was written.
		copied, err := io.Copy(digest, io.LimitReader(file, offset))
		if err != nil {
			return fatal{err}
		}
		// The length that was really read, not the one that was stat'd: a part truncated
		// behind the app's back would otherwise be resumed past its end, and the write
		// there would leave a sparse hole of zeroes in the middle of a model.
		offset = copied
	}
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return fatal{err}
	}
	m.noteProgress(it, offset)

	resp, err := m.client.open(it.ctx, it.url, offset, m.etagOf(it))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if tag := resp.Header.Get("ETag"); tag != "" {
		m.noteETag(it, tag)
	}

	switch resp.StatusCode {
	case http.StatusPartialContent:
		start, total, ok := contentRange(resp.Header.Get("Content-Range"))
		if !ok {
			return fmt.Errorf("hub: a partial response without a usable Content-Range")
		}
		if start != offset {
			return fmt.Errorf("hub: the server resumed at %d, not %d", start, offset)
		}
		if total > 0 && expected == 0 {
			expected = total
			m.noteSize(it, total)
		}
	case http.StatusOK:
		// The whole file, either because this is a fresh download or because `If-Range`
		// told the server the bytes on disk are of another version. Either way the part
		// starts again from zero.
		if err := file.Truncate(0); err != nil {
			return fatal{err}
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return fatal{err}
		}
		digest.Reset()
		offset = 0
		if resp.ContentLength > 0 {
			expected = resp.ContentLength
			m.noteSize(it, expected)
		}
	case http.StatusRequestedRangeNotSatisfiable:
		if expected > 0 && offset == expected {
			// Nothing left to fetch: the part is already the whole object.
			break
		}
		if err := file.Truncate(0); err != nil {
			return fatal{err}
		}
		return fmt.Errorf("hub: the partial file did not match the object; starting again")
	default:
		return httpFailure(resp)
	}

	written := int64(0)
	if resp.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		buf := make([]byte, copyBuffer)
		for {
			n, readErr := resp.Body.Read(buf)
			if n > 0 {
				if _, err := file.Write(buf[:n]); err != nil {
					return fatal{err}
				}
				if _, err := digest.Write(buf[:n]); err != nil {
					return fatal{err}
				}
				written += int64(n)
				m.noteProgress(it, offset+written)
			}
			if readErr != nil {
				if errors.Is(readErr, io.EOF) {
					break
				}
				return readErr
			}
		}
	}

	if err := file.Sync(); err != nil {
		return fatal{err}
	}
	total := offset + written
	if expected > 0 && total != expected {
		return discard(part, closeFile,
			fmt.Errorf("hub: the download is %d bytes, the file is %d", total, expected))
	}
	if want, ok := sha256Of(it.req.Digest); ok {
		got := hex.EncodeToString(digest.Sum(nil))
		if got != want {
			return discard(part, closeFile, fmt.Errorf("hub: sha256 %s does not match %s", got, want))
		}
	}
	if err := closeFile(); err != nil {
		return fatal{err}
	}
	if err := place(part, it.target); err != nil {
		return fatal{err}
	}
	m.noteProgress(it, total)
	return nil
}

// discard closes the part, deletes it, and returns the reason as the transfer's failure.
//
// Closing first is not tidiness: Windows refuses to delete a file that is still open, and
// "the part is discarded" that leaves 12 GB behind is a promise the code would not keep.
func discard(part string, closeFile func() error, reason error) error {
	if err := closeFile(); err != nil {
		return fatal{err}
	}
	if err := os.Remove(part); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fatal{err}
	}
	return fatal{reason}
}

// place moves the finished part onto its final name.
//
// The rename is tried first because on Unix it replaces an existing file atomically. On
// Windows it fails when the destination exists, and the fallback removes it — safe only
// here, after the replacement has been verified, which is why it is not the first move.
func place(part, target string) error {
	if err := os.Rename(part, target); err == nil {
		return nil
	}
	if err := os.Remove(target); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.Rename(part, target)
}

// partPath names the file a download is writing: the final name plus one suffix, in the
// same folder. The rename is then within one directory, which is atomic on every platform
// this app runs on, and the folder scan matches `.gguf` — so a part file is never listed
// as a model.
func partPath(target string) string { return target + partSuffix }

// --- small helpers ---------------------------------------------------------

// status is the item as the window reads it. Every caller holds the manager's mutex.
func (it *item) status() Status {
	return Status{
		ID:        it.id,
		Repo:      it.req.Repo,
		Revision:  it.req.Revision,
		Path:      it.req.Path,
		TargetDir: it.req.TargetDir,
		Target:    it.target,
		Size:      it.size,
		Done:      it.done,
		Digest:    it.req.Digest,
		State:     it.state,
		Error:     it.err,
	}
}

func (m *Manager) expectedSize(it *item) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sizeLocked(it)
}

func (m *Manager) sizeLocked(it *item) int64 {
	if it.size > 0 {
		return it.size
	}
	return it.req.Size
}

func (m *Manager) noteSize(it *item, size int64) {
	if size <= 0 {
		return
	}
	m.mu.Lock()
	it.size = size
	m.mu.Unlock()
}

func (m *Manager) etagOf(it *item) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return it.etag
}

func (m *Manager) noteETag(it *item, tag string) {
	m.mu.Lock()
	if tag != "" {
		it.etag = tag
	}
	m.mu.Unlock()
}

// noteProgress publishes the byte count, and writes the row at most once a second.
func (m *Manager) noteProgress(it *item, done int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if it.done == done {
		return
	}
	it.done = done
	if time.Since(it.savedAt) >= persistEvery {
		m.persistLocked(it)
	}
}

// fatal wraps an error that retrying cannot fix: a digest mismatch, a target the app
// cannot write, a repository that is not there.
type fatal struct{ err error }

func (f fatal) Error() string { return f.err.Error() }
func (f fatal) Unwrap() error { return f.err }

func isFatal(err error) bool {
	var f fatal
	return errors.As(err, &f)
}

// httpFailure decides whether a refusal is worth another attempt. A missing file and a
// licence that was not accepted are not; a server fault and a timeout are.
func httpFailure(resp *http.Response) error {
	e := newHTTPError(resp)
	if e.Retryable() {
		return e
	}
	return fatal{e}
}

// contentRange reads `bytes 1200-3999/4000`, and reports the total as 0 when the server
// wrote `*`.
func contentRange(header string) (start, total int64, ok bool) {
	value := strings.TrimSpace(header)
	if !strings.HasPrefix(value, "bytes ") {
		return 0, 0, false
	}
	value = strings.TrimSpace(strings.TrimPrefix(value, "bytes "))
	span, size, found := strings.Cut(value, "/")
	if !found {
		return 0, 0, false
	}
	first, _, found := strings.Cut(span, "-")
	if !found {
		return 0, 0, false
	}
	start, err := strconv.ParseInt(strings.TrimSpace(first), 10, 64)
	if err != nil || start < 0 {
		return 0, 0, false
	}
	if strings.TrimSpace(size) == "*" {
		return start, 0, true
	}
	total, err = strconv.ParseInt(strings.TrimSpace(size), 10, 64)
	if err != nil || total <= 0 {
		return 0, 0, false
	}
	return start, total, true
}

// sha256Of reads a digest the way the tree writes it, and refuses anything else — an
// unrecognised prefix must not be treated as "no digest to check" silently.
func sha256Of(digest string) (string, bool) {
	digest = strings.TrimSpace(digest)
	if digest == "" {
		return "", false
	}
	hexPart, found := strings.CutPrefix(digest, "sha256:")
	if !found || !isSHA256Hex(hexPart) {
		return "", false
	}
	return strings.ToLower(hexPart), true
}
