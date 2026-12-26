package workspace

import (
	"math/rand"
	"strings"
	"testing"
)

// reconstruct verifies a diff script against both sides: context+del lines
// in order are the old side, context+add lines are the new side.
func reconstruct(t *testing.T, oldLines, newLines []string, lines []DiffLine) {
	t.Helper()
	var gotOld, gotNew []string
	for _, l := range lines {
		switch l.Kind {
		case DiffContext:
			gotOld = append(gotOld, l.Text)
			gotNew = append(gotNew, l.Text)
		case DiffDel:
			gotOld = append(gotOld, l.Text)
		case DiffAdd:
			gotNew = append(gotNew, l.Text)
		default:
			t.Fatalf("unknown diff kind %q", l.Kind)
		}
	}
	if strings.Join(gotOld, "\x00") != strings.Join(oldLines, "\x00") {
		t.Fatalf("old side does not reconstruct:\n got %q\nwant %q", gotOld, oldLines)
	}
	if strings.Join(gotNew, "\x00") != strings.Join(newLines, "\x00") {
		t.Fatalf("new side does not reconstruct:\n got %q\nwant %q", gotNew, newLines)
	}
}

// bruteLCS is an independent quadratic LCS length used to check that the
// production script is a shortest one.
func bruteLCS(a, b []string) int {
	dp := make([][]int, len(a)+1)
	for i := range dp {
		dp[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	return dp[0][0]
}

func checkShortest(t *testing.T, a, b []string, lines []DiffLine) {
	t.Helper()
	reconstruct(t, a, b, lines)
	edits := 0
	for _, l := range lines {
		if l.Kind != DiffContext {
			edits++
		}
	}
	if want := len(a) + len(b) - 2*bruteLCS(a, b); edits != want {
		t.Fatalf("edits=%d want shortest %d (a=%d lines b=%d lines)", edits, want, len(a), len(b))
	}
}

// Line-count differences straddling the Myers depth cap (511/512/513) must
// all produce the same optimal script as the DP path.
func TestDiffMyersDepthBoundary(t *testing.T) {
	for _, extra := range []int{510, 511, 512, 513, 600} {
		shared := []string{"s1", "s2", "s3"}
		var a, b []string
		for i := 0; i < extra; i++ {
			a = append(a, "extra")
		}
		a = append(a, shared...)
		b = append(b, shared...)
		checkShortest(t, a, b, lcsDiff(a, b))
		// And mirrored (insertions instead of deletions).
		checkShortest(t, b, a, lcsDiff(b, a))
	}
}

func TestDiffSkewAndRewriteAndSparse(t *testing.T) {
	skewA := append([]string{"before"}, make([]string, 3899)...)
	for i := range skewA {
		skewA[i] = "before"
	}
	skewB := make([]string, 10)
	for i := range skewB {
		skewB[i] = "after"
	}
	checkShortest(t, skewA, skewB, lcsDiff(skewA, skewB))

	rewriteA := make([]string, 600)
	rewriteB := make([]string, 600)
	for i := range rewriteA {
		rewriteA[i], rewriteB[i] = "before", "after"
	}
	checkShortest(t, rewriteA, rewriteB, lcsDiff(rewriteA, rewriteB))

	sparseA := append([]string{"old"}, make([]string, 598)...)
	for i := 1; i < 599; i++ {
		sparseA[i] = "common"
	}
	sparseA = append(sparseA, "last")
	sparseB := append([]string{"new"}, make([]string, 598)...)
	for i := 1; i < 599; i++ {
		sparseB[i] = "common"
	}
	sparseB = append(sparseB, "end")
	got := CompareTexts(strings.Join(sparseA, "\n")+"\n", strings.Join(sparseB, "\n")+"\n")
	if got.ComparisonSkipped || got.Truncated {
		t.Fatalf("sparse comparison skipped: %+v", got)
	}
	reconstruct(t, sparseA, sparseB, got.Lines)
}

// A total rewrite (no common line within Myers' depth) takes the disjoint
// fast path: every old line deleted, every new line added — still a
// shortest script, verified by reconstruction and brute-force LCS length.
func TestDiffDisjointRewriteFastPath(t *testing.T) {
	for _, tc := range []struct {
		name string
		a, b []string
	}{
		{"rewrite600", repeatLines("before", 600), repeatLines("after", 600)},
		{"skew", repeatLines("before", 3900), repeatLines("after", 10)},
		{"distinct", repeatLines("a1", 300), repeatLines("b1", 300)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkShortest(t, tc.a, tc.b, lcsDiff(tc.a, tc.b))
		})
	}
	// One common line anywhere keeps the DP path honest.
	a := append(repeatLines("before", 300), "shared")
	b := append([]string{"shared"}, repeatLines("after", 300)...)
	checkShortest(t, a, b, lcsDiff(a, b))
}

func repeatLines(s string, n int) []string {
	lines := make([]string, n)
	for i := range lines {
		lines[i] = s
	}
	return lines
}

func TestDiffRandomSmallCases(t *testing.T) {
	rng := rand.New(rand.NewSource(20261226))
	alphabet := []string{"", "a", "b", "common", "héllo", "a"}
	for iter := 0; iter < 200; iter++ {
		mk := func() []string {
			n := rng.Intn(13)
			lines := make([]string, n)
			for i := range lines {
				lines[i] = alphabet[rng.Intn(len(alphabet))]
			}
			return lines
		}
		a, b := mk(), mk()
		checkShortest(t, a, b, lcsDiff(a, b))
	}
}

func TestDiffEmptySidesAndTruncationFlag(t *testing.T) {
	if got := CompareTexts("", "x\ny\n"); len(got.Lines) != 2 {
		t.Fatalf("empty old: %+v", got)
	}
	reconstruct(t, nil, []string{"x", "y"}, CompareTexts("", "x\ny\n").Lines)
	reconstruct(t, []string{"x", "y"}, nil, CompareTexts("x\ny\n", "").Lines)

	big := strings.Repeat("line\n", MaxDiffLines+5)
	got := CompareTexts(big, "line\n")
	if !got.Truncated || !got.ComparisonSkipped {
		t.Fatalf("oversized input not flagged: truncated=%t skipped=%t", got.Truncated, got.ComparisonSkipped)
	}
	if len(got.Lines) > MaxDiffLines {
		t.Fatalf("preview lines unbounded: %d", len(got.Lines))
	}
}
