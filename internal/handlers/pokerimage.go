package handlers

import (
	"bytes"
	"context"
	"embed"
	"fmt"
	"html/template"
	"math"
	"slices"
	"sync"
	"time"
	"unicode"

	"github.com/chromedp/chromedp"

	"github.com/anishmit/discordgo-bot/internal/poker"
)

const pokerRenderTimeout = 20 * time.Second

// pokerReady waits for the fonts and avatars, since the screenshot would otherwise catch them still loading.
const pokerReady = `(async () => {
	for (const link of document.querySelectorAll("link[rel=stylesheet]")) {
		if (!link.sheet) await new Promise(done => { link.addEventListener("load", done); link.addEventListener("error", done); });
	}
	document.body.offsetHeight;
	await document.fonts.ready;
	await Promise.all([...document.images].map(img => img.complete || new Promise(done => {
		img.addEventListener("load", done);
		img.addEventListener("error", done);
	})));
})()`

//go:embed poker.html pokersite.html
var pokerFiles embed.FS

var pokerTemplates = template.Must(template.ParseFS(pokerFiles, "*.html"))

var (
	pokerTabMu     sync.Mutex
	pokerTab       context.Context
	pokerTabCancel context.CancelFunc
)

type pokerCardView struct {
	Rank, Suit string
}

type pokerSeatView struct {
	Seat          int
	Side          string
	Name, Initial string
	Avatar        string
	Stack, Bet    int
	AllIn         bool
	Dealer, Turn  bool
	Tag, TagClass string
	Cards         []pokerCardView
	Hidden        bool
}

type pokerTableView struct {
	Hand, Small, Big, Pot int
	BlindsUp              bool
	Board                 []pokerCardView
	Slots                 []struct{}
	Seats                 []pokerSeatView
	Holding               string
	Last                  *pokerLastView
}

type pokerShownHand struct {
	Name  string
	Cards []pokerCardView
}

type pokerLastView struct {
	Folder, Winner, With string
	Won                  int
	Split                bool
	Players              []pokerShownHand
	Board                []pokerCardView
}

type pokerScoreView struct {
	Name               string
	Won                bool
	Good, Total, Score int
	Color, Dash        string
}

type pokerResultView struct {
	Winner, Reason string
	Scores         []pokerScoreView
	Last           *pokerLastView
}

func pokerRender(name string, data any) ([]byte, error) {
	var page bytes.Buffer
	if err := pokerTemplates.ExecuteTemplate(&page, name, data); err != nil {
		return nil, err
	}
	pokerTabMu.Lock()
	defer pokerTabMu.Unlock()
	if pokerTab == nil {
		browserOnce.Do(func() {
			browserCtx, _ = chromedp.NewContext(context.Background())
		})
		pokerTab, pokerTabCancel = chromedp.NewContext(browserCtx)
		// The first action opens the tab, and chromedp closes it when that action's context ends, so this one has no deadline.
		if err := chromedp.Do(pokerTab, chromedp.Navigate("about:blank")); err != nil {
			pokerCloseTab()
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(pokerTab, pokerRenderTimeout)
	defer cancel()
	err := chromedp.Do(ctx, setDocumentContent(page.String()), chromedp.Evaluate[chromedp.Void](pokerReady, chromedp.EvalAwaitPromise))
	var png []byte
	if err == nil {
		// A "#poker" selector searches the page's text too, finds it in the CSS, and waits forever for that to show.
		png, err = chromedp.Run(ctx, chromedp.ScreenshotScale(chromedp.ID("poker"), 2))
	}
	if err != nil {
		pokerCloseTab()
	}
	return png, err
}

// pokerCloseTab must be called with pokerTabMu held. The next drawing opens a fresh tab.
func pokerCloseTab() {
	pokerTabCancel()
	pokerTab, pokerTabCancel = nil, nil
}

func pokerCardViews(cards ...poker.Card) []pokerCardView {
	views := make([]pokerCardView, len(cards))
	for n, c := range cards {
		views[n].Rank, views[n].Suit = c.Face()
	}
	return views
}

func pokerCapitalize(text string) string {
	for _, r := range text {
		return string(unicode.ToUpper(r)) + text[len(string(r)):]
	}
	return text
}

func pokerInitial(name string) string {
	for _, r := range name {
		return string(unicode.ToUpper(r))
	}
	return "?"
}

// tableView is the table as viewer sees it: sitting at the bottom, with their own cards face up. A viewer of -1
// isn't playing and sees neither player's cards.
func (t *pokerTable) tableView(viewer int) pokerTableView {
	g := t.game
	small, big := g.Blinds()
	view := pokerTableView{
		Hand:     g.Hands,
		Small:    small,
		Big:      big,
		Pot:      g.Pot(),
		BlindsUp: g.BlindsRose(),
		Board:    pokerCardViews(g.Board...),
		Slots:    make([]struct{}, 5-len(g.Board)),
		Last:     t.lastView(g.Last),
	}
	if viewer >= 0 {
		view.Holding = pokerCapitalize(poker.Describe(g.Seats[viewer].Cards, g.Board))
	}
	bottom := max(viewer, 0)
	for _, seat := range [2]int{1 - bottom, bottom} {
		s := g.Seats[seat]
		v := pokerSeatView{
			Seat:    seat,
			Side:    "top",
			Name:    t.names[seat],
			Initial: pokerInitial(t.names[seat]),
			Avatar:  t.avatars[seat],
			Stack:   s.Stack,
			Bet:     s.Bet,
			AllIn:   s.Stack == 0,
			Dealer:  seat == g.Button,
			Turn:    seat == g.ToAct,
			Hidden:  seat != viewer,
		}
		if seat == bottom {
			v.Side = "bottom"
		}
		if seat == viewer {
			v.Cards = pokerCardViews(s.Cards[:]...)
		}
		for _, m := range slices.Backward(g.Moves) {
			if m.Street != g.Street {
				break
			}
			if m.Seat == seat {
				v.Tag, v.TagClass = pokerTag(m)
				break
			}
		}
		view.Seats = append(view.Seats, v)
	}
	return view
}

func pokerTag(m poker.Move) (string, string) {
	switch m.Action {
	case poker.Check:
		return "Check", "check"
	case poker.Call:
		return fmt.Sprintf("Call %d", m.Amount), "call"
	case poker.Bet:
		return fmt.Sprintf("Bet %d", m.Amount), "raise"
	}
	return fmt.Sprintf("Raise %d", m.Amount), "raise"
}

func (t *pokerTable) lastView(r *poker.Result) *pokerLastView {
	if r == nil {
		return nil
	}
	if !r.Showdown {
		fold := r.Moves[len(r.Moves)-1]
		return &pokerLastView{Folder: t.names[fold.Seat], Winner: t.names[1-fold.Seat], Won: r.Won[1-fold.Seat]}
	}
	view := &pokerLastView{Board: pokerCardViews(r.Board...)}
	for seat := range r.Cards {
		view.Players = append(view.Players, pokerShownHand{t.names[seat], pokerCardViews(r.Cards[seat][:]...)})
	}
	if r.Won[0] > 0 && r.Won[1] > 0 {
		view.Split, view.Won, view.With = true, r.Won[0]+r.Won[1], r.Best[0].String()
		return view
	}
	w := pokerWinner(r)
	view.Winner, view.Won, view.With = t.names[w], r.Won[w], r.Best[w].String()
	if kicker := r.Best[w].Kicker(r.Best[1-w]); kicker != "" {
		view.With += ", " + kicker
	}
	return view
}

func (t *pokerTable) resultView(game *pokerGame) pokerResultView {
	view := pokerResultView{
		Winner: t.names[game.Winner],
		Reason: fmt.Sprintf("%s ran out of chips on hand %d", t.names[1-game.Winner], len(game.Hands)),
	}
	if game.Conceded {
		view.Reason = fmt.Sprintf("%s conceded on hand %d", t.names[1-game.Winner], len(game.Hands)+1)
	} else if n := len(game.Hands); n > 0 {
		view.Last = t.lastView(game.Hands[n-1])
	}
	for seat, score := range poker.Tally(game.Judgments) {
		v := pokerScoreView{Name: t.names[seat], Won: seat == game.Winner, Good: score.Good, Total: score.Total}
		if score.Total > 0 {
			v.Score = (100*score.Good + score.Total/2) / score.Total
			v.Dash = fmt.Sprintf("%.1f", 2*math.Pi*36*float64(v.Score)/100)
			switch {
			case v.Score >= 70:
				v.Color = "#23a55a"
			case v.Score >= 40:
				v.Color = "#f0b232"
			default:
				v.Color = "#f23f43"
			}
		}
		view.Scores = append(view.Scores, v)
	}
	return view
}
