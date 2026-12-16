package handlers

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"log"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/jackc/pgx/v5"

	"github.com/anishmit/discordgo-bot/internal/database"
	"github.com/anishmit/discordgo-bot/internal/poker"
)

const (
	pokerPrefix = "poker"
	// Discord takes followups on an interaction for 15 minutes.
	pokerFollowupWindow = 14 * time.Minute
	pokerDBTimeout      = 2500 * time.Millisecond
	pokerLeaderboardLen = 15
)

const (
	createPokerSQL = `CREATE TABLE IF NOT EXISTS poker_matches (
	id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	winner_id bigint NOT NULL,
	loser_id bigint NOT NULL,
	hands integer NOT NULL,
	timestamp_ms bigint NOT NULL
)`
	insertPokerMatchSQL       = `INSERT INTO poker_matches (winner_id, loser_id, hands, timestamp_ms) VALUES ($1, $2, $3, $4)`
	selectPokerLeaderboardSQL = `SELECT user_id, count(*) FILTER (WHERE won) AS wins, count(*) FILTER (WHERE NOT won) AS losses
FROM (SELECT winner_id AS user_id, true AS won FROM poker_matches UNION ALL SELECT loser_id, false FROM poker_matches) results
GROUP BY user_id
ORDER BY wins DESC, losses, user_id
LIMIT $1`
)

var (
	pokerStreets = [...]string{"Preflop", "Flop", "Turn", "River"}

	pokerTablesMu sync.Mutex
	pokerTables   = map[string]*pokerTable{}
	pokerPlaying  = map[string]bool{}
)

type pokerTable struct {
	id        string
	s         *discordgo.Session
	channelID string
	players   [2]string
	names     [2]string
	avatars   [2]string
	posts     chan struct{}

	mu   sync.Mutex
	game *poker.Game
	// seq goes up with every change, and the action buttons carry it so a click on an old table is refused.
	seq      int
	conceded bool
	closed   bool
	// latest is each player's last interaction, whose token can send them private followups for a while.
	latest [2]*discordgo.Interaction
	// hands are the private messages showing each player their cards, so each can go when a newer one is sent.
	hands  [2]pokerMessage
	scores *[2]poker.Score
}

type pokerMessage struct {
	interaction *discordgo.Interaction
	id          string
}

type pokerStanding struct {
	UserID int64
	Wins   int64
	Losses int64
}

func init() {
	registerReadyHandler(pokerReadyHandler)
	registerCommandHandler("poker", pokerCommandHandler)
	registerComponentHandler(pokerPrefix, pokerComponentHandler)
	registerModalHandler(pokerPrefix, pokerModalHandler)
}

func pokerReadyHandler(s *discordgo.Session, r *discordgo.Ready) {
	if _, err := database.Pool.Exec(context.Background(), createPokerSQL); err != nil {
		log.Println("Error creating poker matches table", err)
	}
}

func pokerCommandHandler(s *discordgo.Session, i *discordgo.InteractionCreate) {
	switch option := i.ApplicationCommandData().Options[0]; option.Name {
	case "challenge":
		pokerChallenge(s, i, option.Options[0].UserValue(nil))
	case "leaderboard":
		pokerLeaderboard(s, i)
	}
}

func pokerChallenge(s *discordgo.Session, i *discordgo.InteractionCreate, opponent *discordgo.User) {
	nick := ""
	if resolved := i.ApplicationCommandData().Resolved; resolved != nil {
		if user := resolved.Users[opponent.ID]; user != nil {
			opponent = user
		}
		if member := resolved.Members[opponent.ID]; member != nil {
			nick = member.Nick
		}
	}
	challenger := interactionUserID(i)
	switch {
	case opponent.ID == challenger:
		pokerReply(s, i, "You can't challenge yourself.")
	case opponent.Bot:
		pokerReply(s, i, "Bots can't play.")
	case pokerBusy(challenger):
		pokerReply(s, i, "You're already in a match.")
	case pokerBusy(opponent.ID):
		pokerReply(s, i, "<@%s> is already in a match.", opponent.ID)
	case !pokerCanPost(s, i.ChannelID):
		pokerReply(s, i, "I need permission to send messages here to deal the game.")
	default:
		pokerOpen(s, i, opponent, nick)
	}
}

func pokerCanPost(s *discordgo.Session, channelID string) bool {
	need := int64(discordgo.PermissionViewChannel | discordgo.PermissionSendMessages)
	if channel, err := s.State.Channel(channelID); err == nil && channel.IsThread() {
		channelID, need = channel.ParentID, discordgo.PermissionViewChannel|discordgo.PermissionSendMessagesInThreads
	}
	perms, err := s.State.UserChannelPermissions(s.State.User.ID, channelID)
	return err != nil || perms&need == need
}

func pokerOpen(s *discordgo.Session, i *discordgo.InteractionCreate, opponent *discordgo.User, opponentNick string) {
	challenger, challengerNick := i.User, ""
	if i.Member != nil {
		challenger, challengerNick = i.Member.User, i.Member.Nick
	}
	t := &pokerTable{
		id:        i.ID,
		s:         s,
		channelID: i.ChannelID,
		players:   [2]string{challenger.ID, opponent.ID},
		names:     [2]string{cmp.Or(challengerNick, challenger.DisplayName()), cmp.Or(opponentNick, opponent.DisplayName())},
		avatars:   [2]string{challenger.AvatarURL("128"), opponent.AvatarURL("128")},
		posts:     make(chan struct{}, 1),
	}
	t.latest[0] = i.Interaction
	t.mu.Lock()
	defer t.mu.Unlock()
	pokerTablesMu.Lock()
	pokerTables[t.id] = t
	pokerTablesMu.Unlock()

	err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Flags:           discordgo.MessageFlagsIsComponentsV2,
			AllowedMentions: &discordgo.MessageAllowedMentions{Users: []string{opponent.ID}},
			Components:      t.challengeComponents(),
		},
	})
	if err != nil {
		log.Println("Error responding to interaction", err)
		t.close()
	}
}

func pokerComponentHandler(s *discordgo.Session, i *discordgo.InteractionCreate) {
	pokerHandle(s, i, i.MessageComponentData().CustomID, "")
}

func pokerModalHandler(s *discordgo.Session, i *discordgo.InteractionCreate) {
	data := i.ModalSubmitData()
	pokerHandle(s, i, data.CustomID, pokerModalValue(data))
}

func pokerHandle(s *discordgo.Session, i *discordgo.InteractionCreate, customID, amount string) {
	parts := strings.Split(customID, ":")
	if len(parts) < 3 {
		return
	}
	pokerTablesMu.Lock()
	t := pokerTables[parts[2]]
	pokerTablesMu.Unlock()
	if t == nil {
		pokerReply(s, i, "This game isn't running anymore.")
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		pokerReply(s, i, "This game isn't running anymore.")
		return
	}

	seat := slices.Index(t.players[:], interactionUserID(i))
	action := parts[1]
	if seat >= 0 && action != "raise" {
		t.latest[seat] = i.Interaction
	}
	switch action {
	case "accept":
		t.accept(i, seat)
	case "decline":
		t.decline(i, seat)
	default:
		if t.game == nil || seat < 0 {
			t.reply(i, "You're not playing in this game.")
			return
		}
		switch action {
		case "hand":
			t.showHand(i, seat)
		case "concede":
			t.askConcede(i, seat)
		case "resign":
			t.concede(i, seat)
		default:
			seq := -1
			if len(parts) == 4 {
				if n, err := strconv.Atoi(parts[3]); err == nil {
					seq = n
				}
			}
			t.play(i, seat, action, seq, amount)
		}
	}
}

func (t *pokerTable) accept(i *discordgo.InteractionCreate, seat int) {
	switch {
	case t.game != nil:
		t.reply(i, "The match has already started.")
	case seat == 0:
		t.reply(i, "Waiting for <@%s> to accept.", t.players[1])
	case seat < 0:
		t.reply(i, "This challenge is for <@%s>.", t.players[1])
	default:
		if busy := pokerSit(t.players); busy != "" {
			t.reply(i, "<@%s> is already in a match.", busy)
			return
		}
		t.game = poker.NewGame(rand.IntN(2))
		t.respond(i, pokerNotice("<@%s> accepted <@%s>'s challenge.", t.players[1], t.players[0]))
		go t.post()
		t.changed()
	}
}

func (t *pokerTable) decline(i *discordgo.InteractionCreate, seat int) {
	var notice []discordgo.MessageComponent
	switch {
	case t.game != nil:
		t.reply(i, "The match has already started.")
		return
	case seat == 1:
		notice = pokerNotice("<@%s> declined <@%s>'s challenge.", t.players[1], t.players[0])
	case seat == 0:
		notice = pokerNotice("<@%s> called off the challenge.", t.players[0])
	default:
		t.reply(i, "This challenge is for <@%s>.", t.players[1])
		return
	}
	t.close()
	t.respond(i, notice)
}

func (t *pokerTable) play(i *discordgo.InteractionCreate, seat int, action string, seq int, amount string) {
	g := t.game
	switch {
	case seq != t.seq:
		t.reply(i, "The table changed before that went through.")
		return
	case seat != g.ToAct:
		t.reply(i, "It's not your turn.")
		return
	}
	o := g.Options()
	var err error
	switch action {
	case "fold":
		err = g.Act(seat, poker.Fold, 0)
	case "check":
		err = g.Act(seat, poker.Check, 0)
	case "call":
		err = g.Act(seat, poker.Call, 0)
	case "allin":
		err = g.Act(seat, poker.Raise, o.MaxRaise)
	case "raise":
		t.askAmount(i, o)
		return
	case "amount":
		to, convErr := strconv.Atoi(strings.NewReplacer(",", "", " ", "").Replace(amount))
		if convErr != nil || to < o.MinRaise || to > o.MaxRaise {
			t.reply(i, "Pick an amount from %d to %d.", o.MinRaise, o.MaxRaise)
			return
		}
		err = g.Act(seat, poker.Raise, to)
	default:
		return
	}
	if err != nil {
		t.reply(i, "You can't do that right now.")
		return
	}
	t.changed()
	t.acknowledge(i)
}

func (t *pokerTable) askAmount(i *discordgo.InteractionCreate, o poker.Options) {
	verb := pokerRaiseVerb(t.game)
	label := verb
	if verb == "Raise" {
		label = "Raise to"
	}
	err := t.s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseModal,
		Data: &discordgo.InteractionResponseData{
			CustomID: t.actionID("amount"),
			Title:    verb,
			Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
				discordgo.TextInput{
					CustomID:    "amount",
					Label:       fmt.Sprintf("%s (%d–%d)", label, o.MinRaise, o.MaxRaise),
					Style:       discordgo.TextInputShort,
					Placeholder: strconv.Itoa(o.MinRaise),
					Required:    true,
					MaxLength:   10,
				},
			}}},
		},
	})
	if err != nil {
		log.Println("Error responding to interaction", err)
	}
}

// showHand answers before drawing, since a first drawing can take longer than Discord waits for an answer.
func (t *pokerTable) showHand(i *discordgo.InteractionCreate, seat int) {
	err := t.s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Flags: discordgo.MessageFlagsEphemeral},
	})
	if err != nil {
		log.Println("Error responding to interaction", err)
		return
	}
	view, text := t.handView(seat), t.handText(seat)
	go func() {
		edit := &discordgo.WebhookEdit{AllowedMentions: &discordgo.MessageAllowedMentions{}}
		if image, err := pokerRender("hand", view); err != nil {
			log.Println("Error drawing poker hand", err)
			edit.Content = &text
		} else {
			edit.Files = []*discordgo.File{pokerFile("hand.png", image)}
		}
		if _, err := t.s.InteractionResponseEdit(i.Interaction, edit); err != nil {
			log.Println("Error showing poker hand", err)
			return
		}
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.closed {
			go t.deleteHand(pokerMessage{i.Interaction, "@original"})
			return
		}
		t.replaceHand(seat, pokerMessage{i.Interaction, "@original"})
	}()
}

func (t *pokerTable) askConcede(i *discordgo.InteractionCreate, seat int) {
	err := t.s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Flags:           discordgo.MessageFlagsIsComponentsV2 | discordgo.MessageFlagsEphemeral,
			AllowedMentions: &discordgo.MessageAllowedMentions{},
			Components: []discordgo.MessageComponent{
				pokerText(fmt.Sprintf("Concede the match to <@%s>?", t.players[1-seat])),
				discordgo.ActionsRow{Components: []discordgo.MessageComponent{
					discordgo.Button{Label: "Concede", Style: discordgo.DangerButton, CustomID: t.customID("resign")},
				}},
			},
		},
	})
	if err != nil {
		log.Println("Error responding to interaction", err)
	}
}

func (t *pokerTable) concede(i *discordgo.InteractionCreate, seat int) {
	t.game.Concede(seat)
	t.conceded = true
	t.changed()
	t.respond(i, []discordgo.MessageComponent{pokerText("You conceded the match.")})
}

func (t *pokerTable) changed() {
	t.seq++
	if t.game.Over() {
		t.close()
		winner := t.game.Winner
		go pokerSaveMatch(t.players[winner], t.players[1-winner], t.game.Hands)
	}
	select {
	case t.posts <- struct{}{}:
	default:
	}
}

// post sends the table as a new message after every change, pinging whoever's turn it is, and deletes the one
// before it so the table stays at the bottom of the channel. Changes that come in while a message is sending
// are posted together. If the table can't be drawn, it goes out as text.
func (t *pokerTable) post() {
	previous := ""
	for range t.posts {
		t.mu.Lock()
		over := t.game.Over()
		pinged, turn := t.players[:], -1
		page, view := "result", any(nil)
		var reply *discordgo.Interaction
		var hand pokerHandView
		var handText string
		if over {
			view = t.resultView()
		} else {
			turn = t.game.ToAct
			pinged = t.players[turn : turn+1]
			page, view = "table", t.tableView()
			if t.latest[turn] != nil && !pokerExpired(t.latest[turn]) {
				reply, hand, handText = t.latest[turn], t.handView(turn), t.handText(turn)
			}
		}
		line, text, controls := t.pingLine(), t.textComponents(), t.controls()
		t.mu.Unlock()

		send := &discordgo.MessageSend{
			Flags:           discordgo.MessageFlagsIsComponentsV2,
			AllowedMentions: &discordgo.MessageAllowedMentions{Users: slices.Clone(pinged)},
			Components:      text,
		}
		if image, err := pokerRender(page, view); err != nil {
			log.Println("Error drawing poker table", err)
		} else {
			send.Components = append([]discordgo.MessageComponent{pokerText(line), pokerGallery("table.png")}, controls...)
			send.Files = []*discordgo.File{pokerFile("table.png", image)}
		}
		msg, err := t.s.ChannelMessageSendComplex(t.channelID, send)
		if err != nil {
			log.Println("Error sending poker table", err)
		} else {
			if previous != "" {
				if err := t.s.ChannelMessageDelete(t.channelID, previous); err != nil {
					log.Println("Error deleting old poker table", err)
				}
			}
			previous = msg.ID
		}
		if reply != nil {
			t.sendHand(turn, reply, hand, handText)
		}
		if over {
			t.mu.Lock()
			hands := t.hands
			t.hands = [2]pokerMessage{}
			t.mu.Unlock()
			for _, h := range hands {
				t.deleteHand(h)
			}
			return
		}
	}
}

func (t *pokerTable) sendHand(seat int, reply *discordgo.Interaction, view pokerHandView, text string) {
	params := &discordgo.WebhookParams{Flags: discordgo.MessageFlagsEphemeral, AllowedMentions: &discordgo.MessageAllowedMentions{}}
	if image, err := pokerRender("hand", view); err != nil {
		log.Println("Error drawing poker hand", err)
		params.Content = text
	} else {
		params.Files = []*discordgo.File{pokerFile("hand.png", image)}
	}
	msg, err := t.s.FollowupMessageCreate(reply, true, params)
	if err != nil {
		log.Println("Error sending poker hand", err)
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.replaceHand(seat, pokerMessage{reply, msg.ID})
}

// replaceHand must be called with t.mu held.
func (t *pokerTable) replaceHand(seat int, m pokerMessage) {
	old := t.hands[seat]
	t.hands[seat] = m
	go t.deleteHand(old)
}

func (t *pokerTable) deleteHand(m pokerMessage) {
	if m.interaction == nil || pokerExpired(m.interaction) {
		return
	}
	if err := t.s.FollowupMessageDelete(m.interaction, m.id); err != nil {
		log.Println("Error deleting poker hand", err)
	}
}

func pokerExpired(i *discordgo.Interaction) bool {
	created, err := discordgo.SnowflakeTimestamp(i.ID)
	return err != nil || time.Since(created) > pokerFollowupWindow
}

func (t *pokerTable) close() {
	t.closed = true
	pokerTablesMu.Lock()
	defer pokerTablesMu.Unlock()
	delete(pokerTables, t.id)
	if t.game != nil {
		for _, player := range t.players {
			delete(pokerPlaying, player)
		}
	}
}

func pokerBusy(user string) bool {
	pokerTablesMu.Lock()
	defer pokerTablesMu.Unlock()
	return pokerPlaying[user]
}

func pokerSit(players [2]string) (busy string) {
	pokerTablesMu.Lock()
	defer pokerTablesMu.Unlock()
	for _, player := range players {
		if pokerPlaying[player] {
			return player
		}
	}
	for _, player := range players {
		pokerPlaying[player] = true
	}
	return ""
}

func (t *pokerTable) acknowledge(i *discordgo.InteractionCreate) {
	err := t.s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseDeferredMessageUpdate})
	if err != nil {
		log.Println("Error responding to interaction", err)
	}
}

func (t *pokerTable) respond(i *discordgo.InteractionCreate, components []discordgo.MessageComponent) {
	err := t.s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{
			Flags:           discordgo.MessageFlagsIsComponentsV2,
			AllowedMentions: &discordgo.MessageAllowedMentions{},
			Components:      components,
		},
	})
	if err != nil {
		log.Println("Error responding to interaction", err)
	}
}

func (t *pokerTable) reply(i *discordgo.InteractionCreate, format string, args ...any) {
	pokerReply(t.s, i, format, args...)
}

func (t *pokerTable) customID(action string) string {
	return pokerPrefix + ":" + action + ":" + t.id
}

func (t *pokerTable) actionID(action string) string {
	return t.customID(action) + ":" + strconv.Itoa(t.seq)
}

func (t *pokerTable) challengeComponents() []discordgo.MessageComponent {
	small, big := poker.Blinds(0)
	return []discordgo.MessageComponent{
		pokerText(fmt.Sprintf("## Poker challenge\n<@%s> challenged <@%s> to heads-up Texas hold'em\n-# %d chips each · blinds start at %d/%d and go up every %d hands",
			t.players[0], t.players[1], poker.StartingStack, small, big, poker.HandsPerLevel)),
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "Accept", Style: discordgo.SuccessButton, CustomID: t.customID("accept")},
			discordgo.Button{Label: "Decline", Style: discordgo.DangerButton, CustomID: t.customID("decline")},
		}},
	}
}

func (t *pokerTable) textComponents() []discordgo.MessageComponent {
	if t.game.Over() {
		return t.finalComponents()
	}
	return append([]discordgo.MessageComponent{
		pokerText(t.headline()),
		discordgo.Separator{},
		pokerText(t.tableText()),
		discordgo.Separator{},
		pokerText(t.footer()),
	}, t.controls()...)
}

func (t *pokerTable) controls() []discordgo.MessageComponent {
	if t.game.Over() {
		return nil
	}
	return []discordgo.MessageComponent{
		discordgo.ActionsRow{Components: t.actionButtons()},
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "My hand", Emoji: &discordgo.ComponentEmoji{Name: "🃏"}, Style: discordgo.SecondaryButton, CustomID: t.customID("hand")},
			discordgo.Button{Label: "Concede", Style: discordgo.SecondaryButton, CustomID: t.customID("concede")},
		}},
	}
}

func (t *pokerTable) pingLine() string {
	g := t.game
	if g.Over() {
		return fmt.Sprintf("🏆 <@%s> beat <@%s>", t.players[g.Winner], t.players[1-g.Winner])
	}
	text := fmt.Sprintf("<@%s>'s turn", t.players[g.ToAct])
	switch n := len(g.Moves); {
	case n > 0:
		last := g.Moves[n-1]
		text += " · " + t.moveText(last)
		if last.Street != g.Street {
			text += ", here's the " + strings.ToLower(pokerStreets[g.Street])
		}
	case g.Last != nil:
		text += " · " + t.winnerText(g.Last)
	}
	return text
}

func (t *pokerTable) headline() string {
	g := t.game
	text := fmt.Sprintf("## <@%s>'s turn", t.players[g.ToAct])
	if n := len(g.Moves); n > 0 {
		last := g.Moves[n-1]
		text += "\n" + t.moveText(last)
		if last.Street != g.Street {
			text += ", here's the " + strings.ToLower(pokerStreets[g.Street])
		}
		return text
	}
	if g.Last != nil {
		text += "\n" + t.resultText(g.Last)
	}
	if g.BlindsRose() {
		small, big := g.Blinds()
		text += fmt.Sprintf("\n-# Blinds are up to %d/%d", small, big)
	}
	return text
}

func (t *pokerTable) tableText() string {
	g := t.game
	var b strings.Builder
	if len(g.Board) > 0 {
		fmt.Fprintf(&b, "### %s\n", pokerCards(g.Board...))
	}
	fmt.Fprintf(&b, "**Pot %d** · %s\n", g.Pot(), pokerStreets[g.Street])
	for seat, s := range g.Seats {
		fmt.Fprintf(&b, "\n<@%s> · ", t.players[seat])
		if s.Stack == 0 {
			b.WriteString("**all in**")
		} else {
			fmt.Fprintf(&b, "**%d** chips", s.Stack)
		}
		if s.Bet > 0 {
			fmt.Fprintf(&b, " · bet %d", s.Bet)
		}
		if seat == g.Button {
			b.WriteString(" · dealer")
		}
	}
	return b.String()
}

func (t *pokerTable) footer() string {
	g := t.game
	small, big := g.Blinds()
	text := fmt.Sprintf("-# Hand %d · Blinds %d/%d", g.Hands, small, big)
	if g.Last != nil && len(g.Moves) > 0 {
		text += " · Last hand: " + t.winnerText(g.Last)
	}
	return text
}

func (t *pokerTable) handText(seat int) string {
	cards := t.game.Seats[seat].Cards
	return fmt.Sprintf("Your cards: %s · %s", pokerCards(cards[:]...), poker.Describe(cards, t.game.Board))
}

func (t *pokerTable) finalComponents() []discordgo.MessageComponent {
	g := t.game
	ending := fmt.Sprintf("<@%s> ran out of chips", t.players[1-g.Winner])
	if t.conceded {
		ending = fmt.Sprintf("<@%s> conceded", t.players[1-g.Winner])
	}
	head := fmt.Sprintf("## 🏆 <@%s> wins!\n-# %s on hand %d", t.players[g.Winner], ending, g.Hands)
	if g.Last != nil && !t.conceded {
		head += "\n" + t.resultText(g.Last)
	}
	if t.scores == nil {
		scores := g.Scores()
		t.scores = &scores
	}
	var rating strings.Builder
	rating.WriteString("### How you played")
	for seat, score := range t.scores {
		fmt.Fprintf(&rating, "\n<@%s> · ", t.players[seat])
		if score.Total == 0 {
			rating.WriteString("no decisions to score")
			continue
		}
		fmt.Fprintf(&rating, "**%d**/100 · %d of %d good decisions", (100*score.Good+score.Total/2)/score.Total, score.Good, score.Total)
	}
	rating.WriteString("\n-# Every call, fold, bet and raise, checked against what the other player really had")
	return []discordgo.MessageComponent{pokerText(head), discordgo.Separator{}, pokerText(rating.String())}
}

func (t *pokerTable) actionButtons() []discordgo.MessageComponent {
	g := t.game
	o := g.Options()
	call := discordgo.Button{Label: "Check", Style: discordgo.SuccessButton, CustomID: t.actionID("check")}
	if o.Call > 0 {
		call.Label, call.CustomID = fmt.Sprintf("Call %d", o.Call), t.actionID("call")
		if o.Call == g.Seats[g.ToAct].Stack {
			call.Label += " (all in)"
		}
	}
	allIn := "All in"
	if o.CanRaise {
		allIn = fmt.Sprintf("All in %d", o.MaxRaise)
	}
	return []discordgo.MessageComponent{
		discordgo.Button{Label: "Fold", Style: discordgo.DangerButton, CustomID: t.actionID("fold"), Disabled: o.Call == 0},
		call,
		discordgo.Button{Label: pokerRaiseVerb(g) + "…", Style: discordgo.PrimaryButton, CustomID: t.actionID("raise"), Disabled: !o.CanRaise || o.MinRaise == o.MaxRaise},
		discordgo.Button{Label: allIn, Style: discordgo.PrimaryButton, CustomID: t.actionID("allin"), Disabled: !o.CanRaise},
	}
}

func (t *pokerTable) moveText(m poker.Move) string {
	who := "<@" + t.players[m.Seat] + ">"
	var text string
	switch m.Action {
	case poker.Check:
		text = who + " checked"
	case poker.Call:
		text = fmt.Sprintf("%s called **%d**", who, m.Amount)
	case poker.Bet:
		text = fmt.Sprintf("%s bet **%d**", who, m.Amount)
	case poker.Raise:
		text = fmt.Sprintf("%s raised to **%d**", who, m.Amount)
	}
	if m.AllIn {
		text += " and is all in"
	}
	return text
}

func (t *pokerTable) resultText(r *poker.Result) string {
	if !r.Showdown {
		fold := r.Moves[len(r.Moves)-1]
		return fmt.Sprintf("<@%s> folded, <@%s> won **%d**", t.players[fold.Seat], t.players[1-fold.Seat], r.Won[1-fold.Seat])
	}
	var outcome string
	if r.Won[0] > 0 && r.Won[1] > 0 {
		outcome = fmt.Sprintf("Split pot of **%d**, both with %s", r.Won[0]+r.Won[1], r.Best[0])
	} else {
		w := pokerWinner(r)
		outcome = fmt.Sprintf("<@%s> won **%d** with %s", t.players[w], r.Won[w], r.Best[w])
		if kicker := r.Best[w].Kicker(r.Best[1-w]); kicker != "" {
			outcome += ", " + kicker
		}
	}
	return fmt.Sprintf("%s\n-# <@%s> %s · <@%s> %s · board %s", outcome,
		t.players[0], pokerCards(r.Cards[0][:]...), t.players[1], pokerCards(r.Cards[1][:]...), pokerCards(r.Board...))
}

func (t *pokerTable) winnerText(r *poker.Result) string {
	if r.Won[0] > 0 && r.Won[1] > 0 {
		return fmt.Sprintf("split pot of %d", r.Won[0]+r.Won[1])
	}
	w := pokerWinner(r)
	return fmt.Sprintf("<@%s> won %d", t.players[w], r.Won[w])
}

func pokerWinner(r *poker.Result) int {
	if r.Won[1] > 0 {
		return 1
	}
	return 0
}

func pokerRaiseVerb(g *poker.Game) string {
	if g.Seats[1-g.ToAct].Bet == 0 {
		return "Bet"
	}
	return "Raise"
}

func pokerModalValue(data discordgo.ModalSubmitInteractionData) string {
	for _, c := range data.Components {
		if row, ok := c.(*discordgo.ActionsRow); ok {
			for _, c := range row.Components {
				if input, ok := c.(*discordgo.TextInput); ok {
					return input.Value
				}
			}
		}
	}
	return ""
}

func pokerLeaderboard(s *discordgo.Session, i *discordgo.InteractionCreate) {
	ctx, cancel := context.WithTimeout(context.Background(), pokerDBTimeout)
	defer cancel()
	rows, err := database.Pool.Query(ctx, selectPokerLeaderboardSQL, pokerLeaderboardLen)
	var standings []pokerStanding
	if err == nil {
		standings, err = pgx.CollectRows(rows, pgx.RowToStructByPos[pokerStanding])
	}
	if err != nil {
		log.Println("Error loading poker leaderboard", err)
		pokerReply(s, i, "Couldn't load the leaderboard, try again later.")
		return
	}

	var content strings.Builder
	content.WriteString("## Poker Leaderboard")
	if len(standings) == 0 {
		content.WriteString("\nNobody has finished a match yet.")
	}
	for rank, standing := range standings {
		fmt.Fprintf(&content, "\n%d. <@%d> · **%d** won · %d lost", rank+1, standing.UserID, standing.Wins, standing.Losses)
	}
	err = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Flags:           discordgo.MessageFlagsIsComponentsV2,
			AllowedMentions: &discordgo.MessageAllowedMentions{},
			Components:      []discordgo.MessageComponent{pokerText(content.String())},
		},
	})
	if err != nil {
		log.Println("Error responding to interaction", err)
	}
}

func pokerSaveMatch(winner, loser string, hands int) {
	ctx, cancel := context.WithTimeout(context.Background(), pokerDBTimeout)
	defer cancel()
	if _, err := database.Pool.Exec(ctx, insertPokerMatchSQL, winner, loser, hands, time.Now().UnixMilli()); err != nil {
		log.Println("Error saving poker match", err)
	}
}

func pokerReply(s *discordgo.Session, i *discordgo.InteractionCreate, format string, args ...any) {
	err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Flags:           discordgo.MessageFlagsIsComponentsV2 | discordgo.MessageFlagsEphemeral,
			AllowedMentions: &discordgo.MessageAllowedMentions{},
			Components:      []discordgo.MessageComponent{pokerText(fmt.Sprintf(format, args...))},
		},
	})
	if err != nil {
		log.Println("Error responding to interaction", err)
	}
}

func pokerNotice(format string, args ...any) []discordgo.MessageComponent {
	return []discordgo.MessageComponent{pokerText("## Poker challenge\n" + fmt.Sprintf(format, args...))}
}

func pokerCards(cards ...poker.Card) string {
	texts := make([]string, len(cards))
	for n, c := range cards {
		texts[n] = "`" + c.String() + "`"
	}
	return strings.Join(texts, " ")
}

func pokerFile(name string, png []byte) *discordgo.File {
	return &discordgo.File{Name: name, ContentType: "image/png", Reader: bytes.NewReader(png)}
}

func pokerGallery(name string) discordgo.MediaGallery {
	return discordgo.MediaGallery{Items: []discordgo.MediaGalleryItem{{Media: discordgo.UnfurledMediaItem{URL: "attachment://" + name}}}}
}

func pokerText(text string) discordgo.TextDisplay {
	return discordgo.TextDisplay{Content: text}
}
