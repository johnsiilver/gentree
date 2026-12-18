// Package gentree provides writable snapshots of a key-value map. Before the first fork, writes update a plain Go map.
// Forking freezes that map and shares it read-only with every fork; each branch then records its own changes in a
// persistent hash trie. Once a branch's trie grows large relative to the frozen map, the branch folds the two back
// into a private plain map, so a branch never pays trie costs or holds the frozen map forever.
package gentree

import (
	"hash/maphash"
	"iter"
	"maps"
	"sync/atomic"

	"github.com/gostdlib/base/concurrency/sync"
	"github.com/gostdlib/base/values/immutable"
	"github.com/gostdlib/base/values/immutable/unsafe"
)

// minRebase is the number of trie entries a branch always tolerates before folding them into a private map, so a
// branch forked from a small map does not rebuild after every few writes. It is small because a small map is cheap to
// copy: a 100-entry map copies in the time of about six trie writes.
const minRebase = 8

// rebaseRatio sets a branch's rebase budget to 1/rebaseRatio of the entries it started from. A trie write costs about as
// much as copying a hundred map entries, so a branch that has changed more than a percent or so of its entries has
// already spent more on the trie than a private map would have cost: benchmarks against copying the map up front
// (see benchmarks/cow) put the break-even near 1% of the entries for maps of 100,000 and up. A larger ratio rebuilds
// sooner.
const rebaseRatio = 64

// Tree is an unordered key-value map that can be forked into independent branches. The zero Tree is an empty map
// ready to use, and New returns a pointer to one. A Tree must not be copied after first use: share the pointer, and
// use Fork to create an independent branch. Its methods are safe for concurrent use. Keys and values are not
// deep-copied.
type Tree[K comparable, V any] struct {
	// mu serializes writers. Readers hold it only while the Tree is private; a shared Tree is read through view.
	mu sync.RWMutex
	// view is the Tree's state while it is shared and nil while it is private. It is replaced, never changed, and
	// only while mu is held for writing, so readers that load it need no lock.
	view atomic.Pointer[view[K, V]]
	// base holds every entry while the Tree is private. It is nil while shared.
	base map[K]V
	// borrowed reports that an iterator from All reads base, so the next write must copy base rather than change it.
	// All sets it while holding mu for reading, so it is atomic; it is cleared only while mu is held for writing.
	borrowed atomic.Bool
}

// A view is the immutable state of a shared branch: the map it shares with its relatives and its changes to it.
type view[K comparable, V any] struct {
	// frozen is the map this branch shares with its relatives.
	frozen immutable.Map[K, V]
	// seed hashes keys into root. Every branch sharing frozen uses the same seed so they can share trie nodes.
	seed maphash.Seed
	// root holds this branch's changes to frozen.
	root *node[K, V]
	// changes is the number of entries in root, deletion markers included.
	changes int
	// inherited is the number of entries root held when this branch was forked from another. Only the changes made
	// since then count against this branch's rebase budget, so a fork of a branch near its threshold does not
	// rebuild the frozen map on its first write.
	inherited int
}

// overBudget reports whether the branch has made enough changes of its own to pay for folding the frozen map and
// the whole trie into a private map. The budget grows with both, so the O(n) rebuild stays O(1) amortized per write.
func (v *view[K, V]) overBudget() bool {
	return v.changes-v.inherited > max(minRebase, (v.frozen.Len()+v.inherited)/rebaseRatio)
}

// New returns an empty Tree.
func New[K comparable, V any]() *Tree[K, V] {
	return new(Tree[K, V])
}

// Fork returns an independent writable snapshot in O(1) time, even when forking a modified branch.
func (t *Tree[K, V]) Fork() *Tree[K, V] {
	v := t.view.Load()
	if v == nil {
		v = t.freeze()
	}
	fork := new(Tree[K, V])
	fork.view.Store(&view[K, V]{frozen: v.frozen, seed: v.seed, root: v.root, changes: v.changes, inherited: v.changes})
	return fork
}

// freeze makes a private branch shared and returns its view. base is never written again: from here on the branch
// records its writes in a trie. Iterators still reading base are safe for the same reason, so it is no longer
// borrowed. If another goroutine froze the branch first, freeze returns that view.
func (t *Tree[K, V]) freeze() *view[K, V] {
	t.mu.Lock()
	defer t.mu.Unlock()
	if v := t.view.Load(); v != nil {
		return v
	}
	v := &view[K, V]{frozen: immutable.NewMap(t.base), seed: maphash.MakeSeed()}
	t.base = nil
	t.borrowed.Store(false)
	t.view.Store(v)
	return v
}

// Get returns the value for key and whether it exists. It checks at most this branch's trie and one map, and takes
// no lock once the branch is shared.
func (t *Tree[K, V]) Get(key K) (V, bool) {
	if v := t.view.Load(); v != nil {
		return v.get(key)
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	if v := t.view.Load(); v != nil {
		// The branch was forked after the first check.
		return v.get(key)
	}
	val, ok := t.base[key]
	return val, ok
}

// get returns the value for key in v and whether it exists.
func (v *view[K, V]) get(key K) (V, bool) {
	if v.root == nil {
		// Nothing has changed since the fork, so skip hashing the key.
		return v.frozen.Get(key)
	}
	if c, ok := v.root.get(maphash.Comparable(v.seed, key), key); ok {
		if c.deleted {
			var zero V
			return zero, false
		}
		return c.value, true
	}
	return v.frozen.Get(key)
}

// Set assigns value to key on this branch, replacing any previous value.
func (t *Tree[K, V]) Set(key K, value V) {
	t.mu.Lock()
	defer t.mu.Unlock()
	v := t.view.Load()
	if v == nil {
		t.own()
		if t.base == nil {
			t.base = make(map[K]V)
		}
		t.base[key] = value
		return
	}
	t.record(v, maphash.Comparable(v.seed, key), change[K, V]{key: key, value: value})
}

// Delete removes key from this branch. If key is absent, it remains absent.
func (t *Tree[K, V]) Delete(key K) {
	t.mu.Lock()
	defer t.mu.Unlock()
	v := t.view.Load()
	if v == nil {
		if _, ok := t.base[key]; !ok {
			// Nothing to remove, so a borrowed base need not be copied.
			return
		}
		t.own()
		delete(t.base, key)
		return
	}
	hash := maphash.Comparable(v.seed, key)
	c, inTrie := v.root.get(hash, key)
	_, inFrozen := v.frozen.Get(key)
	switch {
	case inTrie && c.deleted:
		return
	case !inTrie && !inFrozen:
		return
	case !inFrozen:
		// Only this branch's trie holds key, so remove it outright rather than leave a deletion marker.
		t.view.Store(&view[K, V]{frozen: v.frozen, seed: v.seed, root: v.root.without(hash, key), changes: v.changes - 1, inherited: v.inherited})
		return
	}
	t.record(v, hash, change[K, V]{key: key, deleted: true})
}

// own copies base if an iterator from All still reads it, so a private write never changes a snapshot.
// t.mu must be held for writing.
func (t *Tree[K, V]) own() {
	if t.borrowed.Load() {
		t.base = maps.Clone(t.base)
		t.borrowed.Store(false)
	}
}

// record publishes v with c added to its trie, and folds the trie into a private map once the branch's own changes
// exceed its rebase budget. t.mu must be held for writing.
func (t *Tree[K, V]) record(v *view[K, V], hash uint64, c change[K, V]) {
	root, added := v.root.with(hash, c)
	next := &view[K, V]{frozen: v.frozen, seed: v.seed, root: root, changes: v.changes, inherited: v.inherited}
	if added {
		next.changes++
	}
	if next.overBudget() {
		t.rebase(next)
		return
	}
	t.view.Store(next)
}

// rebase replaces the shared state v with a private map holding the same entries, returning the branch to its
// pre-fork state. The O(n) rebuild happens only after the branch's own writes exceed its budget (see overBudget), so
// writes stay O(1) amortized. Relatives and snapshots hold their own references to the frozen map and trie, so they
// are unaffected.
// t.mu must be held for writing.
func (t *Tree[K, V]) rebase(v *view[K, V]) {
	// unsafe.Map is only read here, never written: cloning the map's tables whole is several times faster than
	// inserting the frozen entries one at a time, and frozen.Copy may deep-copy values, which Tree promises not to.
	base := maps.Clone(unsafe.Map(v.frozen))
	if base == nil {
		base = make(map[K]V, v.changes)
	}
	v.root.changes(func(c change[K, V]) bool {
		if c.deleted {
			delete(base, c.key)
			return true
		}
		base[c.key] = c.value
		return true
	})
	t.base = base
	// Readers that load nil take mu, which this writer holds until base is in place.
	t.view.Store(nil)
}

// All returns an iterator over the key-value pairs visible when All is called, in unspecified order.
// It runs in O(1) time: before the first fork, the next write to t copies the map instead; afterward, it captures
// the branch's view.
// Each traversal sees the same snapshot, even if the caller modifies t inside the loop. Because the iterator may be
// run again at any time, the copy is owed even if the iterator is never used: on a Tree that has never been forked,
// a loop that alternates writes with calls to All copies the whole map on every write. Fork the Tree once before
// such a loop; its writes then go to a trie and All costs nothing extra.
func (t *Tree[K, V]) All() iter.Seq2[K, V] {
	if v := t.view.Load(); v != nil {
		return v.all()
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	if v := t.view.Load(); v != nil {
		// The branch was forked after the first check.
		return v.all()
	}
	if t.base != nil {
		t.borrowed.Store(true)
	}
	return maps.All(t.base)
}

// all returns an iterator over the entries of v.
func (v *view[K, V]) all() iter.Seq2[K, V] {
	if v.root == nil {
		return v.frozen.All()
	}
	return func(yield func(K, V) bool) {
		// A Go map lookup per frozen key is cheaper than hashing the key and walking the trie for it.
		changed := make(map[K]struct{}, v.changes)
		ok := v.root.changes(func(c change[K, V]) bool {
			changed[c.key] = struct{}{}
			return c.deleted || yield(c.key, c.value)
		})
		if !ok {
			return
		}
		for k, val := range v.frozen.All() {
			if _, ok := changed[k]; !ok && !yield(k, val) {
				return
			}
		}
	}
}
