package app

import (
	"fmt"
	"testing"
)

// BenchmarkReconcileRenamedNumstatMixed is half diff-paired renames and half
// stand-alone add/delete pairs. Reconciliation must stay linear in the
// rename count (one reverse-index build, keyed lookups), not quadratic.
func BenchmarkReconcileRenamedNumstatMixed(b *testing.B) {
	for _, n := range []int{256, 512, 1024, 2048, 4096} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			from := map[string]string{}
			merged := map[string]string{}
			dels := map[string]int{}
			adds := map[string]int{}
			paths := map[string]bool{}
			for i := range n {
				src, dst := fmt.Sprintf("a%05d", i), fmt.Sprintf("b%05d", i)
				from[dst] = src
				paths[dst] = true
				if i%2 == 0 {
					merged[dst] = src
				} else {
					adds[dst] = 1
					dels[src] = 2
				}
			}
			b.ReportAllocs()
			for b.Loop() {
				extra, conflict := reconcileRenamedNumstat(from, paths, adds, dels, merged, false, false)
				if len(extra) != n/2 || extra["b00001"] != 2 || conflict {
					b.Fatal("counts")
				}
			}
		})
	}
}

// BenchmarkReconcileRenamedNumstatAllPaired is the fully diff-paired control:
// nothing is merged and nothing conflicts.
func BenchmarkReconcileRenamedNumstatAllPaired(b *testing.B) {
	for _, n := range []int{256, 4096} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			from := map[string]string{}
			merged := map[string]string{}
			paths := map[string]bool{}
			for i := range n {
				src, dst := fmt.Sprintf("a%05d", i), fmt.Sprintf("b%05d", i)
				from[dst] = src
				merged[dst] = src
				paths[dst] = true
			}
			b.ReportAllocs()
			for b.Loop() {
				extra, conflict := reconcileRenamedNumstat(from, paths, nil, nil, merged, false, false)
				if len(extra) != 0 || conflict {
					b.Fatal("counts")
				}
			}
		})
	}
}

// BenchmarkReconcileRenamedNumstatNoMatch has status renames with no diff
// records at all: the indexes are still built (linearly) and nothing merges.
func BenchmarkReconcileRenamedNumstatNoMatch(b *testing.B) {
	for _, n := range []int{256, 4096} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			from := map[string]string{}
			paths := map[string]bool{}
			for i := range n {
				src, dst := fmt.Sprintf("a%05d", i), fmt.Sprintf("b%05d", i)
				from[dst] = src
				paths[dst] = true
			}
			b.ReportAllocs()
			for b.Loop() {
				extra, conflict := reconcileRenamedNumstat(from, paths, nil, nil, nil, false, false)
				if len(extra) != 0 || conflict {
					b.Fatal("counts")
				}
			}
		})
	}
}

// BenchmarkReconcileRenamedNumstatZero is the no-renames control: it must
// return before allocating any index.
func BenchmarkReconcileRenamedNumstatZero(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		extra, conflict := reconcileRenamedNumstat(nil, nil, nil, nil, nil, false, false)
		if len(extra) != 0 || conflict {
			b.Fatal("counts")
		}
	}
}
