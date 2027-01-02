package decision

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// flagRow is one line of a decision table over yes/no inputs: 'y', 'n', or '-' when the input
// does not matter.
type flagRow[T any] struct {
	flags string
	want  T
}

// forEachFlags runs check on every combination of the inputs with the result its row expects.
// The rows must cover each combination once: a hole or an overlap fails the test.
func forEachFlags[T any](t *testing.T, rows []flagRow[T], check func(t *testing.T, flags []bool, want T)) {
	t.Helper()
	width := len(rows[0].flags)
	seen := map[string]bool{}
	for _, row := range rows {
		require.Len(t, row.flags, width)
		require.Empty(t, strings.Trim(row.flags, "yn-"), "a row holds only y, n and -")
		for _, combination := range expandFlags(row.flags) {
			require.False(t, seen[combination], "two rows cover %s", combination)
			seen[combination] = true
			flags := make([]bool, width)
			for i := range combination {
				flags[i] = combination[i] == 'y'
			}
			t.Run(combination, func(t *testing.T) { check(t, flags, row.want) })
		}
	}
	require.Len(t, seen, 1<<width, "the rows must cover every combination")
}

func expandFlags(pattern string) []string {
	i := strings.IndexByte(pattern, '-')
	if i < 0 {
		return []string{pattern}
	}
	return append(
		expandFlags(pattern[:i]+"y"+pattern[i+1:]),
		expandFlags(pattern[:i]+"n"+pattern[i+1:])...)
}
