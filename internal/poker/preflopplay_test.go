package poker

import (
	"math"
	"os"
	"testing"
)

// TestWritePreflopPlay works out the solution preflop_play.bin holds.
func TestWritePreflopPlay(t *testing.T) {
	path := os.Getenv("POKER_WRITE_PREFLOP_PLAY")
	if path == "" {
		t.Skip("set POKER_WRITE_PREFLOP_PLAY to the file to write")
	}
	ones := make([]float64, kinds)
	for i := range ones {
		ones[i] = 1
	}
	solutions := make([][][]float64, len(playDepths))
	parallel(len(playDepths), func(d int) {
		depth := playDepths[d]
		c := solvePreflop(depth, preflopStart(depth), [2][]float64{ones, ones}, playIterations)
		for i, n := range c.nodes {
			if n.kind == choice {
				solutions[d] = append(solutions[d], c.average(i))
			}
		}
	})
	var out []byte
	for _, nodes := range solutions {
		for _, avg := range nodes {
			for _, f := range avg {
				out = append(out, uint8(math.Round(f*math.MaxUint8)))
			}
		}
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestSolverFindsPushFold solves the game where the button can only go all in or fold and the big blind can only call
// or fold, and checks the solver lands on the push/fold chart.
func TestSolverFindsPushFold(t *testing.T) {
	preflop.once.Do(loadPreflop)
	for _, stack := range []float64{5, 10, 15} {
		nodes := []tnode{
			{kind: choice, actor: 0, moves: []tmove{{action: Fold}, {action: Raise, to: stack}}, next: []int{1, 2}},
			{kind: folded, pot: 1.5, put: [2]float64{0.5, 1}, folder: 0},
			{kind: choice, actor: 1, moves: []tmove{{action: Fold}, {action: Call}}, next: []int{3, 4}},
			{kind: folded, pot: stack + 1, put: [2]float64{stack, 1}, folder: 1},
			{kind: showdown, pot: 2 * stack, put: [2]float64{stack, stack}},
		}
		ones := make([]float64, kinds)
		for i := range ones {
			ones[i] = 1
		}
		c := newCFR(nodes, kinds, preflopEval(stack), [2][]float64{ones, ones})
		c.run(2000)
		shove, call := c.average(0), c.average(2)
		d := int(math.Round((stack - PushFoldMin) * 10))
		var off, all float64
		for k := range kinds {
			w := float64(len(preflop.combos[k]))
			all += 2 * w
			off += w * math.Abs(shove[kinds+k]-preflop.shove[d][k])
			off += w * math.Abs(call[kinds+k]-preflop.call[d][k])
		}
		if off/all > 0.02 {
			t.Errorf("at %v big blinds the solver is %.1f%% off the push/fold chart", stack, 100*off/all)
		}
	}
}
