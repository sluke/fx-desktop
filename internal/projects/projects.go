package projects

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fx-desktop/internal/configdir"
)

const (
	maxRecent     = 20
	maxCandidates = maxRecent * 2
)

// Entry is a recently opened project directory.
type Entry struct {
	Path       string    `json:"path"`
	LastOpened time.Time `json:"lastOpened"`
}

type asyncTouch struct {
	path     string
	seq      uint64
	clearGen uint64
	onDone   func(bool)
}

type deferredPath struct {
	path     string
	clearGen uint64
}

// Store holds recent projects. The app loop reads it on every frame while a
// project can be opened from a background path, so every access is guarded.
// List is a read-only RLock; normalize is only reached from the write paths,
// never from a frame.
type Store struct {
	mu      sync.RWMutex
	writeMu sync.Mutex // serializes disk writes so an older Save cannot land last
	entries []Entry
	// overflow retains bounded entries displaced past maxRecent while async
	// identity reconciliation is pending, so deduplicating an alias at capacity
	// restores the oldest unrelated project before final publication.
	overflow []Entry
	// entrySeq breaks ties when two opens happen within the same clock tick.
	entrySeq      map[string]uint64
	touchSeq      uint64
	clearGen      uint64
	pendingAsync  []asyncTouch
	deferredPaths []deferredPath
	stalled       bool
	activeProbeID uint64
	// probing is set while an identity lookup is waiting on the filesystem.
	probing atomic.Bool
}

// statPath is os.Stat unless a test replaces it.
var statPath = os.Stat

// identityBudget bounds how long Touch waits to learn which entries name the
// same folder. Touch runs on the app loop when a project is opened, and an
// entry can live on a volume that no longer answers.
const identityBudget = 250 * time.Millisecond

// Load reads recent projects from disk.
func Load() (*Store, error) {
	s := &Store{}
	path, err := configdir.ProjectsPath()
	if err != nil {
		return s, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return s, nil
		}
		return s, err
	}
	if err := json.Unmarshal(b, &s.entries); err != nil {
		return &Store{}, err
	}
	s.mu.Lock()
	s.normalize()
	s.mu.Unlock()
	return s, nil
}

// normalize deduplicates, sorts and caps entries. The caller holds the write
// lock, or owns a Store that has not been published yet (a test fixture).
// It is deliberately not called from List: a frame must not write shared state.
func (s *Store) normalize() {
	if len(s.overflow) == 0 {
		s.publishCandidatesLocked(s.entries, false)
		return
	}
	s.publishCandidatesLocked(s.allCandidatesLocked(), true)
}

func (s *Store) allCandidatesLocked() []Entry {
	all := make([]Entry, 0, len(s.entries)+len(s.overflow))
	all = append(all, s.entries...)
	all = append(all, s.overflow...)
	return all
}

func (s *Store) candidatePathsLocked() []string {
	paths := make([]string, 0, len(s.entries)+len(s.overflow))
	for _, e := range s.entries {
		paths = append(paths, e.Path)
	}
	for _, e := range s.overflow {
		paths = append(paths, e.Path)
	}
	return paths
}

func (s *Store) normalizeAllLocked(all []Entry) []Entry {
	entries := make([]Entry, 0, len(all))
	for _, e := range all {
		if strings.TrimSpace(e.Path) == "" {
			continue
		}
		e.Path = filepath.Clean(e.Path)
		entries = append(entries, e)
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if !entries[i].LastOpened.Equal(entries[j].LastOpened) {
			return entries[i].LastOpened.After(entries[j].LastOpened)
		}
		return s.entrySeq[entries[i].Path] > s.entrySeq[entries[j].Path]
	})
	out := make([]Entry, 0, min(len(entries), maxCandidates))
	seen := make(map[string]bool, len(entries))
	for _, e := range entries {
		if seen[e.Path] {
			continue
		}
		seen[e.Path] = true
		out = append(out, e)
		if len(out) >= maxCandidates {
			break
		}
	}
	return out
}

func (s *Store) publishCandidatesLocked(all []Entry, keepOverflow bool) {
	norm := s.normalizeAllLocked(all)
	if len(norm) <= maxRecent {
		s.entries = norm
		s.overflow = nil
	} else {
		s.entries = append([]Entry(nil), norm[:maxRecent]...)
		if keepOverflow {
			s.overflow = append([]Entry(nil), norm[maxRecent:]...)
		} else {
			s.overflow = nil
		}
	}
	if len(s.entrySeq) > 0 {
		keep := make(map[string]bool, len(s.entries)+len(s.overflow))
		for _, e := range s.entries {
			keep[e.Path] = true
		}
		for _, e := range s.overflow {
			keep[e.Path] = true
		}
		for k := range s.entrySeq {
			if !keep[k] {
				delete(s.entrySeq, k)
			}
		}
	}
}

func (s *Store) recordSeqLocked(path string) uint64 {
	s.touchSeq++
	if s.entrySeq == nil {
		s.entrySeq = make(map[string]uint64)
	}
	s.entrySeq[path] = s.touchSeq
	return s.touchSeq
}

// Save persists recent projects. The disk write happens outside the lock: a
// slow filesystem must not hold up a frame that only wants to read the list.
func (s *Store) Save() error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.Lock()
	s.normalize()
	entries := append([]Entry(nil), s.entries...)
	s.mu.Unlock()
	path, err := configdir.ProjectsPath()
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return err
	}
	return configdir.WriteFile(path, b, 0o644)
}

// List returns recent entries newest first. Entries are normalized by Touch,
// Save and Load, so this is a copy under a read lock — no sorting, no rewrite.
func (s *Store) List() []Entry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]Entry(nil), s.entries...)
}

// Touch records path as recently opened.
//
// An entry that names the same directory under another spelling — through a
// symbolic link, or in another letter case on a case-insensitive volume — is
// replaced, not kept beside the new one: one folder is one recent project.
// The filesystem is asked before the lock is taken and within identityBudget:
// when it does not answer in time the entries are matched by their cleaned
// path alone, which is also how an entry whose folder is gone is matched.
func (s *Store) Touch(path string) {
	if strings.TrimSpace(path) == "" {
		return
	}
	path = filepath.Clean(path)
	now := time.Now().UTC()
	same := s.sameFolder(path)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recordSeqLocked(path)
	s.upsertWithOverflowLocked(path, now, same, len(s.pendingAsync) > 0 || len(s.deferredPaths) > 0 || s.probing.Load())
}

// TouchAsync records path immediately by cleaned spelling without calling
// os.Stat on the caller's thread, then probes os.SameFile in the background so
// an unresponsive network volume never stalls the UI thread for identityBudget.
// Overlapping calls coalesce onto a single background worker rather than
// dropping identity comparisons or piling up blocked syscalls. When onDone is
// non-nil it runs on a background goroutine after reconciliation finishes,
// reporting whether the visible recent list changed.
func (s *Store) TouchAsync(path string, onDone func(removed bool)) {
	if strings.TrimSpace(path) == "" {
		return
	}
	path = filepath.Clean(path)
	now := time.Now().UTC()
	s.mu.Lock()
	seq := s.recordSeqLocked(path)
	gen := s.clearGen
	s.upsertWithOverflowLocked(path, now, nil, true)
	if s.stalled {
		s.appendDeferredLocked(path, gen)
		s.mu.Unlock()
		if onDone != nil {
			go onDone(false)
		}
		return
	}
	s.pendingAsync = append(s.pendingAsync, asyncTouch{
		path:     path,
		seq:      seq,
		clearGen: gen,
		onDone:   onDone,
	})
	startWorker := s.probing.CompareAndSwap(false, true)
	s.mu.Unlock()

	if startWorker {
		go s.runAsyncReconcile()
	}
}

func (s *Store) appendDeferredLocked(path string, gen uint64) {
	for i := range s.deferredPaths {
		if s.deferredPaths[i].path == path {
			s.deferredPaths[i].clearGen = gen
			return
		}
	}
	if len(s.deferredPaths) >= maxCandidates {
		copy(s.deferredPaths, s.deferredPaths[1:])
		s.deferredPaths[len(s.deferredPaths)-1] = deferredPath{path: path, clearGen: gen}
		return
	}
	s.deferredPaths = append(s.deferredPaths, deferredPath{path: path, clearGen: gen})
}

func (s *Store) upsertLocked(path string, now time.Time, same map[string]bool) {
	s.upsertWithOverflowLocked(path, now, same, false)
}

func (s *Store) upsertWithOverflowLocked(path string, now time.Time, same map[string]bool, keepOverflow bool) {
	existing := s.allCandidatesLocked()
	all := make([]Entry, 0, len(existing)+1)
	all = append(all, Entry{Path: path, LastOpened: now})
	for _, e := range existing {
		if filepath.Clean(e.Path) != path && !same[e.Path] {
			all = append(all, e)
		}
	}
	s.publishCandidatesLocked(all, keepOverflow)
}

func (s *Store) runAsyncReconcile() {
	for {
		s.mu.Lock()
		batch := s.pendingAsync
		s.pendingAsync = nil
		deferred := s.deferredPaths
		s.deferredPaths = nil
		gen := s.clearGen
		if len(batch) == 0 && len(deferred) == 0 {
			s.overflow = nil
			s.probing.Store(false)
			s.mu.Unlock()
			return
		}

		var stale, active []asyncTouch
		seenTargets := make(map[string]bool, len(batch)+len(deferred))
		var targets []string
		for _, item := range batch {
			if item.clearGen != gen {
				stale = append(stale, item)
				continue
			}
			active = append(active, item)
			if !seenTargets[item.path] {
				seenTargets[item.path] = true
				targets = append(targets, item.path)
			}
		}
		for _, item := range deferred {
			if item.clearGen == gen && !seenTargets[item.path] {
				seenTargets[item.path] = true
				targets = append(targets, item.path)
			}
		}
		if len(targets) == 0 {
			finished := len(s.pendingAsync) == 0 && len(s.deferredPaths) == 0
			if finished {
				s.overflow = nil
				s.probing.Store(false)
			}
			s.mu.Unlock()
			for _, item := range stale {
				if item.onDone != nil {
					item.onDone(false)
				}
			}
			if finished {
				return
			}
			continue
		}
		candidatePaths := s.candidatePathsLocked()
		s.activeProbeID++
		probeID := s.activeProbeID
		s.mu.Unlock()

		for _, item := range stale {
			if item.onDone != nil {
				item.onDone(false)
			}
		}

		doneCh := make(chan map[string]map[string]bool, 1)
		go func() {
			doneCh <- probeAliases(targets, candidatePaths)
		}()
		timer := time.NewTimer(identityBudget)
		select {
		case aliases := <-doneCh:
			timer.Stop()
			changed, finished := s.finishAsyncBatch(gen, aliases)
			for _, item := range active {
				if item.onDone != nil {
					item.onDone(changed)
				}
			}
			if finished {
				return
			}
		case <-timer.C:
			var extra []asyncTouch
			s.mu.Lock()
			if s.activeProbeID == probeID {
				s.stalled = true
			}
			for _, item := range s.pendingAsync {
				if item.clearGen == s.clearGen {
					s.appendDeferredLocked(item.path, item.clearGen)
				}
				extra = append(extra, item)
			}
			s.pendingAsync = nil
			s.mu.Unlock()
			for _, item := range active {
				if item.onDone != nil {
					item.onDone(false)
				}
			}
			for _, item := range extra {
				if item.onDone != nil {
					item.onDone(false)
				}
			}
			// Wait for the stalled stat goroutine to finish before permitting
			// another filesystem probe so wedged volumes never pile up syscalls.
			aliases := <-doneCh
			s.mu.Lock()
			s.stalled = false
			hasMore := len(s.pendingAsync) > 0 || len(s.deferredPaths) > 0
			s.applyAliasesLocked(gen, aliases, hasMore)
			if !hasMore {
				s.overflow = nil
				s.probing.Store(false)
				s.mu.Unlock()
				return
			}
			s.mu.Unlock()
		}
	}
}

func (s *Store) finishAsyncBatch(gen uint64, aliases map[string]map[string]bool) (changed, finished bool) {
	s.mu.Lock()
	hasMore := len(s.pendingAsync) > 0 || len(s.deferredPaths) > 0
	changed = s.applyAliasesLocked(gen, aliases, hasMore)
	if !hasMore {
		s.overflow = nil
		s.probing.Store(false)
		finished = true
	}
	s.mu.Unlock()
	return changed, finished
}

// applyAliasesLocked merges confirmed same-directory aliases across entries and
// overflow, always keeping the newest spelling and restoring displaced entries
// up to maxRecent before publishing the final visible slice.
func (s *Store) applyAliasesLocked(gen uint64, aliases map[string]map[string]bool, keepOverflow bool) bool {
	if s.clearGen != gen {
		return false
	}
	beforeVisible := append([]Entry(nil), s.entries...)
	all := s.normalizeAllLocked(s.allCandidatesLocked())
	if len(aliases) > 0 && len(all) > 1 {
		parent := make(map[string]string, len(all))
		var find func(string) string
		find = func(x string) string {
			p, ok := parent[x]
			if !ok {
				return ""
			}
			if p != x {
				p = find(p)
				parent[x] = p
			}
			return p
		}
		union := func(a, b string) {
			if _, ok := parent[a]; !ok {
				parent[a] = a
			}
			if _, ok := parent[b]; !ok {
				parent[b] = b
			}
			ra, rb := find(a), find(b)
			if ra != rb {
				parent[rb] = ra
			}
		}
		for target, peers := range aliases {
			for peer := range peers {
				union(target, peer)
			}
		}
		kept := make([]Entry, 0, len(all))
		seenGroup := make(map[string]bool, len(parent))
		for _, e := range all {
			if root := find(e.Path); root != "" {
				if seenGroup[root] {
					continue
				}
				seenGroup[root] = true
			}
			kept = append(kept, e)
		}
		all = kept
	}
	s.publishCandidatesLocked(all, keepOverflow)
	return !entriesSamePathsAndOrder(beforeVisible, s.entries)
}

func entriesSamePathsAndOrder(a, b []Entry) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Path != b[i].Path {
			return false
		}
	}
	return true
}

func probeAliases(targets, candidates []string) map[string]map[string]bool {
	infos := make(map[string]os.FileInfo, len(candidates)+len(targets))
	statOnce := func(p string) (os.FileInfo, bool) {
		if info, ok := infos[p]; ok {
			return info, info != nil
		}
		info, err := statPath(p)
		if err != nil {
			infos[p] = nil
			return nil, false
		}
		infos[p] = info
		return info, true
	}

	var aliases map[string]map[string]bool
	for _, t := range targets {
		infoT, ok := statOnce(t)
		if !ok {
			continue
		}
		for _, c := range candidates {
			if c == t {
				continue
			}
			infoC, ok := statOnce(c)
			if !ok {
				continue
			}
			if os.SameFile(infoT, infoC) {
				if aliases == nil {
					aliases = make(map[string]map[string]bool)
				}
				if aliases[t] == nil {
					aliases[t] = make(map[string]bool)
				}
				aliases[t][c] = true
			}
		}
	}
	return aliases
}

// sameFolder names the entries that are the same directory as path. The
// lookup runs on its own goroutine so a volume that has stopped answering
// costs the caller at most identityBudget; while one lookup is still waiting,
// another is not started behind it.
func (s *Store) sameFolder(path string) map[string]bool {
	s.mu.Lock()
	if !s.probing.CompareAndSwap(false, true) {
		s.mu.Unlock()
		return nil
	}
	entries := s.allCandidatesLocked()
	s.activeProbeID++
	probeID := s.activeProbeID
	s.mu.Unlock()

	found := make(chan map[string]bool, 1)
	go func() {
		same := map[string]bool{}
		if info, err := statPath(path); err == nil {
			for _, e := range entries {
				if other, err := statPath(e.Path); err == nil && os.SameFile(info, other) {
					same[e.Path] = true
				}
			}
		}
		// Cleared (or handed off to queued async work) before the answer is
		// handed over, so the caller's next lookup is never refused by this one.
		s.mu.Lock()
		s.stalled = false
		if len(s.pendingAsync) > 0 || len(s.deferredPaths) > 0 {
			go s.runAsyncReconcile()
		} else {
			s.probing.Store(false)
		}
		s.mu.Unlock()
		found <- same
	}()
	timer := time.NewTimer(identityBudget)
	defer timer.Stop()
	select {
	case same := <-found:
		return same
	case <-timer.C:
		s.mu.Lock()
		if s.activeProbeID == probeID && s.probing.Load() {
			s.stalled = true
		}
		s.mu.Unlock()
		return nil
	}
}

// Clear removes all recent entries and invalidates any pending async
// reconciliation from before the clear.
func (s *Store) Clear() {
	s.mu.Lock()
	s.clearGen++
	s.entries = nil
	s.overflow = nil
	s.entrySeq = nil
	stale := s.pendingAsync
	s.pendingAsync = nil
	s.deferredPaths = nil
	s.mu.Unlock()
	if len(stale) > 0 {
		go func() {
			for _, item := range stale {
				if item.onDone != nil {
					item.onDone(false)
				}
			}
		}()
	}
}
