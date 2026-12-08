//go:build performance && (linux || darwin || freebsd)

package mirror

import "testing"

// TestCachedAllocationBudgets reuses the benchmarks so the gate measures exactly
// the same warm reconciliation work, without parsing formatted benchmark text.
// Run separately from race/coverage instrumentation: both affect allocations.
func TestCachedAllocationBudgets(t *testing.T) {
	for _, tc := range []struct {
		name      string
		benchmark func(*testing.B)
		budget    int64
	}{
		{"Cached64MiB", BenchmarkCached64MiB, 2 << 20},
		{"CachedSmallFiles", BenchmarkCachedSmallFiles, 8 << 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := testing.Benchmark(tc.benchmark)
			if result.N == 0 {
				t.Fatal("benchmark did not complete any iterations")
			}
			t.Logf("Benchmark%s\t%s\t%s; budget %d B/op", tc.name, result.String(), result.MemString(), tc.budget)
			if actual := result.AllocedBytesPerOp(); actual > tc.budget {
				t.Errorf("allocation budget exceeded: %d B/op > %d B/op", actual, tc.budget)
			}
		})
	}
}
