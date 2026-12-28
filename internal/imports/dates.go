package imports

import (
	"slices"
	"strings"

	"github.com/fmtracker/femme/internal/compat"
)

const (
	hourSeconds = 60 * 60
	daySeconds  = 24 * hourSeconds
)

var months = []string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"}

// minuteSeconds is the Unix seconds of `09 Jun 2008, 17:16`.
func minuteSeconds(text string) (int64, bool) {
	words := strings.FieldsFunc(text, func(r rune) bool { return r == ' ' || r == ',' || r == ':' })
	if len(words) != 5 {
		return 0, false
	}
	day, dayOK := number(words[0])
	month := slices.Index(months, words[1]) + 1
	year, yearOK := number(words[2])
	hour, hourOK := number(words[3])
	minute, minuteOK := number(words[4])
	if !dayOK || month == 0 || !yearOK || !hourOK || !minuteOK {
		return 0, false
	}
	return dateSeconds(year, int64(month), day, hour*hourSeconds+minute*60)
}

// UtcSeconds is the Unix seconds of `2024-10-03T06:12:48Z`, which may have a fraction.
func UtcSeconds(text string) (int64, bool) {
	if len(text) < 20 || text[4] != '-' || text[7] != '-' || text[10] != 'T' || text[13] != ':' || text[16] != ':' ||
		text[len(text)-1] != 'Z' || len(text) > 20 && text[19] != '.' {
		return 0, false
	}
	var parts [6]int64
	for i, digits := range []string{text[0:4], text[5:7], text[8:10], text[11:13], text[14:16], text[17:19]} {
		n, ok := number(digits)
		if !ok {
			return 0, false
		}
		parts[i] = n
	}
	return dateSeconds(parts[0], parts[1], parts[2], parts[3]*hourSeconds+parts[4]*60+parts[5])
}

func number(digits string) (int64, bool) {
	n, ok := compat.ParseUint(digits, 16)
	return int64(n), ok
}

// dateSeconds takes day 31 in every month: what a month does not have continues in the next one.
func dateSeconds(year, month, day, seconds int64) (int64, bool) {
	if year < 1970 || month < 1 || month > 12 || day < 1 || day > 31 || seconds > daySeconds {
		return 0, false
	}
	// Counting years from March puts the leap day last.
	y := year
	if month <= 2 {
		y--
	}
	dayOfYear := (153*((month+9)%12)+2)/5 + day - 1
	days := 365*y + y/4 - y/100 + y/400 + dayOfYear - 719_468
	return days*daySeconds + seconds, true
}
