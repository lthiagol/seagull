package runtime

import "testing"

// TestLogTailBounds: a tail <= 0 is the default, and no read goes past the
// maximum.
func TestLogTailBounds(t *testing.T) {
	cases := map[int]int{0: DefaultLogTail, -3: DefaultLogTail, 5: 5, MaxLogTail: MaxLogTail, 5000: MaxLogTail}
	for in, want := range cases {
		if got := LogTail(in); got != want {
			t.Errorf("LogTail(%d) = %d, want %d", in, got, want)
		}
	}
}
