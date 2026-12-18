package gentree

import (
	"iter"
	"maps"
	"math/rand/v2"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/gostdlib/base/context"
	"github.com/kylelemons/godebug/pretty"
)

// collect gathers seq into a map and returns any keys it yielded more than once.
func collect[K comparable, V any](seq iter.Seq2[K, V]) (map[K]V, []K) {
	got := make(map[K]V)
	var dups []K
	for k, v := range seq {
		if _, ok := got[k]; ok {
			dups = append(dups, k)
		}
		got[k] = v
	}
	return got, dups
}

// viewOf returns tr's shared state, or an empty view if tr is private, so tests can inspect either state alike.
func viewOf[K comparable, V any](tr *Tree[K, V]) view[K, V] {
	if v := tr.view.Load(); v != nil {
		return *v
	}
	return view[K, V]{}
}

// fromMap returns a Tree holding the entries of m.
func fromMap[K comparable, V any](m map[K]V) *Tree[K, V] {
	tr := New[K, V]()
	for k, v := range m {
		tr.Set(k, v)
	}
	return tr
}

func TestNew(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		tree *Tree[string, int]
	}{
		{
			name: "Success: a Tree from New is usable",
			tree: New[string, int](),
		},
		{
			name: "Success: a zero Tree is usable",
			tree: new(Tree[string, int]),
		},
	}

	for _, test := range tests {
		if v, ok := test.tree.Get("x"); ok {
			t.Errorf("TestNew(%s): Get(x) on an empty Tree = (%d, true), want (0, false)", test.name, v)
		}
		fork := test.tree.Fork()
		test.tree.Set("x", 1)
		if v, ok := test.tree.Get("x"); v != 1 || !ok {
			t.Errorf("TestNew(%s): Get(x) = (%d, %t), want (1, true)", test.name, v, ok)
		}
		if got, _ := collect(fork.All()); len(got) != 0 {
			t.Errorf("TestNew(%s): a fork taken while empty holds %v, want no entries", test.name, got)
		}
	}
}

func TestFork(t *testing.T) {
	t.Parallel()

	owner := New[string, int]()
	empty := owner.Fork()
	owner.Set("a", 1)
	owner.Set("b", 2)
	first := owner.Fork()
	sibling := owner.Fork()

	owner.Set("a", 3)
	first.Delete("b")
	first.Set("c", 0)
	child := first.Fork()
	first.Set("b", 4)
	child.Delete("a")
	sibling.Set("b", 5)

	emptied := New[string, int]()
	emptied.Set("a", 1)
	emptied.Delete("a")
	emptiedFork := emptied.Fork()
	emptied.Set("a", 2)

	tests := []struct {
		name string
		tree *Tree[string, int]
		want map[string]int
	}{
		{
			name: "Success: a fork of an empty Tree stays empty after the parent writes",
			tree: empty,
			want: map[string]int{},
		},
		{
			name: "Success: the parent keeps its own writes and none of its forks' writes",
			tree: owner,
			want: map[string]int{"a": 3, "b": 2},
		},
		{
			name: "Success: a fork sees the parent's entries at fork time plus its own writes",
			tree: first,
			want: map[string]int{"a": 1, "b": 4, "c": 0},
		},
		{
			name: "Success: sibling forks do not see each other's writes",
			tree: sibling,
			want: map[string]int{"a": 1, "b": 5},
		},
		{
			name: "Success: a nested fork sees its parent fork's entries at fork time plus its own writes",
			tree: child,
			want: map[string]int{"c": 0},
		},
		{
			name: "Success: a fork taken after deleting the last key inherits neither the deleted nor a later value",
			tree: emptiedFork,
			want: map[string]int{},
		},
	}

	for _, test := range tests {
		got, _ := collect(test.tree.All())
		if diff := pretty.Compare(test.want, got); diff != "" {
			t.Errorf("TestFork(%s): All() -want/+got:\n%s", test.name, diff)
		}
		for _, k := range []string{"a", "b", "c", "x"} {
			want, wantOK := test.want[k]
			if v, ok := test.tree.Get(k); v != want || ok != wantOK {
				t.Errorf("TestFork(%s): Get(%q) = (%d, %t), want (%d, %t)", test.name, k, v, ok, want, wantOK)
			}
		}
	}

	// Forking, writing and deleting from many goroutines at once must keep every fork isolated.
	ctx := t.Context()
	shared := New[int, int]()
	g := context.Pool(ctx).Group()
	for i := 0; i < 32; i++ {
		g.Go(ctx, func(ctx context.Context) error {
			shared.Set(i, i)
			fork := shared.Fork()
			shared.Delete(i)
			if v, ok := fork.Get(i); !ok || v != i {
				t.Errorf("TestFork(concurrent): fork.Get(%d) = (%d, %t), want (%d, true)", i, v, ok, i)
			}
			fork.Set(i, -1)
			if v, ok := shared.Get(i); ok {
				t.Errorf("TestFork(concurrent): shared.Get(%d) = (%d, true), want (0, false)", i, v)
			}
			return nil
		})
	}
	if err := g.Wait(ctx); err != nil {
		t.Fatalf("TestFork(concurrent): got err == %s, want err == nil", err)
	}
}

func TestGet(t *testing.T) {
	t.Parallel()

	private := fromMap(map[string]int{"a": 1, "zero": 0})
	parent := fromMap(map[string]int{"a": 1, "zero": 0, "gone": 2})
	fork := parent.Fork()
	fork.Set("a", 5)
	fork.Set("added", 6)
	fork.Delete("gone")

	tests := []struct {
		name   string
		tree   *Tree[string, int]
		key    string
		want   int
		wantOK bool
	}{
		{name: "Success: a private Tree finds a stored key", tree: private, key: "a", want: 1, wantOK: true},
		{name: "Success: a private Tree finds a key stored with the zero value", tree: private, key: "zero", want: 0, wantOK: true},
		{name: "Success: a private Tree reports a missing key as absent", tree: private, key: "missing"},
		{name: "Success: a fork returns its own value over the shared map's", tree: fork, key: "a", want: 5, wantOK: true},
		{name: "Success: a fork finds a key only it added", tree: fork, key: "added", want: 6, wantOK: true},
		{name: "Success: a fork falls through to the shared map for an unchanged key", tree: fork, key: "zero", want: 0, wantOK: true},
		{name: "Success: a fork reports a key it deleted as absent with the zero value", tree: fork, key: "gone"},
		{name: "Success: the parent still finds a key its fork deleted", tree: parent, key: "gone", want: 2, wantOK: true},
	}

	for _, test := range tests {
		v, ok := test.tree.Get(test.key)
		if v != test.want || ok != test.wantOK {
			t.Errorf("TestGet(%s): Get(%q) = (%d, %t), want (%d, %t)", test.name, test.key, v, ok, test.want, test.wantOK)
		}
	}

	// Readers that skip the lock on a shared branch must still find every key while a writer forks the branch and
	// writes enough to fold it back into a private map, over and over. The writer waits until every reader has read
	// once, so the readers are running before the churn starts rather than possibly after it has finished.
	const readers = 8
	ctx := t.Context()
	churned := fromMap(map[string]int{"stable": 1})
	var done atomic.Bool
	var started atomic.Int32
	ready := make(chan struct{})
	g := context.Pool(ctx).Group()
	g.Go(ctx, func(ctx context.Context) error {
		defer done.Store(true)
		<-ready
		for round := 0; round < 300; round++ {
			churned.Fork()
			for i := 0; i <= minRebase; i++ {
				churned.Set(strconv.Itoa(i), round)
			}
		}
		return nil
	})
	for r := 0; r < readers; r++ {
		g.Go(ctx, func(ctx context.Context) error {
			for i := 0; ; i++ {
				ok := readStable(t, churned)
				// Count in after the first read even if it failed, so the writer is never left waiting.
				if i == 0 && started.Add(1) == readers {
					close(ready)
				}
				if !ok || done.Load() {
					return nil
				}
			}
		})
	}
	if err := g.Wait(ctx); err != nil {
		t.Fatalf("TestGet(concurrent): got err == %s, want err == nil", err)
	}
}

// readStable reports whether Get and All both find key "stable" with value 1 in tr, recording any failure on t.
func readStable(t *testing.T, tr *Tree[string, int]) bool {
	if v, ok := tr.Get("stable"); !ok || v != 1 {
		t.Errorf("TestGet(concurrent): Get(stable) = (%d, %t), want (1, true)", v, ok)
		return false
	}
	if got, _ := collect(tr.All()); got["stable"] != 1 {
		t.Errorf("TestGet(concurrent): All() is missing stable, got %v", got)
		return false
	}
	return true
}

func TestDelete(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// setup returns the Tree to delete from, built over a parent holding only "base".
		setup       func(parent *Tree[string, int]) *Tree[string, int]
		key         string
		want        map[string]int
		wantChanges int
	}{
		{
			name:  "Success: deleting before any fork removes the key from the private map",
			setup: func(parent *Tree[string, int]) *Tree[string, int] { return parent },
			key:   "base",
			want:  map[string]int{},
		},
		{
			name: "Success: deleting a key only the fork's trie holds removes it instead of leaving a marker",
			setup: func(parent *Tree[string, int]) *Tree[string, int] {
				fork := parent.Fork()
				fork.Set("new", 1)
				return fork
			},
			key:  "new",
			want: map[string]int{"base": 0},
		},
		{
			name: "Success: deleting a key from the shared map leaves one deletion marker",
			setup: func(parent *Tree[string, int]) *Tree[string, int] {
				return parent.Fork()
			},
			key:         "base",
			want:        map[string]int{},
			wantChanges: 1,
		},
		{
			name: "Success: deleting a shared key the fork overwrote replaces the override with a marker",
			setup: func(parent *Tree[string, int]) *Tree[string, int] {
				fork := parent.Fork()
				fork.Set("base", 9)
				return fork
			},
			key:         "base",
			want:        map[string]int{},
			wantChanges: 1,
		},
		{
			name: "Success: deleting an already deleted key changes nothing",
			setup: func(parent *Tree[string, int]) *Tree[string, int] {
				fork := parent.Fork()
				fork.Delete("base")
				return fork
			},
			key:         "base",
			want:        map[string]int{},
			wantChanges: 1,
		},
		{
			name: "Success: deleting an absent key changes nothing",
			setup: func(parent *Tree[string, int]) *Tree[string, int] {
				return parent.Fork()
			},
			key:  "missing",
			want: map[string]int{"base": 0},
		},
	}

	for _, test := range tests {
		parent := fromMap(map[string]int{"base": 0})
		tr := test.setup(parent)
		tr.Delete(test.key)

		got, _ := collect(tr.All())
		if diff := pretty.Compare(test.want, got); diff != "" {
			t.Errorf("TestDelete(%s): All() -want/+got:\n%s", test.name, diff)
		}
		v := viewOf(tr)
		if v.changes != test.wantChanges {
			t.Errorf("TestDelete(%s): got %d trie entries, want %d", test.name, v.changes, test.wantChanges)
		}
		if test.wantChanges == 0 && v.root != nil {
			t.Errorf("TestDelete(%s): got a non-empty trie, want every removed key gone from it", test.name)
		}
		if tr == parent {
			continue
		}
		if v, ok := parent.Get("base"); !ok || v != 0 {
			t.Errorf("TestDelete(%s): parent.Get(base) = (%d, %t), want (0, true)", test.name, v, ok)
		}
	}
}

func TestRecord(t *testing.T) {
	t.Parallel()

	const budget = 100 // Above minRebase, so the frozen map's size sets the threshold.
	const baseSize = budget * rebaseRatio

	base := make(map[int]int, baseSize)
	for i := 0; i < baseSize; i++ {
		base[i] = i
	}

	tests := []struct {
		name string
		// overwrites sets keys 0 to overwrites-1 to -key on the fork.
		overwrites int
		// deletes deletes keys 0 to deletes-1 from the fork.
		deletes int
		// churn sets and then deletes that many new keys on the fork, one at a time.
		churn int
		// reforks forks the fork after its other writes and sets that many new keys on the child, which is then the
		// Tree checked. Zero checks the fork itself.
		reforks     int
		wantRebased bool
	}{
		{
			name:  "Success: churning new keys never grows the trie or rebuilds the map",
			churn: 100_000,
		},
		{
			name:       "Success: overwriting keys up to the threshold keeps the trie",
			overwrites: budget,
		},
		{
			name:        "Success: overwriting one key past the threshold rebuilds a private map with every override",
			overwrites:  budget + 1,
			wantRebased: true,
		},
		{
			name:        "Success: deleting shared keys past the threshold rebuilds a private map without them",
			deletes:     budget + 1,
			wantRebased: true,
		},
		{
			name:       "Success: a fork of a branch at its threshold has its own budget and keeps the trie on its first write",
			overwrites: budget,
			reforks:    1,
		},
		{
			name:        "Success: a fork rebuilds once its own writes pass a budget sized to the frozen map and its inherited changes",
			overwrites:  budget,
			reforks:     (baseSize+budget)/rebaseRatio + 1,
			wantRebased: true,
		},
	}

	for _, test := range tests {
		parent := fromMap(base)
		tr := parent.Fork()
		want := maps.Clone(base)
		for i := 0; i < test.overwrites; i++ {
			tr.Set(i, -i)
			want[i] = -i
		}
		for i := 0; i < test.deletes; i++ {
			tr.Delete(i)
			delete(want, i)
		}
		for i := 0; i < test.churn; i++ {
			tr.Set(baseSize+i, i)
			tr.Delete(baseSize + i)
		}
		if test.reforks > 0 {
			tr = tr.Fork()
			for i := 0; i < test.reforks; i++ {
				tr.Set(baseSize+i, i)
				want[baseSize+i] = i
			}
		}

		got, dups := collect(tr.All())
		if diff := pretty.Compare(want, got); diff != "" {
			t.Errorf("TestRecord(%s): All() -want/+got:\n%s", test.name, diff)
		}
		if len(dups) != 0 {
			t.Errorf("TestRecord(%s): All() yielded keys %v more than once", test.name, dups)
		}
		if rebased := tr.view.Load() == nil; rebased != test.wantRebased {
			t.Errorf("TestRecord(%s): got rebased == %t, want rebased == %t", test.name, rebased, test.wantRebased)
		}
		v := viewOf(tr)
		if limit := max(minRebase, (baseSize+v.inherited)/rebaseRatio); v.changes-v.inherited > limit {
			t.Errorf("TestRecord(%s): got %d trie entries of its own, want at most %d", test.name, v.changes-v.inherited, limit)
		}
		gotParent, _ := collect(parent.All())
		if diff := pretty.Compare(base, gotParent); diff != "" {
			t.Errorf("TestRecord(%s): the fork's writes reached the parent, -want/+got:\n%s", test.name, diff)
		}
	}
}

func TestAll(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// snapshot builds a Tree, calls All on it and keeps writing afterward. It returns the snapshot and a function
		// to call with the first key yielded, which writes to the Tree mid-iteration.
		snapshot func() (iter.Seq2[string, int], func(string))
		want     map[string]int
	}{
		{
			name: "Success: a snapshot of an empty Tree yields nothing",
			snapshot: func() (iter.Seq2[string, int], func(string)) {
				tr := New[string, int]()
				entries := tr.All()
				tr.Set("later", 1)
				return entries, func(string) {}
			},
			want: map[string]int{},
		},
		{
			name: "Success: a snapshot taken before the first fork ignores later writes and forks",
			snapshot: func() (iter.Seq2[string, int], func(string)) {
				tr := New[string, int]()
				tr.Set("kept", 10)
				entries := tr.All()
				tr.Delete("kept")
				tr.Set("later", 20)
				child := tr.Fork()
				child.Set("child", 30)
				return entries, func(k string) { tr.Delete(k) }
			},
			want: map[string]int{"kept": 10},
		},
		{
			name: "Success: a snapshot of a fork yields its changes over the shared map once and ignores later writes",
			snapshot: func() (iter.Seq2[string, int], func(string)) {
				owner := New[string, int]()
				owner.Set("unchanged", 1)
				owner.Set("updated", 2)
				owner.Set("deleted", 3)
				branch := owner.Fork()
				owner.Set("owner only", 4)
				branch.Set("updated", 5)
				branch.Delete("deleted")
				branch.Set("added", 0)
				entries := branch.All()
				branch.Set("deleted", 6)
				branch.Delete("unchanged")
				return entries, func(k string) { branch.Delete(k) }
			},
			want: map[string]int{"unchanged": 1, "updated": 5, "added": 0},
		},
		{
			name: "Success: a snapshot taken before a rebuild is unaffected by the rebuild",
			snapshot: func() (iter.Seq2[string, int], func(string)) {
				fork := New[string, int]().Fork()
				fork.Set("kept", 1)
				entries := fork.All()
				for i := 0; i <= minRebase; i++ {
					fork.Set(string(rune('A'+i)), i)
				}
				return entries, func(k string) { fork.Delete(k) }
			},
			want: map[string]int{"kept": 1},
		},
	}

	for _, test := range tests {
		entries, during := test.snapshot()
		for k := range entries {
			during(k)
			break
		}
		got, dups := collect(entries)
		if diff := pretty.Compare(test.want, got); diff != "" {
			t.Errorf("TestAll(%s): -want/+got:\n%s", test.name, diff)
		}
		if len(dups) != 0 {
			t.Errorf("TestAll(%s): yielded keys %v more than once", test.name, dups)
		}
	}
}

// high sets the top hash bit. The trie reads hash bits from the low end, so a key hashed with it shares a slot with
// low hashes at every level but the last.
const high = uint64(1) << 63

// key is a trie key with a chosen hash, so tests can force collisions and splits.
type key struct {
	hash uint64
	name string
}

// trieOf returns a trie holding each key with value 1.
func trieOf(keys []key) *node[string, int] {
	var root *node[string, int]
	for _, k := range keys {
		root, _ = root.with(k.hash, change[string, int]{key: k.name, value: 1})
	}
	return root
}

// trieEntries returns the live entries of a trie, skipping deletion markers.
func trieEntries(n *node[string, int]) map[string]int {
	got := map[string]int{}
	n.changes(func(c change[string, int]) bool {
		if !c.deleted {
			got[c.key] = c.value
		}
		return true
	})
	return got
}

// trieDepth returns the number of levels from n down to its deepest leaf.
func trieDepth(n *node[string, int]) int {
	if n == nil || n.isLeaf() {
		return 0
	}
	depth := 0
	for _, kid := range n.kids {
		depth = max(depth, 1+trieDepth(kid))
	}
	return depth
}

// collidingKeys holds two keys with identical hashes, a key sharing their slot down to the deepest level, and keys
// in their own root slots. Building it pushes the identical pair 13 levels down.
var collidingKeys = []key{{0, "a"}, {0, "b"}, {2, "c"}, {high, "d"}, {1, "e"}}

func TestWith(t *testing.T) {
	t.Parallel()

	root := trieOf(collidingKeys)

	tests := []struct {
		name      string
		hash      uint64
		change    change[string, int]
		wantAdded bool
		want      map[string]int
	}{
		{
			name:   "Success: a deletion marker for a colliding key hides only that key",
			hash:   0,
			change: change[string, int]{key: "a", deleted: true},
			want:   map[string]int{"b": 1, "c": 1, "d": 1, "e": 1},
		},
		{
			name:   "Success: overwriting a colliding key replaces only that key",
			hash:   0,
			change: change[string, int]{key: "b", value: 2},
			want:   map[string]int{"a": 1, "b": 2, "c": 1, "d": 1, "e": 1},
		},
		{
			name:      "Success: a new key with a fully colliding hash joins the bucket",
			hash:      0,
			change:    change[string, int]{key: "z", value: 3},
			wantAdded: true,
			want:      map[string]int{"a": 1, "b": 1, "c": 1, "d": 1, "e": 1, "z": 3},
		},
		{
			name:      "Success: a new key sharing every slot but the last with an existing key is added",
			hash:      high | 1,
			change:    change[string, int]{key: "f", value: 3},
			wantAdded: true,
			want:      map[string]int{"a": 1, "b": 1, "c": 1, "d": 1, "e": 1, "f": 3},
		},
	}

	for _, test := range tests {
		next, added := root.with(test.hash, test.change)
		if added != test.wantAdded {
			t.Errorf("TestWith(%s): got added == %t, want added == %t", test.name, added, test.wantAdded)
		}
		if diff := pretty.Compare(test.want, trieEntries(next)); diff != "" {
			t.Errorf("TestWith(%s): -want/+got:\n%s", test.name, diff)
		}
		c, ok := next.get(test.hash, test.change.key)
		if !ok || c != test.change {
			t.Errorf("TestWith(%s): get(%q) = (%+v, %t), want (%+v, true)", test.name, test.change.key, c, ok, test.change)
		}
		if _, ok := next.get(0, "missing"); ok {
			t.Errorf("TestWith(%s): get(missing) matched a different key with the same hash", test.name)
		}
		if diff := pretty.Compare(trieEntries(trieOf(collidingKeys)), trieEntries(root)); diff != "" {
			t.Errorf("TestWith(%s): the original trie changed, -want/+got:\n%s", test.name, diff)
		}
	}
}

func TestWithout(t *testing.T) {
	t.Parallel()

	root := trieOf(collidingKeys)

	tests := []struct {
		name      string
		keys      []key
		want      map[string]int
		wantDepth int
		wantSame  bool
	}{
		{
			name:      "Success: removing one colliding key keeps the other",
			keys:      []key{{0, "a"}},
			want:      map[string]int{"b": 1, "c": 1, "d": 1, "e": 1},
			wantDepth: 13,
		},
		{
			name:      "Success: removing the key that pushed a leaf down moves the leaf back up to the root",
			keys:      []key{{high, "d"}},
			want:      map[string]int{"a": 1, "b": 1, "c": 1, "e": 1},
			wantDepth: 1,
		},
		{
			name:      "Success: removing an absent key with a colliding hash returns the same trie",
			keys:      []key{{0, "missing"}},
			want:      map[string]int{"a": 1, "b": 1, "c": 1, "d": 1, "e": 1},
			wantDepth: 13,
			wantSame:  true,
		},
		{
			name:      "Success: removing an absent key with an unused hash returns the same trie",
			keys:      []key{{high | 2, "missing"}},
			want:      map[string]int{"a": 1, "b": 1, "c": 1, "d": 1, "e": 1},
			wantDepth: 13,
			wantSame:  true,
		},
		{
			name: "Success: removing every key leaves an empty trie",
			keys: collidingKeys,
			want: map[string]int{},
		},
	}

	for _, test := range tests {
		next := root
		for _, k := range test.keys {
			next = next.without(k.hash, k.name)
		}
		if diff := pretty.Compare(test.want, trieEntries(next)); diff != "" {
			t.Errorf("TestWithout(%s): -want/+got:\n%s", test.name, diff)
		}
		if (test.wantDepth == 0) != (next == nil) {
			t.Errorf("TestWithout(%s): got nil trie == %t, want nil trie == %t", test.name, next == nil, test.wantDepth == 0)
		}
		if depth := trieDepth(next); depth != test.wantDepth {
			t.Errorf("TestWithout(%s): got depth %d, want depth %d", test.name, depth, test.wantDepth)
		}
		if same := next == root; same != test.wantSame {
			t.Errorf("TestWithout(%s): got same trie == %t, want same trie == %t", test.name, same, test.wantSame)
		}
		for k, v := range test.want {
			if c, ok := next.get(hashOf(k), k); !ok || c.value != v {
				t.Errorf("TestWithout(%s): get(%q) = (%+v, %t), want value %d", test.name, k, c, ok, v)
			}
		}
		if diff := pretty.Compare(trieEntries(trieOf(collidingKeys)), trieEntries(root)); diff != "" {
			t.Errorf("TestWithout(%s): the original trie changed, -want/+got:\n%s", test.name, diff)
		}
	}
}

// hashOf returns the hash collidingKeys assigns to name.
func hashOf(name string) uint64 {
	for _, k := range collidingKeys {
		if k.name == name {
			return k.hash
		}
	}
	return 0
}

// FuzzTree applies a sequence of Set, Delete and Fork operations across a family of Trees and checks every Tree
// against a plain map that receives the same operations.
func FuzzTree(f *testing.F) {
	rng := rand.New(rand.NewPCG(1, 2))
	for i := 0; i < 4; i++ {
		ops := make([]byte, 3000)
		for j := range ops {
			ops[j] = byte(rng.Uint32())
		}
		f.Add(ops)
	}

	f.Fuzz(func(t *testing.T, ops []byte) {
		const maxTrees = 16

		trees := []*Tree[uint8, int]{New[uint8, int]()}
		models := []map[uint8]int{{}}
		for i := 0; i+2 < len(ops); i += 3 {
			which, k := int(ops[i+1])%len(trees), ops[i+2]
			switch ops[i] % 4 {
			case 0, 1:
				trees[which].Set(k, i)
				models[which][k] = i
			case 2:
				trees[which].Delete(k)
				delete(models[which], k)
			case 3:
				if len(trees) == maxTrees {
					continue
				}
				trees = append(trees, trees[which].Fork())
				m := make(map[uint8]int, len(models[which]))
				for mk, mv := range models[which] {
					m[mk] = mv
				}
				models = append(models, m)
			}
		}

		for i, tr := range trees {
			got, dups := collect(tr.All())
			if diff := pretty.Compare(models[i], got); diff != "" {
				t.Fatalf("FuzzTree: tree %d All() -want/+got:\n%s", i, diff)
			}
			if len(dups) != 0 {
				t.Fatalf("FuzzTree: tree %d All() yielded keys %v more than once", i, dups)
			}
			for k := 0; k < 256; k++ {
				want, wantOK := models[i][uint8(k)]
				if v, ok := tr.Get(uint8(k)); v != want || ok != wantOK {
					t.Fatalf("FuzzTree: tree %d Get(%d) = (%d, %t), want (%d, %t)", i, k, v, ok, want, wantOK)
				}
			}
		}
	})
}
