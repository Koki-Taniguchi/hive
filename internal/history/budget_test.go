package history

import "testing"

func TestHistoryRoom(t *testing.T) {
	for _, tc := range []struct{ promptBytes, window, want int }{
		{0, 0, 95744}, {0, 1, -255}, {1, -1, 95743}, {256, 1024, 0}, {257, 1024, -1}, {255, 1024, 1},
	} {
		if got := historyRoom(tc.promptBytes, tc.window); got != tc.want {
			t.Fatal(tc, got)
		}
	}
}

func TestHistoryCeilingAfterReservations(t *testing.T) {
	for _, tc := range []struct{ room, limit, want int }{
		{-1, 0, -1}, {0, 1024, 0}, {20000, 0, 20000}, {90000, 0, 64000}, {15000, 0, 15000},
		{64001, 64001, 64000}, {5000, 4000, 4000}, {4000, 5000, 4000},
	} {
		if got := historyLimit(tc.room, tc.limit); got != tc.want {
			t.Fatal(tc, got)
		}
	}
	if got := budgetFor("🐝", 1024, 1000); got != 252 {
		t.Fatal(got)
	}
}
