package repo

import (
	"path/filepath"
	"sync"
)

// repoState is what this process knows about one repo directory: a lock
// that serializes everything that changes it, and whether its index has
// been regenerated since the last package was published into it.
//
// A build publishes packages from many workers and regenerates the index
// from several of them too — every image, and every unit that installs
// from the repo, refreshes the index before it reads it. Without one lock
// per repo, a refresh could scan the tree while a package lands in it,
// and two refreshes could write the same index files at the same time.
// Each distro has its own repo directory, so builds for two distros do
// not wait on each other.
type repoState struct {
	mu sync.Mutex
	// published counts packages published into the repo; indexed is the
	// value published had when the index was last regenerated. Guarded
	// by mu.
	published, indexed uint64
}

var repoStates sync.Map // cleaned repo dir -> *repoState

func stateFor(repoDir string) *repoState {
	key := filepath.Clean(repoDir)
	if s, ok := repoStates.Load(key); ok {
		return s.(*repoState)
	}
	s, _ := repoStates.LoadOrStore(key, &repoState{})
	return s.(*repoState)
}

// IndexBehind reports that a package was published into repoDir by this
// process after its index was last regenerated, so the index on disk does
// not list everything in the repo.
func IndexBehind(repoDir string) bool {
	s := stateFor(repoDir)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.published != s.indexed
}
