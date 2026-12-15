// Package sun works out when the sun rises, sets and crosses the meridian, and when twilight starts
// and ends, from the sun's position in NREL's Solar Position Algorithm (Reda and Andreas, 2004).
package sun

import (
	"math"
	"slices"
	"time"
)

type Kind int

const (
	AstronomicalDawn Kind = iota
	NauticalDawn
	CivilDawn
	Sunrise
	SolarNoon
	Sunset
	CivilDusk
	NauticalDusk
	AstronomicalDusk
)

type Event struct {
	Kind Kind
	Time time.Time
	// Azimuth is the sun's compass bearing in degrees, clockwise from north.
	Azimuth float64
	// Altitude is how many degrees the sun's center looks to be above the horizon.
	Altitude float64
	// Distance is from the center of the Earth to the center of the sun, in astronomical units.
	Distance float64
}

// horizons are the altitudes of the sun's center that each pair of events crosses. At -0.833°,
// refraction and the sun's radius put the top of the sun on the horizon.
var horizons = []struct {
	altitude        float64
	rising, setting Kind
}{
	{-18, AstronomicalDawn, AstronomicalDusk},
	{-12, NauticalDawn, NauticalDusk},
	{-6, CivilDawn, CivilDusk},
	{-0.833, Sunrise, Sunset},
}

const (
	unixEpoch = 2440587.5
	j2000     = 2451545.0
	// deltaT is how many days Terrestrial Time, which VSOP87 runs on, is ahead of UTC.
	deltaT = 69.0 / 86400
)

// Next returns the first event after t. Solar noon happens every day, so there always is one.
func Next(t time.Time, lat, lon float64) Event {
	noon := transit(julianDay(t), lon)
	for {
		for _, e := range solarDay(noon, lat, lon) {
			if e.Time.After(t) {
				return e
			}
		}
		noon = transit(noon+1, lon)
	}
}

func solarDay(noon, lat, lon float64) []Event {
	events := []Event{event(SolarNoon, noon, lat, lon)}
	for _, h := range horizons {
		if jd, ok := crossing(noon-0.5, noon, h.altitude, lat, lon); ok {
			events = append(events, event(h.rising, jd, lat, lon))
		}
		if jd, ok := crossing(noon, noon+0.5, h.altitude, lat, lon); ok {
			events = append(events, event(h.setting, jd, lat, lon))
		}
	}
	slices.SortFunc(events, func(a, b Event) int { return a.Time.Compare(b.Time) })
	return events
}

func event(kind Kind, jd, lat, lon float64) Event {
	p := at(jd)
	altitude := p.altitude(lat, lon)
	return Event{
		Kind:     kind,
		Time:     timeOf(jd),
		Azimuth:  p.azimuth(lat, lon),
		Altitude: altitude + refraction(altitude),
		Distance: p.distance,
	}
}

// transit returns when the sun crosses the meridian nearest the Julian day jd.
func transit(jd, lon float64) float64 {
	for range 3 {
		jd -= at(jd).hourAngle(lon) / 360
	}
	return jd
}

// crossing finds when the sun's center passes altitude between from and to, which must be half a
// day on one side of a solar noon so that the sun only rises or only sets in between.
func crossing(from, to, altitude, lat, lon float64) (float64, bool) {
	below := at(from).altitude(lat, lon) < altitude
	if below == (at(to).altitude(lat, lon) < altitude) {
		return 0, false
	}
	for to-from > 1e-6 {
		mid := (from + to) / 2
		if (at(mid).altitude(lat, lon) < altitude) == below {
			from = mid
		} else {
			to = mid
		}
	}
	return (from + to) / 2, true
}

// refraction is how many degrees the atmosphere lifts the sun at a true altitude, by Sæmundsson's
// formula. Below the horizon the sun can't be seen, so it's 0.
func refraction(altitude float64) float64 {
	if altitude < -1 {
		return 0
	}
	return 1.02 / math.Tan(rad(altitude+10.3/(altitude+5.11))) / 60
}

type position struct {
	rightAscension, declination, siderealTime, distance float64
}

// at returns the sun's apparent position, and Greenwich's sidereal time, at the Julian day jd.
func at(jd float64) position {
	tau := (jd + deltaT - j2000) / 365250
	t := tau * 10
	distance := series(earthR, tau)

	moonNode := rad(125.04452 - 1934.136261*t)
	sunMean := rad(280.4665 + 36000.7698*t)
	moonMean := rad(218.3165 + 481267.8813*t)
	nutationLon := (-17.20*math.Sin(moonNode) - 1.32*math.Sin(2*sunMean) - 0.23*math.Sin(2*moonMean) + 0.21*math.Sin(2*moonNode)) / 3600
	nutationObliquity := (9.20*math.Cos(moonNode) + 0.57*math.Cos(2*sunMean) + 0.10*math.Cos(2*moonMean) - 0.09*math.Cos(2*moonNode)) / 3600
	obliquity := rad(23.439291111 - t*(46.815+t*(0.00059-t*0.001813))/3600 + nutationObliquity)

	sunLon := series(earthL, tau) + math.Pi + rad(nutationLon-20.4898/3600/distance)
	sunLat := -series(earthB, tau)
	rightAscension := deg(math.Atan2(math.Sin(sunLon)*math.Cos(obliquity)-math.Tan(sunLat)*math.Sin(obliquity), math.Cos(sunLon)))
	declination := deg(math.Asin(math.Sin(sunLat)*math.Cos(obliquity) + math.Cos(sunLat)*math.Sin(obliquity)*math.Sin(sunLon)))

	days := jd - j2000
	c := days / 36525
	meanSidereal := 280.46061837 + 360.98564736629*days + c*c*(0.000387933-c/38710000)
	return position{
		rightAscension: wrap(rightAscension),
		declination:    declination,
		siderealTime:   wrap(meanSidereal + nutationLon*math.Cos(obliquity)),
		distance:       distance,
	}
}

func (p position) hourAngle(lon float64) float64 {
	return wrap(p.siderealTime+lon-p.rightAscension+180) - 180
}

func (p position) altitude(lat, lon float64) float64 {
	h, phi, dec := rad(p.hourAngle(lon)), rad(lat), rad(p.declination)
	return deg(math.Asin(math.Sin(phi)*math.Sin(dec) + math.Cos(phi)*math.Cos(dec)*math.Cos(h)))
}

func (p position) azimuth(lat, lon float64) float64 {
	h, phi, dec := rad(p.hourAngle(lon)), rad(lat), rad(p.declination)
	return wrap(deg(math.Atan2(math.Sin(h), math.Cos(h)*math.Sin(phi)-math.Tan(dec)*math.Cos(phi))) + 180)
}

type term struct {
	amplitude, phase, frequency float64
}

func series(rows [][]term, tau float64) float64 {
	total, power := 0.0, 1.0
	for _, row := range rows {
		sum := 0.0
		for _, t := range row {
			sum += t.amplitude * math.Cos(t.phase+t.frequency*tau)
		}
		total += sum * power
		power *= tau
	}
	return total / 1e8
}

func julianDay(t time.Time) float64 {
	return float64(t.UnixMilli())/86400000 + unixEpoch
}

func timeOf(jd float64) time.Time {
	return time.UnixMilli(int64(math.Round((jd - unixEpoch) * 86400000)))
}

func wrap(degrees float64) float64 {
	return degrees - 360*math.Floor(degrees/360)
}

func rad(degrees float64) float64 {
	return degrees * math.Pi / 180
}

func deg(radians float64) float64 {
	return radians * 180 / math.Pi
}
