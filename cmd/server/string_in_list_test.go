package main

import (
	"fmt"
	"strings"
	"testing"
)

// The list has few lengths, holds every value and never fewer placeholders
// than values.
func TestStringInList(t *testing.T) {
	for n, want := range map[int]int{1: 1, 2: 2, 3: 4, 5: 8, 257: resolvedPathBatchSize, 500: 500, 501: 501} {
		vals := make([]string, n)
		for i := range vals {
			vals[i] = fmt.Sprint(i)
		}
		placeholders, args := stringInList(vals)
		if len(args) != want || strings.Count(placeholders, "?") != want || strings.Count(placeholders, ",") != want-1 {
			t.Fatalf("%d values: %d arguments, placeholders %q; want %d", n, len(args), placeholders, want)
		}
		for i, a := range args {
			if a != vals[min(i, n-1)] {
				t.Fatalf("%d values: argument %d is %v", n, i, a)
			}
		}
	}
}
