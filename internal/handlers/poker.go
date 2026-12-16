package handlers

import (
	"bytes"
	"cmp"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/anishmit/discordgo-bot/internal/poker"
)

const (
	pokerPrefix = "poker"
	// pokerTokenLife is a little under the 15 minutes Discord accepts an interaction's token for.
	pokerTokenLife = 14 * time.Minute
)

var (
	pokerStreets = [...]string{"Preflop", "Flop", "Turn", "River"}

	pokerTablesMu sync.Mutex
	pokerTables   = map[string]*pokerTable{}
	pokerPlaying  = map[string]bool{}
)

// A pokerTable is one challenge and the match it turns into. Each player plays on their own ephemeral table, and
// the only public message is a card that pings whoever's turn it is. The card's button works for anyone: it
// brings a player's table back if they dismissed it, and shows everyone else the game without the players' cards.
type pokerTable struct {
	id      string
	s       *discordgo.Session
	channel string
	players [2]string
	names   [2]string
	avatars [2]string
	posts   chan struct{}

	mu   sync.Mutex
	game *poker.Game
	// seq goes up with every change, and the action buttons carry it so a click on an old table is refused.
	seq int
	// views are the latest interactions whose original response is each player's table. An ephemeral message
	// can only be changed through those, and only while their token lasts.
	views   [2]*discordgo.Interaction
	notices [2]string
	dirty   [2]bool
	mover   int
	repost  bool
	card    string

	started  time.Time
	conceded bool
	closed   bool
}

// pokerScreen is one player's table at a moment, gathered while the table is locked and drawn after.
type pokerScreen struct {
	to       *discordgo.Interaction
	table    pokerTableView
	line     string
	details  string
	controls []discordgo.MessageComponent
}

// pokerEdit lists the message's attachments, since an edit that doesn't would keep the old image beside the new one.
type pokerEdit struct {
	Flags           discordgo.MessageFlags            `json:"flags"`
	Components      []discordgo.MessageComponent      `json:"components"`
	Attachments     []pokerAttachment                 `json:"attachments"`
	AllowedMentions *discordgo.MessageAllowedMentions `json:"allowed_mentions"`
}

type pokerAttachment struct {
	ID       string `json:"id"`
	Filename string `json:"filename"`
}

func init() {
	registerReadyHandler(pokerReadyHandler)
	registerCommandHandler("poker", pokerCommandHandler)
	registerComponentHandler(pokerPrefix, pokerComponentHandler)
	registerModalHandler(pokerPrefix, pokerModalHandler)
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
		id:      i.ID,
		s:       s,
		channel: i.ChannelID,
		players: [2]string{challenger.ID, opponent.ID},
		names:   [2]string{cmp.Or(challengerNick, challenger.DisplayName()), cmp.Or(opponentNick, opponent.DisplayName())},
		avatars: [2]string{challenger.AvatarURL("128"), opponent.AvatarURL("128")},
		posts:   make(chan struct{}, 1),
	}
	t.views[0] = i.Interaction
	t.mu.Lock()
	defer t.mu.Unlock()
	pokerTablesMu.Lock()
	pokerTables[t.id] = t
	pokerTablesMu.Unlock()

	if !t.privately(i, t.challengerNote()) {
		t.close()
		return
	}
	card, err := s.ChannelMessageSendComplex(t.channel, &discordgo.MessageSend{
		Flags:           discordgo.MessageFlagsIsComponentsV2,
		AllowedMentions: &discordgo.MessageAllowedMentions{Users: []string{opponent.ID}},
		Components:      t.challengeCard(),
	})
	if err != nil {
		log.Println("Error sending poker challenge", err)
		t.close()
		go t.edit(i.Interaction, pokerNotice("I couldn't post the challenge in this channel."))
		return
	}
	t.card = card.ID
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
	switch action := parts[1]; action {
	case "open":
		t.open(i, seat)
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

func (t *pokerTable) open(i *discordgo.InteractionCreate, seat int) {
	switch {
	case t.game != nil && seat >= 0:
		if t.think(i) {
			t.views[seat], t.dirty[seat] = i.Interaction, true
			t.signal()
		}
	case t.game != nil:
		t.watch(i)
	case seat == 0:
		if t.privately(i, t.challengerNote()) {
			t.views[0] = i.Interaction
		}
	case seat == 1:
		if t.privately(i, t.challengedNote()) {
			t.views[1] = i.Interaction
		}
	default:
		t.reply(i, "<@%s> challenged <@%s>. Once they accept, you can watch the game from here.", t.players[0], t.players[1])
	}
}

func (t *pokerTable) watch(i *discordgo.InteractionCreate) {
	if !t.think(i) {
		return
	}
	sc := pokerScreen{to: i.Interaction, table: t.tableView(-1), line: t.line(-1), details: t.details(-1)}
	go func() {
		components, files := sc.draw()
		t.edit(sc.to, components, files...)
	}()
}

func (t *pokerTable) accept(i *discordgo.InteractionCreate, seat int) {
	switch {
	case t.game != nil:
		t.reply(i, "The match has already started.")
	case seat != 1:
		t.reply(i, "This challenge is for <@%s>.", t.players[1])
	default:
		if busy := pokerSit(t.players); busy != "" {
			t.reply(i, "<@%s> is already in a match.", busy)
			return
		}
		t.game = poker.NewGame(rand.IntN(2))
		t.started = time.Now()
		t.acknowledge(i)
		t.views[1], t.mover = i.Interaction, 1
		go t.post()
		t.changed()
	}
}

func (t *pokerTable) decline(i *discordgo.InteractionCreate, seat int) {
	var other, public string
	switch {
	case t.game != nil:
		t.reply(i, "The match has already started.")
		return
	case seat == 1:
		t.update(i, pokerNotice("You declined <@%s>'s challenge.", t.players[0]))
		other, public = fmt.Sprintf("<@%s> declined your challenge.", t.players[1]), fmt.Sprintf("<@%s> declined <@%s>'s challenge.", t.players[1], t.players[0])
	case seat == 0:
		t.update(i, pokerNotice("You called off the challenge to <@%s>.", t.players[1]))
		other, public = fmt.Sprintf("<@%s> called off the challenge.", t.players[0]), fmt.Sprintf("<@%s> called off the challenge to <@%s>.", t.players[0], t.players[1])
	default:
		t.reply(i, "This challenge is for <@%s>.", t.players[1])
		return
	}
	t.close()
	view, card := t.views[1-seat], t.card
	go func() {
		if !pokerExpired(view) {
			t.edit(view, pokerNotice("%s", other))
		}
		_, err := t.s.ChannelMessageEditComplex(&discordgo.MessageEdit{
			ID:              card,
			Channel:         t.channel,
			Flags:           discordgo.MessageFlagsIsComponentsV2,
			AllowedMentions: &discordgo.MessageAllowedMentions{},
			Components:      &[]discordgo.MessageComponent{pokerText(public)},
		})
		if err != nil {
			log.Println("Error editing poker challenge", err)
		}
	}()
}

func (t *pokerTable) play(i *discordgo.InteractionCreate, seat int, action string, seq int, amount string) {
	g := t.game
	switch {
	case seq != t.seq:
		t.acknowledge(i)
		t.views[seat], t.dirty[seat] = i.Interaction, true
		t.notices[seat] = "That didn't go through because the table changed."
		t.signal()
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
	t.acknowledge(i)
	t.views[seat], t.mover = i.Interaction, seat
	t.changed()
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

func (t *pokerTable) askConcede(i *discordgo.InteractionCreate, seat int) {
	t.privately(i, []discordgo.MessageComponent{
		pokerText(fmt.Sprintf("Concede the match to <@%s>?", t.players[1-seat])),
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "Concede", Style: discordgo.DangerButton, CustomID: t.customID("resign")},
		}},
	})
}

func (t *pokerTable) concede(i *discordgo.InteractionCreate, seat int) {
	t.game.Concede(seat)
	t.conceded, t.mover = true, seat
	t.changed()
	t.update(i, pokerNotice("You conceded the match."))
}

func (t *pokerTable) changed() {
	t.seq++
	t.dirty, t.repost = [2]bool{true, true}, true
	if t.game.Over() {
		t.close()
	}
	t.signal()
}

func (t *pokerTable) signal() {
	select {
	case t.posts <- struct{}{}:
	default:
	}
}

// post keeps both players' tables and the public card up to date. Changes that come in while it's busy are
// shown together, and a table that can't be drawn is shown as text.
func (t *pokerTable) post() {
	for range t.posts {
		t.mu.Lock()
		if t.game.Over() {
			game, views := t.record(), t.views
			t.mu.Unlock()
			t.finish(game, views)
			return
		}
		var screens []pokerScreen
		for _, seat := range [2]int{t.mover, 1 - t.mover} {
			if t.dirty[seat] && !pokerExpired(t.views[seat]) {
				screens = append(screens, t.screen(seat))
			}
			t.dirty[seat], t.notices[seat] = false, ""
		}
		var card []discordgo.MessageComponent
		if t.repost {
			card = t.turnCard()
		}
		t.repost = false
		actor := t.players[t.game.ToAct]
		t.mu.Unlock()

		var wg sync.WaitGroup
		for _, sc := range screens {
			components, files := sc.draw()
			wg.Go(func() { t.edit(sc.to, components, files...) })
		}
		if card != nil {
			t.replaceCard(card, actor)
		}
		wg.Wait()
	}
}

func (t *pokerTable) finish(game *pokerGame, views [2]*discordgo.Interaction) {
	id, err := pokerSaveGame(game)
	if err != nil {
		log.Println("Error saving poker game", err)
	}
	links := pokerLinks(id)
	image, err := pokerRender("result", t.resultView(game))
	if err != nil {
		log.Println("Error drawing poker result", err)
	}
	var wg sync.WaitGroup
	for seat, view := range views {
		if pokerExpired(view) {
			continue
		}
		line := fmt.Sprintf("**<@%s> won the match**", t.players[game.Winner])
		if seat == game.Winner {
			line = "**You won the match!**"
		}
		components := append([]discordgo.MessageComponent{pokerText(line + "\n" + t.scoresText(game))}, links...)
		var files []*discordgo.File
		if image != nil {
			components = append([]discordgo.MessageComponent{pokerText(line), pokerGallery("result.png")}, links...)
			files = []*discordgo.File{pokerFile("result.png", image)}
		}
		wg.Go(func() { t.edit(view, components, files...) })
	}
	t.replaceCard(t.finalCard(game, links), t.players[:]...)
	wg.Wait()
}

func (t *pokerTable) replaceCard(components []discordgo.MessageComponent, pings ...string) {
	msg, err := t.s.ChannelMessageSendComplex(t.channel, &discordgo.MessageSend{
		Flags:           discordgo.MessageFlagsIsComponentsV2,
		AllowedMentions: &discordgo.MessageAllowedMentions{Users: pings},
		Components:      components,
	})
	if err != nil {
		log.Println("Error sending poker card", err)
		return
	}
	t.mu.Lock()
	old := t.card
	t.card = msg.ID
	t.mu.Unlock()
	if old == "" {
		return
	}
	if err := t.s.ChannelMessageDelete(t.channel, old); err != nil {
		log.Println("Error deleting old poker card", err)
	}
}

// edit changes the original response of an interaction, which for a button is the message it's on.
func (t *pokerTable) edit(to *discordgo.Interaction, components []discordgo.MessageComponent, files ...*discordgo.File) {
	edit := pokerEdit{
		Flags:           discordgo.MessageFlagsIsComponentsV2,
		Components:      components,
		Attachments:     []pokerAttachment{},
		AllowedMentions: &discordgo.MessageAllowedMentions{},
	}
	for n, file := range files {
		edit.Attachments = append(edit.Attachments, pokerAttachment{strconv.Itoa(n), file.Name})
	}
	contentType, body, err := discordgo.MultipartBodyWithJSON(edit, files)
	if err == nil {
		uri := discordgo.EndpointWebhookMessage(to.AppID, to.Token, "@original")
		_, err = t.s.RequestRaw(http.MethodPatch, uri, contentType, body, uri, 0)
	}
	if err != nil {
		log.Println("Error editing poker table", err)
	}
}

func pokerExpired(i *discordgo.Interaction) bool {
	if i == nil {
		return true
	}
	created, err := discordgo.SnowflakeTimestamp(i.ID)
	return err != nil || time.Since(created) > pokerTokenLife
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
	t.respond(i, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseDeferredMessageUpdate})
}

// think answers with a private message to fill in once the table is drawn, since drawing can take longer than
// Discord waits for an answer.
func (t *pokerTable) think(i *discordgo.InteractionCreate) bool {
	return t.respond(i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Flags: discordgo.MessageFlagsEphemeral},
	})
}

func (t *pokerTable) privately(i *discordgo.InteractionCreate, components []discordgo.MessageComponent) bool {
	return t.respond(i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Flags:           discordgo.MessageFlagsIsComponentsV2 | discordgo.MessageFlagsEphemeral,
			AllowedMentions: &discordgo.MessageAllowedMentions{},
			Components:      components,
		},
	})
}

func (t *pokerTable) update(i *discordgo.InteractionCreate, components []discordgo.MessageComponent) {
	t.respond(i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{
			Flags:           discordgo.MessageFlagsIsComponentsV2,
			AllowedMentions: &discordgo.MessageAllowedMentions{},
			Components:      components,
		},
	})
}

func (t *pokerTable) respond(i *discordgo.InteractionCreate, response *discordgo.InteractionResponse) bool {
	if err := t.s.InteractionRespond(i.Interaction, response); err != nil {
		log.Println("Error responding to interaction", err)
		return false
	}
	return true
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

func (t *pokerTable) openRow(label string) discordgo.ActionsRow {
	return discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.Button{Label: label, Style: discordgo.PrimaryButton, CustomID: t.customID("open")},
	}}
}

func pokerRules() string {
	small, big := poker.Blinds(0)
	return fmt.Sprintf("-# %d chips each · blinds start at %d/%d and go up every %d hands", poker.StartingStack, small, big, poker.HandsPerLevel)
}

func (t *pokerTable) challengeCard() []discordgo.MessageComponent {
	return []discordgo.MessageComponent{
		pokerText(fmt.Sprintf("<@%s>, <@%s> challenged you to heads-up Texas hold'em.\n%s", t.players[1], t.players[0], pokerRules())),
		t.openRow("Open"),
	}
}

func (t *pokerTable) challengerNote() []discordgo.MessageComponent {
	return []discordgo.MessageComponent{
		pokerText(fmt.Sprintf("You challenged <@%s> to heads-up Texas hold'em. Waiting for them to accept.\n%s", t.players[1], pokerRules())),
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "Call off", Style: discordgo.SecondaryButton, CustomID: t.customID("decline")},
		}},
	}
}

func (t *pokerTable) challengedNote() []discordgo.MessageComponent {
	return []discordgo.MessageComponent{
		pokerText(fmt.Sprintf("<@%s> challenged you to heads-up Texas hold'em.\n%s", t.players[0], pokerRules())),
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "Accept", Style: discordgo.SuccessButton, CustomID: t.customID("accept")},
			discordgo.Button{Label: "Decline", Style: discordgo.DangerButton, CustomID: t.customID("decline")},
		}},
	}
}

func (t *pokerTable) turnCard() []discordgo.MessageComponent {
	g := t.game
	small, big := g.Blinds()
	return []discordgo.MessageComponent{
		pokerText(fmt.Sprintf("<@%s>, your turn%s\n-# Hand %d · Blinds %d/%d · Pot %d", t.players[g.ToAct], t.news(g.ToAct), g.Hands, small, big, g.Pot())),
		t.openRow("Open table"),
	}
}

func (t *pokerTable) finalCard(game *pokerGame, links []discordgo.MessageComponent) []discordgo.MessageComponent {
	w, l := game.Winner, 1-game.Winner
	how := fmt.Sprintf("<@%s> ran out of chips on hand %d", t.players[l], len(game.Hands))
	if game.Conceded {
		how = fmt.Sprintf("<@%s> conceded on hand %d", t.players[l], len(game.Hands)+1)
	}
	return append([]discordgo.MessageComponent{pokerText(fmt.Sprintf("<@%s> won the poker match against <@%s>\n-# %s", t.players[w], t.players[l], how))}, links...)
}

func (t *pokerTable) screen(seat int) pokerScreen {
	line := t.line(seat)
	if t.notices[seat] != "" {
		line += "\n-# " + t.notices[seat]
	}
	return pokerScreen{to: t.views[seat], table: t.tableView(seat), line: line, details: t.details(seat), controls: t.controls(seat)}
}

func (sc pokerScreen) draw() ([]discordgo.MessageComponent, []*discordgo.File) {
	image, err := pokerRender("table", sc.table)
	if err != nil {
		log.Println("Error drawing poker table", err)
		return append([]discordgo.MessageComponent{pokerText(sc.line + "\n" + sc.details)}, sc.controls...), nil
	}
	return append([]discordgo.MessageComponent{pokerText(sc.line), pokerGallery("table.png")}, sc.controls...), []*discordgo.File{pokerFile("table.png", image)}
}

// line is the text over a table, saying whose turn it is and what just happened. A viewer of -1 isn't playing.
func (t *pokerTable) line(viewer int) string {
	g := t.game
	text := fmt.Sprintf("Waiting for <@%s>", t.players[g.ToAct])
	switch viewer {
	case g.ToAct:
		text = "**Your turn**"
	case -1:
		text = fmt.Sprintf("<@%s>'s turn", t.players[g.ToAct])
	}
	return text + t.news(viewer)
}

func (t *pokerTable) news(viewer int) string {
	g := t.game
	if n := len(g.Moves); n > 0 {
		last := g.Moves[n-1]
		text := " · " + t.moveText(viewer, last)
		if last.Street != g.Street {
			text += ", on to the " + strings.ToLower(pokerStreets[g.Street])
		}
		return text
	}
	if g.Last != nil {
		return " · last hand, " + t.winnerText(viewer, g.Last)
	}
	return ""
}

func (t *pokerTable) moveText(viewer int, m poker.Move) string {
	who, is := fmt.Sprintf("<@%s>", t.players[m.Seat]), "is"
	if m.Seat == viewer {
		who, is = "you", "are"
	}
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
		text += fmt.Sprintf(" and %s all in", is)
	}
	return text
}

func (t *pokerTable) winnerText(viewer int, r *poker.Result) string {
	if r.Won[0] > 0 && r.Won[1] > 0 {
		return fmt.Sprintf("the pot of **%d** was split", r.Won[0]+r.Won[1])
	}
	w := pokerWinner(r)
	if w == viewer {
		return fmt.Sprintf("you won **%d**", r.Won[w])
	}
	return fmt.Sprintf("<@%s> won **%d**", t.players[w], r.Won[w])
}

func (t *pokerTable) controls(seat int) []discordgo.MessageComponent {
	concede := discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.Button{Label: "Concede", Style: discordgo.SecondaryButton, CustomID: t.customID("concede")},
	}}
	if t.game.ToAct != seat {
		return []discordgo.MessageComponent{concede}
	}
	return []discordgo.MessageComponent{discordgo.ActionsRow{Components: t.actionButtons()}, concede}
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

// details is the table as text, shown under the line when the table can't be drawn.
func (t *pokerTable) details(viewer int) string {
	g := t.game
	var b strings.Builder
	if len(g.Board) > 0 {
		fmt.Fprintf(&b, "Board %s\n", pokerCards(g.Board...))
	}
	fmt.Fprintf(&b, "Pot **%d**", g.Pot())
	order := [2]int{0, 1}
	if viewer >= 0 {
		cards := g.Seats[viewer].Cards
		fmt.Fprintf(&b, "\nYour cards %s, %s", pokerCards(cards[:]...), poker.Describe(cards, g.Board))
		order = [2]int{viewer, 1 - viewer}
	}
	for _, s := range order {
		fmt.Fprintf(&b, "\n<@%s> **%d** chips", t.players[s], g.Seats[s].Stack)
		if bet := g.Seats[s].Bet; bet > 0 {
			fmt.Fprintf(&b, " · bet %d", bet)
		}
	}
	small, big := g.Blinds()
	fmt.Fprintf(&b, "\n-# Hand %d · Blinds %d/%d", g.Hands, small, big)
	if g.BlindsRose() {
		b.WriteString(", up this hand")
	}
	return b.String()
}

func (t *pokerTable) scoresText(game *pokerGame) string {
	var b strings.Builder
	for seat, score := range poker.Tally(game.Judgments) {
		fmt.Fprintf(&b, "<@%s> %d of %d good decisions\n", t.players[seat], score.Good, score.Total)
	}
	return strings.TrimSpace(b.String())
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
	return []discordgo.MessageComponent{pokerText(fmt.Sprintf(format, args...))}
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
