package fs

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/xichan96/cortex/agent/types"
)

// Observation is what a session last saw at a path: either the file existed
// with a known content hash, or the path was absent (a Read that returned
// "does not exist"). Write/Edit consult it so a model cannot clobber a file it
// never looked at, and cannot apply an edit onto content that changed after
// the read.
type Observation struct {
	Present bool
	Hash    string
	Size    int64
	ModTime time.Time
	At      time.Time
}

// observationStore keeps observations per session and per absolute path.
//
// The fs tools are constructed once per factory (see loadBuiltinTools) with no
// session in hand, while the session id only arrives through the context of
// each Execute call (types.SessionIDFromContext). The store is therefore a
// process-level singleton keyed by session id, not a per-tool field.
//
// Sessions are isolated: a subagent or a second session reading a file does
// not authorize a write in another session. When no session id is present in
// the context (direct tool use in tests, legacy hosts) the empty id is used as
// its own bucket, which keeps the policy working without a session.
type observationStore struct {
	mu      sync.Mutex
	bySess  map[string]map[string]Observation
	entries int
}

const (
	maxObservations       = 8192
	observationTTL        = 24 * time.Hour
	maxObservationPerSess = 1024
)

var fsObservations = newObservationStore()

func newObservationStore() *observationStore {
	return &observationStore{bySess: make(map[string]map[string]Observation)}
}

func observationSessionKey(ctx context.Context) string {
	return types.SessionIDFromContext(ctx)
}

// recordRead stores a present observation for the content just read.
func (s *observationStore) recordRead(ctx context.Context, absPath string, content []byte) {
	info, err := os.Stat(absPath)
	obs := Observation{Present: true, Hash: contentHash(content), Size: int64(len(content)), At: time.Now()}
	if err == nil {
		obs.Size = info.Size()
		obs.ModTime = info.ModTime()
	}
	s.put(observationSessionKey(ctx), absPath, obs)
}

// recordAbsent stores that a Read found nothing at the path, so a later Write
// may create it (but must not overwrite a file someone else created).
func (s *observationStore) recordAbsent(ctx context.Context, absPath string) {
	s.put(observationSessionKey(ctx), absPath, Observation{Present: false, At: time.Now()})
}

// recordWrite refreshes the observation after this tool wrote the file, so a
// second Edit in the same turn does not need another Read.
func (s *observationStore) recordWrite(ctx context.Context, absPath string, content []byte) {
	s.recordRead(ctx, absPath, content)
}

func (s *observationStore) put(session, absPath string, obs Observation) {
	now := obs.At
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.entries >= maxObservations {
		s.pruneLocked(now)
	}
	paths := s.bySess[session]
	if paths == nil {
		paths = make(map[string]Observation)
		s.bySess[session] = paths
	}
	if len(paths) >= maxObservationPerSess {
		s.pruneSessionLocked(paths, now)
	}
	if _, existed := paths[absPath]; !existed {
		s.entries++
	}
	paths[absPath] = obs
}

// pruneLocked drops expired observations across all sessions.
func (s *observationStore) pruneLocked(now time.Time) {
	for session, paths := range s.bySess {
		for path, obs := range paths {
			if now.Sub(obs.At) > observationTTL {
				delete(paths, path)
				s.entries--
			}
		}
		if len(paths) == 0 {
			delete(s.bySess, session)
		}
	}
}

func (s *observationStore) pruneSessionLocked(paths map[string]Observation, now time.Time) {
	for path, obs := range paths {
		if now.Sub(obs.At) > observationTTL {
			delete(paths, path)
			s.entries--
		}
	}
	if len(paths) < maxObservationPerSess {
		return
	}
	// Still full: evict the oldest quarter of this session's observations.
	type entry struct {
		path string
		at   time.Time
	}
	all := make([]entry, 0, len(paths))
	for path, obs := range paths {
		all = append(all, entry{path: path, at: obs.At})
	}
	evict := len(all) / 4
	if evict < 1 {
		evict = 1
	}
	for i := 0; i < evict; i++ {
		minIdx := 0
		for j := 1; j < len(all); j++ {
			if all[j].at.Before(all[minIdx].at) {
				minIdx = j
			}
		}
		delete(paths, all[minIdx].path)
		s.entries--
		all = append(all[:minIdx], all[minIdx+1:]...)
	}
}

// lookup returns the observation for a path, or ok=false when this session
// never observed it (or the observation expired).
func (s *observationStore) lookup(ctx context.Context, absPath string) (Observation, bool) {
	session := observationSessionKey(ctx)
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	paths := s.bySess[session]
	if paths == nil {
		return Observation{}, false
	}
	obs, ok := paths[absPath]
	if !ok {
		return Observation{}, false
	}
	if now.Sub(obs.At) > observationTTL {
		delete(paths, absPath)
		s.entries--
		return Observation{}, false
	}
	return obs, true
}

// forget drops an observation (used when a write fails midway and the file
// state is no longer what we recorded).
func (s *observationStore) forget(ctx context.Context, absPath string) {
	session := observationSessionKey(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	paths := s.bySess[session]
	if paths == nil {
		return
	}
	if _, ok := paths[absPath]; ok {
		delete(paths, absPath)
		s.entries--
	}
}

// resetObservations clears the process-level table. Tests use it to isolate
// cases; production code never calls it.
func resetObservations() {
	fsObservations = newObservationStore()
}

// checkWriteObservation enforces the read-before-write policy for Write.
//
//   - existed && no observation  -> the model never looked at this file: refuse.
//   - existed && absent observed -> a file appeared after the miss: refuse
//     (someone else created it; a blind overwrite would lose their content).
//   - existed && present observed with a different hash -> the file changed
//     since the read: refuse and ask for a re-read.
//   - !existed && no/absent observation -> creating a new file is fine.
//   - !existed && present observed -> the file was deleted since the read;
//     allow the write (it recreates what the model saw).
func checkWriteObservation(ctx context.Context, absPath, requested string, existed bool) error {
	obs, ok := fsObservations.lookup(ctx, absPath)
	if !existed {
		return nil
	}
	if !ok {
		return fmt.Errorf("FS_NOT_OBSERVED: %s exists but this session has not read it. Read it first, then write.", requested)
	}
	if !obs.Present {
		return fmt.Errorf("FS_STALE_VERSION: %s was created after this session read it as missing. Read it again before overwriting.", requested)
	}
	raw, err := os.ReadFile(absPath)
	if err != nil {
		return err
	}
	if contentHash(raw) != obs.Hash {
		return fmt.Errorf("FS_STALE_VERSION: %s changed since it was read. Read it again before writing.", requested)
	}
	return nil
}

// checkEditObservation enforces the read-before-write policy for Edit: the
// session must have observed the file as present, and the on-disk content must
// still match that observation.
func checkEditObservation(ctx context.Context, absPath, requested string, raw []byte) error {
	obs, ok := fsObservations.lookup(ctx, absPath)
	if !ok {
		return fmt.Errorf("FS_NOT_OBSERVED: %s has not been read in this session. Read it before editing.", requested)
	}
	if !obs.Present {
		return fmt.Errorf("FS_NOT_FOUND: %s was read as missing in this session. Read it again before editing.", requested)
	}
	if contentHash(raw) != obs.Hash {
		return fmt.Errorf("FS_STALE_VERSION: %s changed since it was read. Read it again before editing.", requested)
	}
	return nil
}
