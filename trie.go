package gentree

import (
	"math/bits"
	"slices"
)

const (
	// levelBits is the number of hash bits each trie level consumes, giving 32-way nodes. A wide fan-out keeps the
	// trie a few levels deep, so lookups chase few pointers and writes copy few nodes.
	levelBits = 5
	// levelMask selects one level's bits from a shifted hash.
	levelMask = 1<<levelBits - 1
)

type change[K comparable, V any] struct {
	key     K
	value   V
	deleted bool
}

// A node is an immutable hash array mapped trie node, and a nil *node is an empty trie. A node with kids is a branch:
// bitmap marks which of the 32 slots at its level are occupied, and kids holds the occupied slots in slot order. A
// node without kids is a leaf holding every key whose full hash is hash. Distinct keys rarely share a 64-bit hash, so
// a leaf stores its first key inline and more is almost always nil.
//
// A branch never holds a lone leaf: removing keys moves such a leaf up into its parent's slot, so removed keys leave
// nothing behind. A leaf is found by its full hash at any depth, which is what makes the move safe.
type node[K comparable, V any] struct {
	bitmap uint32
	kids   []*node[K, V]

	hash  uint64
	first change[K, V]
	more  []change[K, V]
}

// slotBit returns the bit marking hash's slot at the level starting at shift.
func slotBit(hash uint64, shift uint) uint32 {
	return 1 << ((hash >> shift) & levelMask)
}

// isLeaf reports whether n is a leaf. Only a branch has kids.
func (n *node[K, V]) isLeaf() bool {
	return n.kids == nil
}

// index returns the position in n.kids of the slot marked by bit.
func (n *node[K, V]) index(bit uint32) int {
	return bits.OnesCount32(n.bitmap & (bit - 1))
}

func (n *node[K, V]) get(hash uint64, key K) (change[K, V], bool) {
	for shift := uint(0); n != nil; shift += levelBits {
		if n.isLeaf() {
			return n.find(hash, key)
		}
		bit := slotBit(hash, shift)
		if n.bitmap&bit == 0 {
			break
		}
		n = n.kids[n.index(bit)]
	}
	return change[K, V]{}, false
}

// with returns a trie holding c, sharing every node off the path to c's leaf. added reports whether c.key was
// not already in the trie, so callers can count entries without a second lookup.
func (n *node[K, V]) with(hash uint64, c change[K, V]) (next *node[K, V], added bool) {
	return n.put(hash, 0, c)
}

// put is with for the node at the level starting at shift.
func (n *node[K, V]) put(hash uint64, shift uint, c change[K, V]) (*node[K, V], bool) {
	switch {
	case n == nil:
		return &node[K, V]{hash: hash, first: c}, true
	case n.isLeaf() && n.hash == hash:
		return n.withChange(c)
	case n.isLeaf():
		return split(n, hash, shift, c), true
	}

	bit := slotBit(hash, shift)
	i := n.index(bit)
	if n.bitmap&bit == 0 {
		kids := make([]*node[K, V], len(n.kids)+1)
		copy(kids, n.kids[:i])
		kids[i] = &node[K, V]{hash: hash, first: c}
		copy(kids[i+1:], n.kids[i:])
		return &node[K, V]{bitmap: n.bitmap | bit, kids: kids}, true
	}
	kid, added := n.kids[i].put(hash, shift+levelBits, c)
	kids := slices.Clone(n.kids)
	kids[i] = kid
	return &node[K, V]{bitmap: n.bitmap, kids: kids}, added
}

// split returns a branch at the level starting at shift that holds the leaf old and a new leaf for c, whose hash
// differs from old's. While the two hashes share a slot, it adds a single-slot branch per level; they must part
// before the hash bits run out.
func split[K comparable, V any](old *node[K, V], hash uint64, shift uint, c change[K, V]) *node[K, V] {
	oldBit, newBit := slotBit(old.hash, shift), slotBit(hash, shift)
	if oldBit == newBit {
		return &node[K, V]{bitmap: oldBit, kids: []*node[K, V]{split(old, hash, shift+levelBits, c)}}
	}
	leaf := &node[K, V]{hash: hash, first: c}
	kids := []*node[K, V]{old, leaf}
	if newBit < oldBit {
		kids = []*node[K, V]{leaf, old}
	}
	return &node[K, V]{bitmap: oldBit | newBit, kids: kids}
}

// without returns a trie that no longer holds key, sharing every node off the path to key's leaf. The trie is
// returned unchanged when key is absent.
func (n *node[K, V]) without(hash uint64, key K) *node[K, V] {
	next, _ := n.remove(hash, 0, key)
	return next
}

// remove is without for the node at the level starting at shift. removed reports whether key was found.
func (n *node[K, V]) remove(hash uint64, shift uint, key K) (next *node[K, V], removed bool) {
	switch {
	case n == nil:
		return nil, false
	case n.isLeaf():
		return n.withoutKey(hash, key)
	}

	bit := slotBit(hash, shift)
	if n.bitmap&bit == 0 {
		return n, false
	}
	i := n.index(bit)
	kid, ok := n.kids[i].remove(hash, shift+levelBits, key)
	switch {
	case !ok:
		return n, false
	case kid == nil && len(n.kids) == 1:
		return nil, true
	case kid == nil && len(n.kids) == 2 && n.kids[1-i].isLeaf():
		return n.kids[1-i], true
	case kid == nil:
		return &node[K, V]{bitmap: n.bitmap &^ bit, kids: slices.Delete(slices.Clone(n.kids), i, i+1)}, true
	case len(n.kids) == 1 && kid.isLeaf():
		return kid, true
	}
	kids := slices.Clone(n.kids)
	kids[i] = kid
	return &node[K, V]{bitmap: n.bitmap, kids: kids}, true
}

// changes yields every entry in the trie, including deletion markers.
func (n *node[K, V]) changes(yield func(change[K, V]) bool) bool {
	switch {
	case n == nil:
		return true
	case n.isLeaf():
		if !yield(n.first) {
			return false
		}
		for _, c := range n.more {
			if !yield(c) {
				return false
			}
		}
		return true
	}
	for _, kid := range n.kids {
		if !kid.changes(yield) {
			return false
		}
	}
	return true
}

// find returns the entry for key if the leaf n holds it.
func (n *node[K, V]) find(hash uint64, key K) (change[K, V], bool) {
	if n.hash != hash {
		return change[K, V]{}, false
	}
	if n.first.key == key {
		return n.first, true
	}
	for _, c := range n.more {
		if c.key == key {
			return c, true
		}
	}
	return change[K, V]{}, false
}

// withChange returns a copy of the leaf n holding c in place of any entry for c.key. added reports whether c.key
// was not in n.
func (n *node[K, V]) withChange(c change[K, V]) (next *node[K, V], added bool) {
	if n.first.key == c.key {
		return &node[K, V]{hash: n.hash, first: c, more: n.more}, false
	}
	more := slices.Clone(n.more)
	for i, old := range more {
		if old.key == c.key {
			more[i] = c
			return &node[K, V]{hash: n.hash, first: n.first, more: more}, false
		}
	}
	return &node[K, V]{hash: n.hash, first: n.first, more: append(more, c)}, true
}

// withoutKey returns a copy of the leaf n without key, or nil if key was its only entry. removed reports whether n
// held key; if not, n is returned unchanged.
func (n *node[K, V]) withoutKey(hash uint64, key K) (next *node[K, V], removed bool) {
	if n.hash != hash {
		return n, false
	}
	if n.first.key == key {
		if len(n.more) == 0 {
			return nil, true
		}
		// more is shared, not copied: a leaf never appends to a slice it did not allocate.
		return &node[K, V]{hash: n.hash, first: n.more[0], more: n.more[1:]}, true
	}
	i := slices.IndexFunc(n.more, func(c change[K, V]) bool { return c.key == key })
	if i < 0 {
		return n, false
	}
	return &node[K, V]{hash: n.hash, first: n.first, more: slices.Delete(slices.Clone(n.more), i, i+1)}, true
}
