package tiny

import "testing"

func TestAdd(t *testing.T) {
	for name, tc := range map[string][3]int{"small": {1, 2, 3}, "zero": {0, 0, 0}} {
		t.Run(name, func(t *testing.T) {
			if got := Add(tc[0], tc[1]); got != tc[2] {
				t.Fatalf("Add = %d, want %d", got, tc[2])
			}
		})
	}
}

func TestSkipped(t *testing.T) { t.Skip("not today") }
