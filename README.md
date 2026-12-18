# gentree

[![Go Reference](https://pkg.go.dev/badge/github.com/johnsiilver/gentree.svg)](https://pkg.go.dev/github.com/johnsiilver/gentree)

Package `gentree` provides writable snapshots of a key-value map. A `Tree` behaves like a `map[K]V` that can be forked
in O(1) time: the fork and the original start with the same entries, and from then on each sees only its own writes.

```go
prod := gentree.New[string, int]()
prod.Set("replicas", 3)
prod.Set("timeout", 30)

// Fork is O(1): nothing is copied, however large prod is.
canary := prod.Fork()
canary.Set("replicas", 1)
canary.Delete("timeout")
canary.Set("debug", 1)

// Each branch sees only its own writes.
fmt.Println(prod.Get("replicas"))   // 3 true
fmt.Println(canary.Get("replicas")) // 1 true
fmt.Println(canary.Get("timeout"))  // 0 false
```

## Install

```sh
go get github.com/johnsiilver/gentree
```

Requires Go 1.27 or later.

## When to use it

Use a `Tree` when you need many independent, writable versions of one large map and copying the map for each version
costs too much: speculative or what-if changes, per-request or per-transaction overlays on shared state, undo
points, or handing a consistent view to a reader while writers carry on.

If you never fork, a `Tree` is a plain Go map behind a lock and you are better served by a map.

### gentree or cow

[`cow`](https://github.com/johnsiilver/cow) also hands out shares of a map in O(1). The two differ in what the first
write after sharing costs:

- **`cow` copies the whole collection** on the first write to a shared version. After that the writer is the sole
  holder of its copy and writes in place at close to native map speed.
- **`gentree` copies nothing up front.** Each write to a forked branch records one change in a trie, which costs
  far more than a map write but does not depend on the size of the map. The branch pays for a full copy only once its
  own changes pass 1/64 of the map.

Measured head to head, the time to take a share of a map, overwrite some entries and let the share go (Apple M1 Max,
Go 1.27, `int` to `int`, the faster of three runs):

| Entries | Changes | `cow` | `gentree` | Faster |
| ---: | ---: | ---: | ---: | --- |
| 1,000 | 1 | 5.9 µs | 0.11 µs | `gentree`, 52x |
| 1,000 | 10 | 6.5 µs | 1.6 µs | `gentree`, 4.2x |
| 1,000 | 100 | 8.0 µs | 13 µs | `cow`, 1.6x |
| 1,000 | 1,000 | 20 µs | 28 µs | `cow`, 1.4x |
| 100,000 | 1 | 301 µs | 0.10 µs | `gentree`, 3,000x |
| 100,000 | 100 | 298 µs | 25 µs | `gentree`, 12x |
| 100,000 | 1,000 | 316 µs | 359 µs | Even |
| 100,000 | 10,000 | 550 µs | 1,196 µs | `cow`, 2.2x |
| 100,000 | 100,000 | 2,209 µs | 3,441 µs | `cow`, 1.6x |
| 1,000,000 | 1 | 3,340 µs | 0.09 µs | `gentree`, 39,000x |
| 1,000,000 | 1,000 | 3,571 µs | 240 µs | `gentree`, 15x |
| 1,000,000 | 10,000 | 3,995 µs | 3,109 µs | `gentree`, 1.3x |
| 1,000,000 | 100,000 | 8,089 µs | 17,106 µs | `cow`, 2.1x |
| 1,000,000 | 1,000,000 | 46,303 µs | 79,764 µs | `cow`, 1.7x |

The break-even is at about 1% of the entries for maps of 100,000 and up, rising to a few percent for maps of a
thousand or fewer. Below it `gentree` wins by a margin that grows with the map. Above it `cow` wins by 1.4x to 2.5x
at every size from 100 to 1,000,000 entries, because a branch gives up its trie for a private map soon after it
crosses that line.
Until a branch rebuilds, memory follows the same line: `cow` allocates a copy of the map per share (2.4 MB at 100,000
entries), `gentree` 500 to 730 bytes per change. Lookups on a share that has been written to are 1.2x to 3x slower in
`gentree` (14 to 44 ns against 9 to 14 ns for maps up to 100,000 entries), because until the rebuild they check a trie
and then a map.

The benchmarks are in [`benchmarks/cow`](benchmarks/cow), a separate module so that `gentree` does not depend on
`cow`. They expect a checkout of `cow` beside this repository.

Choose `gentree` when:

- The map is large and each fork changes under about 1% of it. This is the case `cow` handles worst: sharing a large
  map and then changing one entry copies all of it, every time.
- You fork often, or fork forks, and most branches are short-lived.
- Many goroutines use the same handle. A `Tree` is safe for concurrent use; a `cow` handle is not, and each
  goroutine needs its own share.
- You do not want to manage handle lifetimes. A `Tree` is garbage collected like any other value; every `cow` handle
  must be dropped.

Choose `cow` when:

- The collection is small, so copying it costs little.
- A writer will change more than a few percent of the collection after sharing. One copy up front followed by
  in-place writes beats recording each change in a trie and then rebuilding the map anyway.
- Shares are mostly read, or writes mostly happen while nothing else holds the collection. A sole holder in `cow`
  writes in place with no lock.
- You need a slice, not a map.
- You want the compiler to stop a holder from writing. `cow` has read-only handle types; every `Tree` is writable.
- You want holders to see each other's writes while they are idle (`WithMultiAccessCopy`). Branches of a `Tree` are
  always isolated.

## API

| Call | Does | Cost |
| --- | --- | --- |
| `New[K, V]()` | Returns a pointer to an empty `Tree`. | O(1) |
| `t.Get(key)` | Returns the value for `key` and whether it exists. | O(1) |
| `t.Set(key, value)` | Assigns `value` to `key` on this branch. | O(1) amortized |
| `t.Delete(key)` | Removes `key` from this branch. A missing key is a no-op. | O(1) amortized |
| `t.Fork()` | Returns an independent writable snapshot of `t`. | O(1) |
| `t.All()` | Returns an iterator over the entries visible at the time of the call, in unspecified order. | O(1) to call, O(n) to run |

Things to know:

- **The zero `Tree` is an empty map ready to use.** `New` returns a pointer to one; `var t gentree.Tree[K, V]`
  works as well.
- **Pass a `Tree` by pointer.** A `Tree` must not be copied after first use, and `go vet` reports it if you do.
  Sharing the pointer shares the data; only `Fork` creates an independent branch.
- **Forks are isolated in every direction.** A fork never sees later writes to its parent, the parent never sees the
  fork's writes, and siblings never see each other's. Forks of forks work the same way.
- **All methods are safe for concurrent use**, including forking a `Tree` while other goroutines write to it.
- **Keys and values are not deep-copied.** If `V` is a pointer, slice or map, branches share what it refers to.
  Isolation covers which value a key maps to, not what that value points at.

### Iteration

`All` captures a snapshot at the moment it is called. Every traversal of the returned iterator yields that same
snapshot, even if the `Tree` is written to afterward or from inside the loop:

```go
entries := t.All()
t.Set("added-later", 1) // Not seen by entries.

for k, v := range entries {
	t.Delete(k) // Safe: the loop still visits every entry of the snapshot.
}
```

One cost to be aware of: on a `Tree` that has never been forked, the snapshot is kept by having the next write copy
the whole map. A loop that alternates writes with calls to `All` on such a `Tree` therefore copies the map on every
write. Fork the `Tree` once before a loop like that; after a fork, writes go to a trie and `All` costs nothing extra.

## How it works

A branch is in one of two states:

1. **Private.** Before the first fork, a branch holds its entries in a plain Go map guarded by a read-write lock.
   Reads and writes cost about what a locked map costs.
2. **Shared.** Forking freezes that map and shares it read-only with every fork. Each branch then records its own
   changes, deletions included, in a persistent hash array mapped trie layered over the frozen map. A read checks the
   branch's trie and then the frozen map, never a chain of ancestors, and takes no lock. Forking a shared branch just
   copies a pointer to its trie, which is why `Fork` stays O(1) on a branch that has already been modified.

A shared branch does not stay shared forever. Once its own changes exceed a budget (the larger of 8 entries or
1/64 of the entries it started with), the branch folds the frozen map and its trie back into a private map. The
rebuild is O(n), but because the budget grows with the map, writes stay O(1) amortized. This means a long-lived branch
never pays trie costs indefinitely and never pins the frozen map in memory after it has diverged from it. Relatives
hold their own references to the frozen map and trie, so a rebuild on one branch never affects another.

## Performance

Measured on an Apple M1 Max with Go 1.27, on maps of 65,536 `int` to `int` entries. "Forked" is a branch that has
overwritten 512 of its entries since the fork. Run `go test -bench . -benchmem` for numbers on your hardware.

| Operation | Plain map | Private `Tree` | Forked `Tree` |
| --- | --- | --- | --- |
| `Get` | 8.5 ns | 15.8 ns | 37.7 ns |
| `Get`, all CPUs at once | 1.2 ns (no lock) | 180.0 ns | 4.6 ns |
| `Set` | 10.0 ns | 27.6 ns | 357.3 ns, 6 allocs |
| `All`, full traversal | 517 µs | 564 µs | 1,004 µs |

`Fork` takes about 38 to 55 ns and 2 allocations whether the `Tree` holds 256 entries or 65,536.

What the numbers mean in practice:

- **A forked branch trades write speed for cheap forks.** Each write to a shared branch copies the trie nodes on the
  path to the key. That is the price of O(1) `Fork`, and the rebuild budget caps how long a branch pays it.
- **Read-heavy concurrent workloads are faster after a fork.** Readers of a private `Tree` contend for its lock;
  readers of a shared branch take none. If many goroutines read a `Tree` that is rarely written, forking it once
  moves reads onto the lock-free path.
- **The rebuild is a periodic spike.** The write that crosses the budget pays for the whole rebuild: about 0.35 ms and
  2.4 MB for 65,536 entries, 30 µs at 4,096 and 3 µs at 256.

## Testing

```sh
go test ./...
go test -fuzz FuzzTree
```

The example at the top of this file is the runnable [`Example`](example_test.go). `FuzzTree` applies random sequences of `Set`, `Delete` and `Fork` across a family of Trees and checks each one against
a plain map given the same operations.

## License

MIT. See [LICENSE](LICENSE).
