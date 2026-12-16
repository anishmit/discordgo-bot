package poker

import (
	"encoding/binary"
	"math"
	"math/rand/v2"
	"os"
	"runtime"
	"sync"
	"testing"
)

const (
	preflopSamples = 30000
	nashIterations = 3000
)

// TestWritePreflop works out the preflop equities and the push/fold chart that preflop.bin holds.
func TestWritePreflop(t *testing.T) {
	path := os.Getenv("POKER_WRITE_PREFLOP")
	if path == "" {
		t.Skip("set POKER_WRITE_PREFLOP to the file to write")
	}
	combos := kindCombos()
	equity := preflopEquities(&combos)
	var pairs [kinds][kinds]float64
	for i := range kinds {
		for j := range kinds {
			for _, a := range combos[i] {
				for _, b := range combos[j] {
					if a[0] != b[0] && a[0] != b[1] && a[1] != b[0] && a[1] != b[1] {
						pairs[i][j]++
					}
				}
			}
		}
	}
	shoves, calls := make([][kinds]float64, pushFoldDepths), make([][kinds]float64, pushFoldDepths)
	parallel(pushFoldDepths, func(d int) {
		shoves[d], calls[d] = pushFoldNash(&equity, &pairs, PushFoldMin+float64(d)/10)
	})
	var out []byte
	for i := range kinds {
		for j := range kinds {
			out = binary.LittleEndian.AppendUint16(out, uint16(math.Round(equity[i][j]*math.MaxUint16)))
		}
	}
	for d := range pushFoldDepths {
		for _, f := range shoves[d] {
			out = append(out, uint8(math.Round(f*math.MaxUint8)))
		}
		for _, f := range calls[d] {
			out = append(out, uint8(math.Round(f*math.MaxUint8)))
		}
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
}

// parallel runs work for 0 to n-1 across every processor.
func parallel(n int, work func(int)) {
	jobs := make(chan int)
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for i := range jobs {
				work(i)
			}
		})
	}
	for i := range n {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
}

// preflopEquities samples each kind of starting hand against each other, all in before the flop.
func preflopEquities(combos *[kinds][][2]Card) (equity [kinds][kinds]float64) {
	parallel(kinds, func(i int) {
		rng := rand.New(rand.NewPCG(uint64(i), 1))
		for j := i; j < kinds; j++ {
			if i == j {
				equity[i][j] = 0.5
				continue
			}
			var won float64
			deck, mine, theirs := make([]Card, 0, 52), make([]Card, 7), make([]Card, 7)
			for range preflopSamples {
				a := combos[i][rng.IntN(len(combos[i]))]
				b := combos[j][rng.IntN(len(combos[j]))]
				for b[0] == a[0] || b[0] == a[1] || b[1] == a[0] || b[1] == a[1] {
					b = combos[j][rng.IntN(len(combos[j]))]
				}
				deck = deck[:0]
				for c := range Card(52) {
					if c != a[0] && c != a[1] && c != b[0] && c != b[1] {
						deck = append(deck, c)
					}
				}
				for k := range 5 {
					n := k + rng.IntN(len(deck)-k)
					deck[k], deck[n] = deck[n], deck[k]
				}
				copy(mine, a[:])
				copy(theirs, b[:])
				copy(mine[2:], deck[:5])
				copy(theirs[2:], deck[:5])
				switch x, y := strength(mine), strength(theirs); {
				case x > y:
					won++
				case x == y:
					won += 0.5
				}
			}
			equity[i][j] = won / preflopSamples
			equity[j][i] = 1 - equity[i][j]
		}
	})
	return equity
}

// pushFoldNash finds the heads-up push/fold equilibrium at an effective stack of s big blinds by fictitious play:
// each side keeps answering the other's average play with its best response. pairs counts how many combinations of
// each kind can face each combination of each other kind.
func pushFoldNash(equity, pairs *[kinds][kinds]float64, s float64) (shove, call [kinds]float64) {
	for i := range shove {
		shove[i] = 1
	}
	for t := 1; t <= nashIterations; t++ {
		for j := range kinds {
			var win, faced float64
			for i := range kinds {
				w := pairs[i][j] * shove[i]
				win += w * (equity[j][i]*2*s - s)
				faced += w
			}
			best := 0.0
			if faced > 0 && win/faced > -1 {
				best = 1
			}
			call[j] += (best - call[j]) / float64(t)
		}
		for i := range kinds {
			var win, faced float64
			for j := range kinds {
				w := pairs[i][j]
				win += w * ((1 - call[j]) + call[j]*(equity[i][j]*2*s-s))
				faced += w
			}
			best := 0.0
			if win/faced > -0.5 {
				best = 1
			}
			shove[i] += (best - shove[i]) / float64(t+1)
		}
	}
	return shove, call
}

func TestPushFold(t *testing.T) {
	hand := func(cards string) [2]Card { return [2]Card(parseCards(t, cards)) }
	preflop.once.Do(loadPreflop)
	for _, c := range []struct {
		a, b       string
		want, give float64
	}{{"As Ah", "Ks Kh", 0.82, 0.01}, {"As Ks", "Qh Qd", 0.46, 0.015}, {"2c 2d", "As Kh", 0.525, 0.015}, {"Ah Kh", "Ad Kd", 0.5, 0.001}} {
		if e := preflop.equity[kindOf(hand(c.a))][kindOf(hand(c.b))]; math.Abs(e-c.want) > c.give {
			t.Errorf("%s against %s should win about %.3f, got %.3f", c.a, c.b, c.want, e)
		}
	}
	last := 1.0
	for _, s := range []float64{2, 5, 10, 15, 20} {
		aces, _ := PushFoldOf(hand("As Ah"), s)
		trash, _ := PushFoldOf(hand("3c 2d"), s)
		if !aces.Shove || !aces.Call || aces.ShoveGain <= 0 || aces.CallGain <= 0 || trash.Call && s > 2 {
			t.Errorf("at %.0f big blinds the chart shoves and calls with aces, and doesn't call with three-two: %+v %+v", s, aces, trash)
		}
		if aces.ShoveRange >= last || s >= 5 && aces.CallRange >= aces.ShoveRange {
			t.Errorf("deeper stacks shove fewer hands, and from 5 big blinds fewer hands call a shove than make one: %.0f big blinds shoves %.3f, calls %.3f", s, aces.ShoveRange, aces.CallRange)
		}
		last = aces.ShoveRange
		t.Logf("%2.0f big blinds: shove %.1f%%, call %.1f%%", s, 100*aces.ShoveRange, 100*aces.CallRange)
	}
	if _, ok := PushFoldOf(hand("As Ah"), 25); ok {
		t.Error("the chart stops at 20 big blinds")
	}
}
