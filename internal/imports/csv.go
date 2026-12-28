package imports

import (
	"encoding/binary"
	"hash/fnv"
	"strings"

	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/compat"
	"github.com/fmtracker/femme/internal/scrobbles"
)

// The most columns of any format.
const maxFields = 13

// csvRows reads rows as RFC 4180 has them. A name may hold line breaks. encoding/csv would refuse a
// quote in the wrong place.
type csvRows struct {
	text string
	pos  int
}

// next fills fields and returns how many the row has, which may be more. False at the end.
func (c *csvRows) next(fields *[maxFields]string) (int, bool) {
	if c.pos >= len(c.text) {
		return 0, false
	}
	count := 0
	for {
		value := c.field()
		if count < len(fields) {
			fields[count] = value
		}
		count++
		if !c.skip(',') {
			break
		}
	}
	c.skip('\r')
	c.skip('\n')
	return count, true
}

func (c *csvRows) skip(char byte) bool {
	if c.pos >= len(c.text) || c.text[c.pos] != char {
		return false
	}
	c.pos++
	return true
}

// skipField moves to the end of the field.
func (c *csvRows) skipField() {
	if end := strings.IndexAny(c.text[c.pos:], ",\r\n"); end >= 0 {
		c.pos += end
	} else {
		c.pos = len(c.text)
	}
}

func (c *csvRows) field() string {
	quoted := c.skip('"')
	start := c.pos
	if !quoted {
		c.skipField()
		return c.text[start:c.pos]
	}
	escaped := false
	for {
		next := strings.IndexByte(c.text[c.pos:], '"')
		if next < 0 {
			c.pos = len(c.text)
			return c.text[start:]
		}
		quote := c.pos + next
		c.pos = quote + 1
		if c.skip('"') {
			escaped = true
			continue
		}
		c.skipField()
		value := c.text[start:quote]
		if escaped {
			return strings.ReplaceAll(value, `""`, `"`)
		}
		return value
	}
}

const (
	// placesPerHour: Apple Music's days hold no minutes, so its plays get places half a minute apart,
	// which is as close as two plays of a track can be.
	placesPerHour = 120
	// maxHours: all 24 hours take 95 characters. The list is read once per round of plays.
	maxHours = 128
)

type day struct {
	artist, title string
	start         int64
	hours         []string
	plays         int64
	playedMs      int64
}

// readDay reads one row of Apple Music's "Play History Daily Tracks". False when it holds no plays.
func readDay(fields *[maxFields]string) (day, bool) {
	artist, title, ok := strings.Cut(fields[12], " - ")
	date := fields[3]
	if !ok || fields[2] != "AUDIO" || len(date) != 8 || len(fields[4]) > maxHours {
		return day{}, false
	}
	// Played with "Use Listening History" off, which was not meant for a public profile.
	if compat.Lower(fields[10]) == "true" {
		return day{}, false
	}
	year, yearOK := compat.ParseUint(date[0:4], 16)
	month, monthOK := compat.ParseUint(date[4:6], 8)
	dayOfMonth, dayOK := compat.ParseUint(date[6:8], 8)
	playedMs, playedOK := compat.ParseInt(fields[5], 64)
	count, countOK := compat.ParseInt(fields[8], 64)
	if !yearOK || !monthOK || !dayOK || !playedOK || !countOK {
		return day{}, false
	}
	// As from Spotify, a play takes 30 seconds. Days with only skips have none.
	plays := min(count, playedMs/30_000)
	if plays < 1 {
		return day{}, false
	}
	start, ok := dateSeconds(int64(year), int64(month), int64(dayOfMonth), 0)
	return day{
		artist: artist, title: title, start: start, plays: plays, playedMs: playedMs / plays,
		hours: strings.FieldsFunc(fields[4], func(r rune) bool { return r == ',' || r == ' ' }),
	}, ok
}

// addDay adds the plays of a track on one day, from the hours it was played in and how often. taken
// counts the plays of a track in an hour.
//
// A play's time comes from its own row alone, or a newer export with more days would add everything
// again.
func (p *parsed) addDay(fields *[maxFields]string, taken map[uint64]uint32) error {
	row, ok := readDay(fields)
	if !ok {
		return p.collect(entry{}, errUnusable)
	}
	left := row.plays
	for left > 0 {
		before := left
		for _, text := range row.hours {
			if left == 0 {
				break
			}
			hour, ok := compat.ParseUint(text, 8)
			if !ok || hour > 23 {
				continue
			}
			start := row.start + int64(hour)*hourSeconds
			hash := fnv.New64a()
			_, _ = hash.Write([]byte(fields[12]))
			_, _ = hash.Write(binary.LittleEndian.AppendUint64(nil, uint64(start)))
			key := hash.Sum64()
			used := taken[key]
			if used == placesPerHour {
				continue
			}
			// 37 shares no factor with the places, so it reaches all of them and keeps repeats apart.
			place := int64((key%placesPerHour + uint64(used)*37) % placesPerHour)
			taken[key] = used + 1
			left--
			client := "Apple Music"
			if err := p.collect(entry{Play: &play{
				Artist: row.artist, Title: row.title, ListenedAt: start + place*30,
				PlayedMs: scrobbles.ValidDuration(&row.playedMs), Client: &client, Rule: catalog.RuleClient, SlackS: slack,
			}}, nil); err != nil {
				return err
			}
		}
		// No usable hour, or no place left in any.
		if left == before {
			return p.collect(entry{}, errUnusable)
		}
	}
	return nil
}

// parseCSV reads the CSV of Apple Music and of the export tools for Last.fm. A part of a split file
// has no header, so the number of columns tells them apart.
func (p *parsed) parseCSV(text string) error {
	rows := csvRows{text: text}
	var fields [maxFields]string
	datedRows, anyAlbum := false, false
	repeats := map[[3]string]int64{}
	taken := map[uint64]uint32{}
	for {
		count, ok := rows.next(&fields)
		if !ok {
			break
		}
		var err error
		switch count {
		case 13:
			if fields[0] != "Country" {
				err = p.addDay(&fields, taken)
			}
		case 8: // The ghan.nl tools: uts, utc_time, artist, artist_mbid, album, album_mbid, track, track_mbid
			if fields[0] == "uts" {
				continue
			}
			datedRows = true
			anyAlbum = anyAlbum || fields[4] != ""
			if at, ok := compat.ParseInt(fields[0], 64); ok {
				err = p.collect(lastfmPlay(fields[2], fields[6], &fields[4], at, slack), nil)
			} else {
				err = p.collect(entry{}, errUnusable)
			}
		case 4: // lastfm-to-csv: artist, album, track, time. It drops the seconds.
			if fields[3] == "" {
				continue // playing right now
			}
			at, ok := minuteSeconds(fields[3])
			if !ok {
				p.ignored++
				continue
			}
			// Repeats of an undated track are a second apart, which this tool dropped.
			if isUndated(at) {
				key := [3]string{fields[0], fields[2], fields[3]}
				seen := repeats[key]
				repeats[key]++
				at += seen
			}
			err = p.collect(lastfmPlay(fields[0], fields[2], &fields[1], at, 59), nil)
		default:
			err = p.collect(entry{}, errUnusable)
		}
		if err != nil {
			return err
		}
	}
	// Loved tracks come in the same columns, but never with an album. Taken as plays they would be made up.
	if datedRows && !anyAlbum {
		return errNotAnImport
	}
	return nil
}
