package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/anishmit/discordgo-bot/internal/poker"
)

// Matches against the bot are played against Slumbot (slumbot.com), Eric Jackson's heads-up no-limit hold'em bot. Its
// server deals every hand 200 big blinds deep, stacks starting over each hand, so a match goes to the first player to
// win a whole stack.
const (
	slumbotStack = 20000
	slumbotSmall = 50
	slumbotBig   = 100
)

var (
	slumbotURL    = "https://slumbot.com/slumbot/api/"
	slumbotClient = &http.Client{Timeout: 15 * time.Second}
	// slumbotRetry is how long to wait before asking Slumbot again after it didn't answer, doubling up to a minute.
	slumbotRetry = 2 * time.Second
)

// A slumbotHand is Slumbot's answer: the hand's moves so far, the player's cards and the board, and once the hand is
// over, Slumbot's cards and what the player won.
type slumbotHand struct {
	Token     string   `json:"token"`
	Action    string   `json:"action"`
	ClientPos int      `json:"client_pos"`
	Hole      []string `json:"hole_cards"`
	Board     []string `json:"board"`
	BotHole   []string `json:"bot_hole_cards"`
	Winnings  *int     `json:"winnings"`
	Error     string   `json:"error_msg"`
}

// errSlumbotRefused is Slumbot turning a request down, which asking again won't change, unlike it not answering.
var errSlumbotRefused = errors.New("slumbot refused")

func slumbotCall(endpoint string, request map[string]string) (slumbotHand, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return slumbotHand{}, err
	}
	resp, err := slumbotClient.Post(slumbotURL+endpoint, "application/json", bytes.NewReader(body))
	if err != nil {
		return slumbotHand{}, err
	}
	defer resp.Body.Close()
	var hand slumbotHand
	decodeErr := json.NewDecoder(resp.Body).Decode(&hand)
	switch {
	case hand.Error != "":
		return hand, fmt.Errorf("%w: %s", errSlumbotRefused, hand.Error)
	case resp.StatusCode >= 500 || decodeErr != nil:
		return hand, fmt.Errorf("slumbot answered %s", resp.Status)
	case resp.StatusCode != http.StatusOK:
		return hand, fmt.Errorf("%w: %s", errSlumbotRefused, resp.Status)
	}
	return hand, nil
}

// A slumbotMove is a move in Slumbot's notation: the street it's on and, for a bet or raise, the total it makes the
// player's bet on that street.
type slumbotMove struct {
	street int
	action poker.Action
	to     int
}

// slumbotMoves reads a hand's moves from Slumbot's action string, like "b200c/kb300c/kk/": k checks, c calls, f folds,
// bN bets or raises to N, and a slash starts the next street.
func slumbotMoves(action string) ([]slumbotMove, error) {
	var moves []slumbotMove
	street := 0
	for i := 0; i < len(action); i++ {
		m := slumbotMove{street: street}
		switch action[i] {
		case '/':
			street++
			continue
		case 'k':
			m.action = poker.Check
		case 'c':
			m.action = poker.Call
		case 'f':
			m.action = poker.Fold
		case 'b':
			j := i + 1
			for j < len(action) && action[j] >= '0' && action[j] <= '9' {
				j++
			}
			to, err := strconv.Atoi(action[i+1 : j])
			if err != nil {
				return nil, fmt.Errorf("slumbot: bad bet in %q", action)
			}
			m.action, m.to = poker.Raise, to
			i = j - 1
		default:
			return nil, fmt.Errorf("slumbot: unknown move in %q", action)
		}
		moves = append(moves, m)
	}
	return moves, nil
}

// slumbotIncr writes a move the way Slumbot reads it.
func slumbotIncr(action poker.Action, to int) string {
	switch action {
	case poker.Fold:
		return "f"
	case poker.Check:
		return "k"
	case poker.Call:
		return "c"
	}
	return "b" + strconv.Itoa(to)
}

// slumbotCards reads cards written like "Td".
func slumbotCards(codes []string) ([]poker.Card, error) {
	cards := make([]poker.Card, len(codes))
	for n, code := range codes {
		if err := cards[n].UnmarshalText([]byte(strings.Replace(code, "T", "10", 1))); err != nil {
			return nil, err
		}
	}
	return cards, nil
}

// slumbotRules is how a match against Slumbot is played.
func slumbotRules() string {
	return fmt.Sprintf("-# Every hand starts at %s chips each, blinds %d/%d · first to win %s takes the match", pokerThousands(slumbotStack), slumbotSmall, slumbotBig, pokerThousands(slumbotStack))
}

// pokerThousands writes a number with commas, like 20,000.
func pokerThousands(n int) string {
	text := strconv.Itoa(n)
	if n < 0 {
		return "−" + pokerThousands(-n)
	}
	for i := len(text) - 3; i > 0; i -= 3 {
		text = text[:i] + "," + text[i:]
	}
	return text
}
