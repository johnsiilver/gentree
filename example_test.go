package gentree_test

import (
	"fmt"

	"github.com/johnsiilver/gentree"
)

func Example() {
	prod := gentree.New[string, int]()
	prod.Set("replicas", 3)
	prod.Set("timeout", 30)

	// Fork is O(1): nothing is copied, however large prod is.
	canary := prod.Fork()
	canary.Set("replicas", 1)
	canary.Delete("timeout")
	canary.Set("debug", 1)

	// Each branch sees only its own writes.
	fmt.Println(prod.Get("replicas"))
	fmt.Println(canary.Get("replicas"))
	fmt.Println(canary.Get("timeout"))

	// All captures a snapshot: writes made after the call, even inside the loop, are not seen.
	entries := prod.All()
	prod.Set("added-later", 1)
	n := 0
	for range entries {
		n++
	}
	fmt.Println(n)

	// Output:
	// 3 true
	// 1 true
	// 0 false
	// 2
}
