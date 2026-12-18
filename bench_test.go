package gentree

import (
	"strconv"
	"testing"
)

// benchSize is the number of entries each benchmark map starts with.
const benchSize = 1 << 16

// benchChanges is the number of entries a forked benchmark Tree overwrites. It is half the rebase budget of a Tree
// holding benchSize entries, so the Tree keeps its trie.
const benchChanges = benchSize / (2 * rebaseRatio)

// benchTree is a Tree prepared for a benchmark.
type benchTree struct {
	tree *Tree[int, int]
	// writable is the number of keys, counting up from 0, that Set can write to without changing the Tree's state.
	// A fork that wrote to new keys would fold its trie into a private map partway through and measure that instead.
	writable int
}

// benchTrees returns Trees holding benchSize entries in each state a Tree can be in, keyed by a description.
func benchTrees() map[string]benchTree {
	private := New[int, int]()
	for i := 0; i < benchSize; i++ {
		private.Set(i, i)
	}

	forked := New[int, int]()
	for i := 0; i < benchSize; i++ {
		forked.Set(i, i)
	}
	_ = forked.Fork()
	for i := 0; i < benchChanges; i++ {
		forked.Set(i, -i)
	}

	return map[string]benchTree{
		"private": {tree: private, writable: benchSize},
		"forked":  {tree: forked, writable: benchChanges},
	}
}

// benchMap returns a plain map holding benchSize entries, as the baseline the Tree states are measured against.
func benchMap() map[int]int {
	m := make(map[int]int, benchSize)
	for i := 0; i < benchSize; i++ {
		m[i] = i
	}
	return m
}

func BenchmarkGet(b *testing.B) {
	b.Run("map", func(b *testing.B) {
		m := benchMap()
		i := 0
		for b.Loop() {
			_ = m[i%benchSize]
			i++
		}
	})
	for name, bt := range benchTrees() {
		b.Run(name, func(b *testing.B) {
			i := 0
			for b.Loop() {
				bt.tree.Get(i % benchSize)
				i++
			}
		})
	}
}

// BenchmarkGetParallel measures Get from every CPU at once, where readers sharing the Tree's lock contend for it.
// The map case reads without a lock and is the ceiling.
func BenchmarkGetParallel(b *testing.B) {
	b.Run("map", func(b *testing.B) {
		m := benchMap()
		b.RunParallel(func(pb *testing.PB) {
			i := 0
			for pb.Next() {
				_ = m[i%benchSize]
				i++
			}
		})
	})
	for name, bt := range benchTrees() {
		b.Run(name, func(b *testing.B) {
			b.RunParallel(func(pb *testing.PB) {
				i := 0
				for pb.Next() {
					bt.tree.Get(i % benchSize)
					i++
				}
			})
		})
	}
}

func BenchmarkSet(b *testing.B) {
	b.Run("map", func(b *testing.B) {
		m := benchMap()
		i := 0
		for b.Loop() {
			m[i%benchSize] = i
			i++
		}
	})
	for name, bt := range benchTrees() {
		b.Run(name, func(b *testing.B) {
			shared := bt.tree.view.Load() != nil
			i := 0
			for b.Loop() {
				bt.tree.Set(i%bt.writable, i)
				i++
			}
			if (bt.tree.view.Load() != nil) != shared {
				b.Fatalf("BenchmarkSet(%s): the Tree changed state while writing, so the result measures the wrong state", name)
			}
		})
	}
}

// BenchmarkFork checks the documented O(1) cost: the time per Fork must not grow with the size of the Tree.
func BenchmarkFork(b *testing.B) {
	for _, size := range []int{1 << 8, 1 << 16} {
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			tr := New[int, int]()
			for i := 0; i < size; i++ {
				tr.Set(i, i)
			}
			tr.Fork()
			for i := 0; i < size/(2*rebaseRatio); i++ {
				tr.Set(i, -i)
			}
			for b.Loop() {
				tr.Fork()
			}
		})
	}
}

// BenchmarkRebase measures one full rebase end to end through the public API: the write that takes a branch's own
// changes past its rebase budget, which records the change and then folds the frozen map and the whole trie into a
// private map. Each case fills the trie with one kind of change, since overwrites, deletions and new keys each take a
// different path through the rebuilt map.
func BenchmarkRebase(b *testing.B) {
	tests := []struct {
		// label names the sub-benchmark, so it stays one word that a -bench pattern can select.
		label string
		// write applies change i to fork, a fork of a Tree holding keys 0 to size-1.
		write func(fork *Tree[int, int], size, i int)
		// grow is the sign of the change in entry count each write makes: -1, 0 or 1.
		grow int
	}{
		{
			label: "overwrite",
			write: func(fork *Tree[int, int], size, i int) { fork.Set(i, -i) },
			grow:  0,
		},
		{
			label: "delete",
			write: func(fork *Tree[int, int], size, i int) { fork.Delete(i) },
			grow:  -1,
		},
		{
			label: "add",
			write: func(fork *Tree[int, int], size, i int) { fork.Set(size+i, i) },
			grow:  1,
		},
	}

	for _, size := range []int{1 << 8, 1 << 12, 1 << 16} {
		for _, test := range tests {
			b.Run(strconv.Itoa(size)+"/"+test.label, func(b *testing.B) {
				b.ReportAllocs()

				// Setup outside the timed loop: a fork whose own changes use up exactly the budget it is allowed.
				tr := New[int, int]()
				for i := 0; i < size; i++ {
					tr.Set(i, i)
				}
				full := tr.Fork()
				limit := max(minRebase, size/rebaseRatio)
				for i := 0; i < limit; i++ {
					test.write(full, size, i)
				}
				v := full.view.Load()
				if v == nil || v.changes != limit || v.inherited != 0 {
					b.Fatalf("BenchmarkRebase(%d/%s): got view %+v, want a shared view with %d trie entries of its own", size, test.label, v, limit)
				}

				want := size + test.grow*(limit+1)
				for b.Loop() {
					// Fork would hand out a fresh budget, so each iteration instead starts a branch on the full view
					// itself. The view is immutable, so sharing it costs one small allocation and the timer does not
					// need stopping around it.
					next := new(Tree[int, int])
					next.view.Store(v)
					test.write(next, size, limit)
					if next.view.Load() != nil || len(next.base) != want {
						b.Fatalf("BenchmarkRebase(%d/%s): got %d private entries, want a rebased branch with %d", size, test.label, len(next.base), want)
					}
				}
			})
		}
	}
}

func BenchmarkAll(b *testing.B) {
	b.Run("map", func(b *testing.B) {
		m := benchMap()
		for b.Loop() {
			for range m {
			}
		}
	})
	for name, bt := range benchTrees() {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				for range bt.tree.All() {
				}
			}
		})
	}
}
