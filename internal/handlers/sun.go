package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"
	"github.com/jackc/pgx/v5"

	"github.com/anishmit/discordgo-bot/internal/database"
	"github.com/anishmit/discordgo-bot/internal/sun"
)

const (
	geocodingURL        = "https://geocoding-api.open-meteo.com/v1/"
	placeChoicePrefix   = "id:"
	minPlaceQuery       = 2
	maxPlaceChoices     = 25
	maxChoiceLength     = 100
	placeSearchTimeout  = 2500 * time.Millisecond
	placeLookupTimeout  = 10 * time.Second
	sunStatusGap        = 5 * time.Second
	sunStatusRetryDelay = time.Minute
	milesPerAU          = 92955807.27
)

const (
	createSunLocationSQL = `CREATE TABLE IF NOT EXISTS sun_location (
	id boolean PRIMARY KEY DEFAULT true CHECK (id),
	name text NOT NULL,
	latitude double precision NOT NULL,
	longitude double precision NOT NULL,
	timezone text NOT NULL
)`
	selectSunLocationSQL = `SELECT name, latitude, longitude, timezone FROM sun_location`
	upsertSunLocationSQL = `INSERT INTO sun_location (name, latitude, longitude, timezone) VALUES ($1, $2, $3, $4)
ON CONFLICT (id) DO UPDATE SET name = EXCLUDED.name, latitude = EXCLUDED.latitude, longitude = EXCLUDED.longitude, timezone = EXCLUDED.timezone`
)

type place struct {
	ID        int64   `json:"id"`
	Name      string  `json:"name"`
	Admin1    string  `json:"admin1"`
	Country   string  `json:"country"`
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
	TimeZone  string  `json:"timezone"`
}

type sunLocation struct {
	name      string
	latitude  float64
	longitude float64
	zone      *time.Location
}

var (
	sunLocationMu sync.Mutex
	// These coordinates are in downtown Bellevue, where the times match timeanddate.com's to the minute.
	currentSunLocation = sunLocation{"Bellevue, Washington, United States", 47.6173, -122.1940, loadLocation("America/Los_Angeles")}

	sunStatusOnce sync.Once
	sunRefresh    = make(chan struct{}, 1)
)

var compassArrows = [...]string{"↑", "↗", "→", "↘", "↓", "↙", "←", "↖"}

func init() {
	registerReadyHandler(sunReadyHandler)
	registerCommandHandler("sun", sunCommandHandler)
	registerAutocompleteHandler("sun", sunAutocompleteHandler)
}

func sunReadyHandler(s *discordgo.Session, r *discordgo.Ready) {
	sunStatusOnce.Do(func() {
		loadSunLocation(context.Background())
		go runSunStatus(s)
	})
	refreshSunStatus()
}

func loadSunLocation(ctx context.Context) {
	if _, err := database.Pool.Exec(ctx, createSunLocationSQL); err != nil {
		log.Println("Error creating sun location table", err)
		return
	}
	var name, zoneName string
	var latitude, longitude float64
	err := database.Pool.QueryRow(ctx, selectSunLocationSQL).Scan(&name, &latitude, &longitude, &zoneName)
	if errors.Is(err, pgx.ErrNoRows) {
		return
	}
	if err != nil {
		log.Println("Error loading sun location", err)
		return
	}
	zone, err := time.LoadLocation(zoneName)
	if err != nil {
		log.Println("Error loading sun location time zone", err)
		return
	}
	sunLocationMu.Lock()
	defer sunLocationMu.Unlock()
	currentSunLocation = sunLocation{name, latitude, longitude, zone}
}

func saveSunLocation(ctx context.Context, loc sunLocation) error {
	sunLocationMu.Lock()
	defer sunLocationMu.Unlock()
	if _, err := database.Pool.Exec(ctx, upsertSunLocationSQL, loc.name, loc.latitude, loc.longitude, loc.zone.String()); err != nil {
		return err
	}
	currentSunLocation = loc
	return nil
}

func getSunLocation() sunLocation {
	sunLocationMu.Lock()
	defer sunLocationMu.Unlock()
	return currentSunLocation
}

func refreshSunStatus() {
	select {
	case sunRefresh <- struct{}{}:
	default:
	}
}

// runSunStatus shows the next sun event as the bot's status, moving on as each one happens. It sets the
// status at most once per sunStatusGap, so changing the location over and over can't flood the gateway.
func runSunStatus(s *discordgo.Session) {
	var wake <-chan time.Time
	for {
		select {
		case <-wake:
		case <-sunRefresh:
		}
		loc := getSunLocation()
		next := sun.Next(time.Now(), loc.latitude, loc.longitude)
		wait := time.Until(next.Time)
		if err := s.UpdateCustomStatus(sunStatus(next, loc.zone)); err != nil {
			log.Println("Error updating sun status", err)
			wait = min(wait, sunStatusRetryDelay)
		}
		wake = time.After(wait)
		time.Sleep(sunStatusGap)
	}
}

func sunStatus(e sun.Event, zone *time.Location) string {
	at := e.Time.In(zone).Format("3:04 pm")
	switch e.Kind {
	case sun.AstronomicalDawn:
		return "🌌 Astronomical twilight starts " + at
	case sun.NauticalDawn:
		return "⚓ Nautical twilight starts " + at
	case sun.CivilDawn:
		return "🌄 Civil twilight starts " + at
	case sun.Sunrise:
		return fmt.Sprintf("🌅 Sunrise %s %s %.0f°", at, compassArrow(e.Azimuth), e.Azimuth)
	case sun.SolarNoon:
		return fmt.Sprintf("☀️ Solar noon %s · %.1f° high · %.3fM mi", at, e.Altitude, e.Distance*milesPerAU/1e6)
	case sun.Sunset:
		return fmt.Sprintf("🌇 Sunset %s %s %.0f°", at, compassArrow(e.Azimuth), e.Azimuth)
	case sun.CivilDusk:
		return "🌆 Civil twilight ends " + at
	case sun.NauticalDusk:
		return "⚓ Nautical twilight ends " + at
	default:
		return "🌌 Astronomical twilight ends " + at
	}
}

func compassArrow(azimuth float64) string {
	return compassArrows[int(math.Round(azimuth/45))%len(compassArrows)]
}

func sunCommandHandler(s *discordgo.Session, i *discordgo.InteractionCreate) {
	if err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
	}); err != nil {
		log.Println("Error responding to interaction", err)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), placeLookupTimeout)
	defer cancel()
	p, err := findPlace(ctx, placeQuery(i.ApplicationCommandData()))
	if err != nil {
		followupError(s, i, "Couldn't look up that place, try again later", err)
		return
	}
	if p == nil {
		followup(s, i, &discordgo.WebhookParams{Content: "Couldn't find that place"})
		return
	}
	if p.TimeZone == "" {
		followup(s, i, &discordgo.WebhookParams{Content: "That place has no time zone"})
		return
	}
	zone, err := time.LoadLocation(p.TimeZone)
	if err != nil {
		followupError(s, i, fmt.Sprintf("Couldn't load the time zone `%s`", p.TimeZone), err)
		return
	}
	loc := sunLocation{p.label(), p.Latitude, p.Longitude, zone}
	if err := saveSunLocation(ctx, loc); err != nil {
		followupError(s, i, "Couldn't save the location, try again later", err)
		return
	}
	refreshSunStatus()

	next := sun.Next(time.Now(), loc.latitude, loc.longitude)
	followup(s, i, &discordgo.WebhookParams{
		Content: fmt.Sprintf("Sun times now follow %s\nNext: %s", loc.name, sunStatus(next, loc.zone)),
	})
}

func sunAutocompleteHandler(s *discordgo.Session, i *discordgo.InteractionCreate) {
	choices := []*discordgo.ApplicationCommandOptionChoice{}
	if query := placeQuery(i.ApplicationCommandData()); utf8.RuneCountInString(query) >= minPlaceQuery {
		ctx, cancel := context.WithTimeout(context.Background(), placeSearchTimeout)
		defer cancel()
		places, err := searchPlaces(ctx, query, maxPlaceChoices)
		if err != nil {
			log.Println("Error searching places", err)
		}
		for _, p := range places {
			choices = append(choices, &discordgo.ApplicationCommandOptionChoice{
				Name:  truncate(p.label(), maxChoiceLength),
				Value: placeChoicePrefix + strconv.FormatInt(p.ID, 10),
			})
		}
	}

	// discordgo drops an empty list of choices, and Discord needs one to show that nothing matched.
	endpoint := discordgo.EndpointInteractionResponse(i.ID, i.Token)
	response := map[string]any{
		"type": discordgo.InteractionApplicationCommandAutocompleteResult,
		"data": map[string]any{"choices": choices},
	}
	if _, err := s.RequestWithBucketID(http.MethodPost, endpoint, response, endpoint); err != nil {
		log.Println("Error responding to autocomplete", err)
	}
}

func placeQuery(data discordgo.ApplicationCommandInteractionData) string {
	for _, subcommand := range data.Options {
		for _, option := range subcommand.Options {
			if option.Name == "place" {
				return strings.TrimSpace(option.StringValue())
			}
		}
	}
	return ""
}

// findPlace looks up a place picked from the autocomplete list by its ID, or else searches for the text
// and takes the best match. It returns nil if nothing matches.
func findPlace(ctx context.Context, query string) (*place, error) {
	if id, ok := strings.CutPrefix(query, placeChoicePrefix); ok {
		var p place
		if err := getJSON(ctx, geocodingURL+"get?"+url.Values{"id": {id}}.Encode(), &p); err != nil {
			return nil, err
		}
		return &p, nil
	}
	places, err := searchPlaces(ctx, query, 1)
	if err != nil || len(places) == 0 {
		return nil, err
	}
	return &places[0], nil
}

func searchPlaces(ctx context.Context, query string, count int) ([]place, error) {
	var res struct {
		Results []place `json:"results"`
	}
	params := url.Values{"name": {query}, "count": {strconv.Itoa(count)}, "language": {"en"}}
	err := getJSON(ctx, geocodingURL+"search?"+params.Encode(), &res)
	return res.Results, err
}

func getJSON(ctx context.Context, address string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%s returned %s", address, res.Status)
	}
	return json.NewDecoder(res.Body).Decode(v)
}

func (p place) label() string {
	parts := []string{p.Name}
	if p.Admin1 != "" && p.Admin1 != p.Name {
		parts = append(parts, p.Admin1)
	}
	if p.Country != "" {
		parts = append(parts, p.Country)
	}
	return strings.Join(parts, ", ")
}
