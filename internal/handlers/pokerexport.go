package handlers

import (
	"encoding/json"
	"log"
	"time"

	"github.com/anishmit/discordgo-bot/internal/poker"
)

// pokerExport is a match as JSON: who played, and every hand's cards, moves and result. Seats are 0 and 1, cards
// are written like "As" and "Td", and amounts are in chips.
type pokerExport struct {
	Match    int64                `json:"match"`
	Started  string               `json:"started"`
	Ended    string               `json:"ended"`
	Players  [2]pokerExportPlayer `json:"players"`
	Winner   int                  `json:"winner"`
	Conceded bool                 `json:"conceded"`
	Hands    []pokerExportHand    `json:"hands"`
}

type pokerExportPlayer struct {
	Seat int    `json:"seat"`
	Name string `json:"name"`
	Bot  bool   `json:"bot,omitempty"`
}

// pokerExportHand is one hand. Stacks are what each seat had as it began, Won what each took from the pot, and Net
// what each gained or lost.
type pokerExportHand struct {
	Hand     int                 `json:"hand"`
	Blinds   [2]int              `json:"blinds"`
	Button   int                 `json:"button"`
	Stacks   [2]int              `json:"stacks"`
	Cards    [2][2]string        `json:"cards"`
	Board    []string            `json:"board"`
	Actions  []pokerExportAction `json:"actions"`
	Showdown bool                `json:"showdown"`
	Won      [2]int              `json:"won"`
	Net      [2]int              `json:"net"`
}

// pokerExportAction is a blind or a move. Amount is the chips it put in and To the seat's total bet on the street
// after it.
type pokerExportAction struct {
	Street string `json:"street"`
	Seat   int    `json:"seat"`
	Action string `json:"action"`
	Amount int    `json:"amount,omitempty"`
	To     int    `json:"to,omitempty"`
	AllIn  bool   `json:"allIn,omitempty"`
}

func pokerExportOf(game *pokerGame) []byte {
	export := pokerExport{
		Match:    game.ID,
		Started:  time.UnixMilli(game.Started).UTC().Format(time.RFC3339),
		Ended:    time.UnixMilli(game.Ended).UTC().Format(time.RFC3339),
		Winner:   game.Winner,
		Conceded: game.Conceded,
		Hands:    []pokerExportHand{},
	}
	for seat, p := range game.Players {
		export.Players[seat] = pokerExportPlayer{seat, p.Name, bool(p.Bot)}
	}
	for n, start := range pokerStarts(game) {
		h := game.Hands[n]
		hand := pokerExportHand{Hand: h.Number, Blinds: [2]int{h.Small, h.Big}, Button: h.Button, Stacks: start, Board: []string{}, Showdown: h.Showdown, Won: h.Won}
		for seat := range hand.Cards {
			hand.Cards[seat] = [2]string{pokerCardCode(h.Cards[seat][0]), pokerCardCode(h.Cards[seat][1])}
			hand.Net[seat] = h.Stacks[seat] - start[seat]
		}
		for _, c := range h.Board {
			hand.Board = append(hand.Board, pokerCardCode(c))
		}
		small, big := min(h.Small, start[h.Button]), min(h.Big, start[1-h.Button])
		hand.Actions = append(hand.Actions,
			pokerExportAction{"preflop", h.Button, "small blind", small, small, small == start[h.Button]},
			pokerExportAction{"preflop", 1 - h.Button, "big blind", big, big, big == start[1-h.Button]},
		)
		for _, s := range poker.Spots(h, start) {
			a := pokerExportAction{Street: [...]string{"preflop", "flop", "turn", "river"}[s.Street], Seat: s.Seat, AllIn: s.AllIn}
			switch s.Action {
			case poker.Fold:
				a.Action = "fold"
			case poker.Check:
				a.Action = "check"
			case poker.Call:
				a.Action, a.Amount, a.To = "call", s.Amount, s.Bets[s.Seat]+s.Amount
			case poker.Bet, poker.Raise:
				a.Action, a.Amount, a.To = "bet", s.Amount-s.Bets[s.Seat], s.Amount
				if s.Action == poker.Raise {
					a.Action = "raise"
				}
			}
			hand.Actions = append(hand.Actions, a)
		}
		export.Hands = append(export.Hands, hand)
	}
	data, err := json.MarshalIndent(export, "", "  ")
	if err != nil {
		log.Println("Error writing poker match as JSON", err)
		return []byte("{}")
	}
	return data
}

// pokerCardCode writes a card the way hand histories do, like "As" or "Td".
func pokerCardCode(c poker.Card) string {
	rank, suit := c.Face()
	if rank == "10" {
		rank = "T"
	}
	return rank + suit
}
