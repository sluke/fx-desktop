package workspace

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func BenchmarkClassifyUnifiedDiff(b *testing.B) {
	for _, lines := range []int{100, MaxUnifiedDiffLines, (1 << 20) / len("+x\n"), 1_000_000, 4_000_000} {
		b.Run(fmt.Sprint(lines), func(b *testing.B) {
			input := strings.Repeat("+x\n", lines)
			b.SetBytes(int64(len(input)))
			b.ReportAllocs()
			for b.Loop() {
				ClassifyUnifiedDiff(input)
			}
		})
	}
}

func BenchmarkCompareTextsLCS(b *testing.B) {
	const n = 600
	var oldB, newB strings.Builder
	for i := 0; i < n; i++ {
		if i%5 == 0 {
			fmt.Fprintf(&oldB, "old-line-%d\n", i)
			fmt.Fprintf(&newB, "new-line-%d\n", i)
		} else {
			fmt.Fprintf(&oldB, "shared-line-%d\n", i)
			fmt.Fprintf(&newB, "shared-line-%d\n", i)
		}
	}
	oldText, newText := oldB.String(), newB.String()
	b.ReportAllocs()
	for b.Loop() {
		d := CompareTexts(oldText, newText)
		if d.ComparisonSkipped || len(d.Lines) == 0 {
			b.Fatal("unexpected skipped LCS comparison")
		}
	}
}

// splitForProperty is the reference line grammar. Only the final separator
// is discarded, so interior and trailing blank records remain observable.
func splitForProperty(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

func FuzzUnifiedDiffPrefix(f *testing.F) {
	f.Add("")
	f.Add("\n")
	f.Add("a\r\n\r\n")
	f.Add("@@ -1,2 +1,2 @@\n---payload\n+++payload\n context\n")
	f.Add(strings.Repeat("+line\n", MaxUnifiedDiffLines+1))
	f.Add(strings.Repeat(" same\n", MaxUnifiedDiffLines-1) + "\n\nnext")
	f.Fuzz(func(t *testing.T, text string) {
		records := splitForProperty(text)
		lines, omitted := ClassifyUnifiedDiff(text)
		visible := min(len(records), MaxUnifiedDiffLines)
		if len(lines) != visible || omitted != len(records)-visible {
			t.Fatalf("visible=%d omitted=%d for %d records", len(lines), omitted, len(records))
		}
		for i := range lines {
			if lines[i].Text != strings.TrimRight(records[i], "\r") {
				t.Fatalf("line %d = %q, source %q", i, lines[i].Text, records[i])
			}
		}
		if omitted > 0 {
			prefix := strings.Join(records[:visible], "\n") + "\n"
			want, cut := ClassifyUnifiedDiff(prefix)
			if cut != 0 || !slices.Equal(lines, want) {
				t.Fatal("dropping the suffix changed the classified prefix")
			}
		}
	})
}

// The oracle solves edit distance directly on prefixes. CompareTexts uses
// a longest common subsequence over the unmatched middle instead.
func insertDeleteDistance(old, next []string) int {
	row := make([]int, len(next)+1)
	for j := range row {
		row[j] = j
	}
	for i, before := range old {
		diag := row[0]
		row[0] = i + 1
		for j, after := range next {
			above := row[j+1]
			if before == after {
				row[j+1] = diag
			} else {
				row[j+1] = 1 + min(above, row[j])
			}
			diag = above
		}
	}
	return row[len(next)]
}

func FuzzCompareTextsReplay(f *testing.F) {
	f.Add("", "")
	f.Add("tail\n", "tail")
	f.Add("same\n\n", "same\n")
	f.Add("a\nb\na\n", "b\na\na\n")
	f.Add("start\nremove\nend", "start\ninsert\nend")
	f.Fuzz(func(t *testing.T, before, after string) {
		// Keep the independent distance oracle small and exercise the exact
		// comparison branch rather than the bounded preview branch.
		if len(before) > 256 || len(after) > 256 {
			t.Skip()
		}
		diff := CompareTexts(before, after)
		if diff.Truncated || diff.ComparisonSkipped {
			t.Fatal("an in-budget comparison returned a preview")
		}
		old, next := splitForProperty(before), splitForProperty(after)
		var replayOld, replayNext []string
		edits := 0
		for _, line := range diff.Lines {
			switch line.Kind {
			case DiffContext:
				replayOld = append(replayOld, line.Text)
				replayNext = append(replayNext, line.Text)
			case DiffAdd:
				replayNext = append(replayNext, line.Text)
				edits++
			case DiffDel:
				replayOld = append(replayOld, line.Text)
				edits++
			default:
				t.Fatalf("unknown diff kind %q", line.Kind)
			}
		}
		if !slices.Equal(old, replayOld) || !slices.Equal(next, replayNext) {
			t.Fatal("the diff cannot reconstruct its inputs")
		}
		if want := insertDeleteDistance(old, next); edits != want {
			t.Fatalf("got %d edits, want the optimum %d", edits, want)
		}
	})
}
