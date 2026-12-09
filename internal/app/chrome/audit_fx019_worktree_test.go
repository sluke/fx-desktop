package chrome

import (
	"fmt"
	"strings"
	"testing"
)

func BenchmarkAuditFx019AskDialogKey(b *testing.B) {
	for _, size := range []int{4 << 10, 64 << 10, 1 << 20} {
		output := strings.Repeat("a", size)
		b.Run(fmt.Sprintf("%dKiB", size>>10), func(b *testing.B) {
			host, shell := testHost()
			host.Actions.Ask = func(string) {}
			shell.AskOpen = true
			shell.AskOutput = output
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if askDialogDynamicKey(host, shell, themeKey{}) == "closed" {
					b.Fatal("Ask dialog unexpectedly closed")
				}
			}
		})
	}
}
