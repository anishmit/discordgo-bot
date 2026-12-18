package poker

import (
	"math"
	"math/rand/v2"
	"slices"
	"testing"
)

// TestShowdownShares checks the sorted sums against comparing every pair of hands.
func TestShowdownShares(t *testing.T) {
	rng := rand.New(rand.NewPCG(5, 6))
	for _, size := range []int{3, 4, 5} {
		for trial := range 2 {
			deck := rng.Perm(52)
			board := make([]Card, size)
			for i := range board {
				board[i] = Card(deck[i])
			}
			if trial == 0 && size == 5 {
				board = []Card{0, 1, 2, 3, 4} // a board full of ties
			}
			s := newComboSpace(board)
			outs := s.runouts(1)
			outs = outs[:min(len(outs), 3)]
			opp := make([]float64, len(s.cards))
			for i := range opp {
				opp[i] = rng.Float64()
			}
			share, seen := make([]float64, len(s.cards)), make([]float64, len(s.cards))
			for _, r := range outs {
				s.showdownShares(r, opp, share, seen)
			}
			wantShare, wantSeen := make([]float64, len(s.cards)), make([]float64, len(s.cards))
			for _, r := range outs {
				alive := make([]bool, len(s.cards))
				for _, x := range r.order {
					alive[x] = true
				}
				full := slices.Clone(board)
				// Recover the runout's cards from a hand it rules out.
				var gone [52]bool
				for x, c := range s.cards {
					if !alive[x] {
						for _, d := range c {
							still := false
							for y, e := range s.cards {
								if alive[y] && (e[0] == d || e[1] == d) {
									still = true
									break
								}
							}
							if !still {
								gone[d] = true
							}
						}
					}
				}
				for c := range Card(52) {
					if gone[c] {
						full = append(full, c)
					}
				}
				for x, a := range s.cards {
					if !alive[x] {
						continue
					}
					mine := strength(slices.Concat(a[:], full))
					for y, b := range s.cards {
						if !alive[y] || a[0] == b[0] || a[0] == b[1] || a[1] == b[0] || a[1] == b[1] {
							continue
						}
						theirs := strength(slices.Concat(b[:], full))
						wantSeen[x] += opp[y]
						switch {
						case mine > theirs:
							wantShare[x] += opp[y]
						case mine == theirs:
							wantShare[x] += opp[y] / 2
						}
					}
				}
			}
			for x := range share {
				if math.Abs(share[x]-wantShare[x]) > 1e-6 || math.Abs(seen[x]-wantSeen[x]) > 1e-6 {
					t.Fatalf("board %v hand %v: share %v want %v, seen %v want %v", board, s.cards[x], share[x], wantShare[x], seen[x], wantSeen[x])
				}
			}
		}
	}
}

// TestPreflopPlaySize checks the written solution covers every node of every depth's tree exactly.
func TestPreflopPlaySize(t *testing.T) {
	want := 0
	for _, depth := range playDepths {
		for _, n := range preflopTree(depth, preflopStart(depth)) {
			if n.kind == choice {
				want += len(n.moves) * kinds
			}
		}
	}
	if len(preflopPlayData) != want {
		t.Fatalf("preflop_play.bin has %d bytes, the trees need %d", len(preflopPlayData), want)
	}
}
