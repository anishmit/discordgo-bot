package poker

import (
	_ "embed"
	"encoding/binary"
	"math"
	"sync"
)

// preflop.bin holds, for the 169 kinds of starting hand, the equity of every kind against every other with all the
// chips in before the flop, then the heads-up push/fold Nash equilibrium at every effective stack from
// PushFoldMin to PushFoldMax big blinds in tenths: how often the button shoves each kind, then how often the big
// blind calls a shove with it. TestWritePreflop works it out and writes it.
//
//go:embed preflop.bin
var preflopData []byte

const (
	kinds = 169
	// PushFoldMin and PushFoldMax are the effective stacks, in big blinds, the push/fold chart covers.
	PushFoldMin, PushFoldMax = 1.0, 20.0
	pushFoldDepths           = int((PushFoldMax-PushFoldMin)*10) + 1
)

// kindOf places a starting hand in a 13 by 13 grid, pairs on the diagonal, suited hands above it and offsuit hands
// below, numbered row by row.
func kindOf(hole [2]Card) int {
	high, low := hole[0].rank(), hole[1].rank()
	if high < low {
		high, low = low, high
	}
	if hole[0].suit() == hole[1].suit() {
		return high*13 + low
	}
	return low*13 + high
}

var preflop struct {
	once sync.Once
	// combos lists the two-card combinations of each kind.
	combos [kinds][][2]Card
	// equity is each kind's share of the pot against each other kind, all in before the flop.
	equity [kinds][kinds]float64
	// shove and call are the equilibrium's frequencies at each depth.
	shove, call [pushFoldDepths][kinds]float64
}

// kindCombos lists the two-card combinations of every kind of starting hand.
func kindCombos() (combos [kinds][][2]Card) {
	for a := range Card(52) {
		for b := a + 1; b < 52; b++ {
			k := kindOf([2]Card{a, b})
			combos[k] = append(combos[k], [2]Card{a, b})
		}
	}
	return combos
}

func loadPreflop() {
	preflop.combos = kindCombos()
	data := preflopData
	for i := range kinds {
		for j := range kinds {
			preflop.equity[i][j] = float64(binary.LittleEndian.Uint16(data)) / math.MaxUint16
			data = data[2:]
		}
	}
	for d := range pushFoldDepths {
		for k := range kinds {
			preflop.shove[d][k] = float64(data[k]) / math.MaxUint8
			preflop.call[d][k] = float64(data[kinds+k]) / math.MaxUint8
		}
		data = data[2*kinds:]
	}
}

// A PushFold is what the heads-up push/fold Nash equilibrium does with a hand at an effective stack, when the
// button can only go all in or fold and the big blind can only call or fold.
type PushFold struct {
	// Stack is the effective stack in big blinds, to the tenth the chart uses.
	Stack float64
	// Shove and Call are whether the chart shoves the hand on the button and calls a shove with it in the big
	// blind, and ShoveRange and CallRange the shares of starting hands it does each with.
	Shove, Call           bool
	ShoveRange, CallRange float64
	// ShoveGain is what shoving the hand wins on average over folding it against the chart's calls, and CallGain
	// what calling a shove with it wins over folding against the chart's shoves, both in big blinds.
	ShoveGain, CallGain float64
}

// PushFoldOf looks a hand up in the push/fold chart, false when the effective stack is outside it.
func PushFoldOf(hole [2]Card, stack float64) (PushFold, bool) {
	tenths := math.Round(stack * 10)
	if tenths < PushFoldMin*10 || tenths > PushFoldMax*10 {
		return PushFold{}, false
	}
	preflop.once.Do(loadPreflop)
	d, k, s := int(tenths-PushFoldMin*10), kindOf(hole), tenths/10
	shove, call := &preflop.shove[d], &preflop.call[d]
	pf := PushFold{Stack: s, Shove: shove[k] >= 0.5, Call: call[k] >= 0.5}
	var faced, shoved, winShove, winCall float64
	for j := range kinds {
		pf.ShoveRange += shove[j] * float64(len(preflop.combos[j])) / 1326
		pf.CallRange += call[j] * float64(len(preflop.combos[j])) / 1326
		open := 0.0
		for _, c := range preflop.combos[j] {
			if c[0] != hole[0] && c[0] != hole[1] && c[1] != hole[0] && c[1] != hole[1] {
				open++
			}
		}
		showdown := preflop.equity[k][j]*2*s - s
		faced += open
		winShove += open * ((1-call[j])*1 + call[j]*showdown)
		shoved += open * shove[j]
		winCall += open * shove[j] * showdown
	}
	pf.ShoveGain = winShove/faced + 0.5
	if shoved > 0 {
		pf.CallGain = winCall/shoved + 1
	}
	return pf, true
}
