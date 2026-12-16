package handlers

import (
	"bytes"
	"context"
	_ "embed"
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

//go:embed poker.html
var pokerPage string

var pokerTemplates = template.Must(template.New("poker").Parse(pokerPage))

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
}

type pokerTableView struct {
	Hand, Small, Big, Pot int
	BlindsUp              bool
	Board                 []pokerCardView
	Slots                 []struct{}
	Seats                 []pokerSeatView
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

type pokerHandView struct {
	Hand  int
	What  string
	Cards []pokerCardView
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

func (t *pokerTable) tableView() pokerTableView {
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
	for seat, s := range g.Seats {
		v := pokerSeatView{
			Seat:    seat,
			Side:    [...]string{"top", "bottom"}[seat],
			Name:    t.names[seat],
			Initial: pokerInitial(t.names[seat]),
			Avatar:  t.avatars[seat],
			Stack:   s.Stack,
			Bet:     s.Bet,
			AllIn:   s.Stack == 0,
			Dealer:  seat == g.Button,
			Turn:    seat == g.ToAct,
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

func (t *pokerTable) handView(seat int) pokerHandView {
	g := t.game
	return pokerHandView{
		Hand:  g.Hands,
		What:  pokerCapitalize(poker.Describe(g.Seats[seat].Cards, g.Board)),
		Cards: pokerCardViews(g.Seats[seat].Cards[:]...),
	}
}

func (t *pokerTable) resultView() pokerResultView {
	g := t.game
	if t.scores == nil {
		scores := g.Scores()
		t.scores = &scores
	}
	view := pokerResultView{
		Winner: t.names[g.Winner],
		Reason: fmt.Sprintf("%s ran out of chips on hand %d", t.names[1-g.Winner], g.Hands),
		Last:   t.lastView(g.Last),
	}
	if t.conceded {
		view.Reason = fmt.Sprintf("%s conceded on hand %d", t.names[1-g.Winner], g.Hands)
		view.Last = nil
	}
	for seat, score := range t.scores {
		v := pokerScoreView{Name: t.names[seat], Won: seat == g.Winner, Good: score.Good, Total: score.Total}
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
