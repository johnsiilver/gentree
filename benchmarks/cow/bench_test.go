// Package cowbench benchmarks gentree against github.com/johnsiilver/cow on the workload both exist for: share a map,
// then change some of it. It is a separate module so that gentree does not depend on cow.
package cowbench

import (
	"fmt"
	"maps"
	"testing"

	"github.com/johnsiilver/cow"
	"github.com/johnsiilver/gentree"
)

var (
	// sizes are the entry counts of the map that is shared.
	sizes = []int{100, 1_000, 10_000, 100_000, 1_000_000}
	// changeCounts are the numbers of entries overwritten after sharing. Counts above a size are skipped for it.
	changeCounts = []int{1, 10, 100, 1_000, 10_000, 100_000, 1_000_000}
)

// source returns a map holding keys 0 to size-1.
func source(size int) map[int]int {
	m := make(map[int]int, size)
	for i := 0; i < size; i++ {
		m[i] = i
	}
	return m
}

// tree returns a Tree holding keys 0 to size-1 that has already been forked, so the benchmarks measure the cost of
// each later fork and not the one-time freeze of the first.
func tree(size int) *gentree.Tree[int, int] {
	tr := gentree.New[int, int]()
	for i := 0; i < size; i++ {
		tr.Set(i, i)
	}
	tr.Fork()
	return tr
}

// each runs fn as a sub-benchmark for every size and change count. step is the distance between changed keys, which
// spreads the changes evenly over the map.
func each(b *testing.B, impl string, fn func(b *testing.B, size, changes, step int)) {
	for _, size := range sizes {
		for _, changes := range changeCounts {
			if changes > size {
				continue
			}
			b.Run(fmt.Sprintf("size=%d/changes=%d/%s", size, changes, impl), func(b *testing.B) {
				fn(b, size, changes, size/changes)
			})
		}
	}
}

// BenchmarkShareWrite measures one whole use of a share: take it from a map that stays alive, overwrite some entries
// and let it go. The time is for the share and all of its writes together.
func BenchmarkShareWrite(b *testing.B) {
	// clone is the baseline with no sharing at all: copy the map up front, then write to the copy.
	each(b, "clone", func(b *testing.B, size, changes, step int) {
		base := source(size)
		b.ReportAllocs()
		for b.Loop() {
			m := maps.Clone(base)
			for i := 0; i < changes; i++ {
				m[i*step] = -i - 1
			}
		}
	})
	each(b, "cow", func(b *testing.B, size, changes, step int) {
		base := cow.TakeMap(source(size))
		defer base.Drop()
		b.ReportAllocs()
		for b.Loop() {
			share := base.Share()
			for i := 0; i < changes; i++ {
				share.Set(i*step, -i-1)
			}
			share.Drop()
		}
	})
	each(b, "gentree", func(b *testing.B, size, changes, step int) {
		base := tree(size)
		b.ReportAllocs()
		for b.Loop() {
			fork := base.Fork()
			for i := 0; i < changes; i++ {
				fork.Set(i*step, -i-1)
			}
		}
	})
}

// BenchmarkGetAfterWrite measures one lookup on a share that has already made its changes, reading every key in turn
// so the changed and unchanged keys are read in proportion.
func BenchmarkGetAfterWrite(b *testing.B) {
	each(b, "cow", func(b *testing.B, size, changes, step int) {
		base := cow.TakeMap(source(size))
		defer base.Drop()
		share := base.Share()
		defer share.Drop()
		for i := 0; i < changes; i++ {
			share.Set(i*step, -i-1)
		}
		i := 0
		for b.Loop() {
			share.Get(i % size)
			i++
		}
	})
	each(b, "gentree", func(b *testing.B, size, changes, step int) {
		fork := tree(size).Fork()
		for i := 0; i < changes; i++ {
			fork.Set(i*step, -i-1)
		}
		i := 0
		for b.Loop() {
			fork.Get(i % size)
			i++
		}
	})
}
