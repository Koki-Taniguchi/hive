package journal

import "testing"

func TestWorkspaceLeases(t *testing.T) {
	ctx := t.Context()
	dir := testHome(t)
	a, b := openTest(t, dir), openTest(t, dir)
	for _, exclusive := range []bool{false, true} {
		release, held, err := a.TryWorkspace(ctx, "/work", exclusive)
		if err != nil || !held {
			t.Fatal(err)
		}
		for _, write := range []bool{false, true} {
			free, ok, err := b.TryWorkspace(ctx, "/work/.", write)
			if err != nil || ok == (exclusive || write) {
				t.Fatal(exclusive, write, ok, err)
			}
			if ok {
				free()
			}
		}
		other, ok, err := b.TryWorkspace(ctx, "/other", true)
		if err != nil || !ok {
			t.Fatal(err)
		}
		other()
		release()
	}
}
