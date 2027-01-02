package events

import (
	"fmt"
	"strings"
	"time"

	"github.com/teambition/rrule-go"

	"github.com/Y4dd/jester/internal/app"
)

// Recurrence presets offered in the UI, mapped to RRULE bodies.
// "monthly-nth" is computed from the start date (e.g. "2nd Tuesday").
var presets = map[string]string{
	"daily":    "FREQ=DAILY",
	"weekdays": "FREQ=WEEKLY;BYDAY=MO,TU,WE,TH,FR",
	"weekly":   "FREQ=WEEKLY",
	"biweekly": "FREQ=WEEKLY;INTERVAL=2",
	"monthly":  "FREQ=MONTHLY",
	"yearly":   "FREQ=YEARLY",
}

var weekdayCodes = [...]string{"SU", "MO", "TU", "WE", "TH", "FR", "SA"}

// NormalizeRecurrence turns user input (a preset name, "none", or a raw RRULE) into an RRULE body
// (without DTSTART). An empty result means a one-off event.
func NormalizeRecurrence(spec string, start time.Time) (string, error) {
	s := strings.TrimSpace(spec)
	lower := strings.ToLower(s)
	switch lower {
	case "", "none", "once", "no":
		return "", nil
	case "monthly-nth", "monthly nth", "nth weekday":
		n := (start.Day()-1)/7 + 1
		if n == 5 {
			n = -1 // fifth occurrence doesn't exist every month: use "last"
		}
		return fmt.Sprintf("FREQ=MONTHLY;BYDAY=%+d%s", n, weekdayCodes[start.Weekday()]), nil
	}
	if p, ok := presets[lower]; ok {
		return p, nil
	}
	body := strings.TrimPrefix(strings.ToUpper(s), "RRULE:")
	if !strings.HasPrefix(body, "FREQ=") {
		return "", fmt.Errorf("unknown recurrence %q: use none, daily, weekdays, weekly, biweekly, monthly, monthly-nth, yearly, or an RRULE like FREQ=WEEKLY;BYDAY=MO,WE", spec)
	}
	if strings.Contains(body, "DTSTART") {
		return "", fmt.Errorf("don't include DTSTART in the rule; the start date is set separately")
	}
	opt, err := rrule.StrToROption(body)
	if err != nil {
		return "", fmt.Errorf("invalid RRULE: %w", err)
	}
	if opt.Freq == rrule.SECONDLY || opt.Freq == rrule.MINUTELY || opt.Freq == rrule.HOURLY {
		return "", fmt.Errorf("events can repeat at most daily")
	}
	for _, d := range opt.Byweekday { // rrule-go panics on these
		if (opt.Freq == rrule.MONTHLY || len(opt.Bymonth) > 0) && (d.N() > 5 || d.N() < -5) {
			return "", fmt.Errorf("a month has at most 5 of each weekday, so %s never happens", d)
		}
	}
	return body, nil
}

// Rule builds the rule anchored at dtstart. The rule is evaluated in dtstart's location,
// so wall-clock times stay stable across DST changes.
func Rule(body string, dtstart time.Time) (*rrule.RRule, error) {
	opt, err := rrule.StrToROptionInLocation(body, dtstart.Location())
	if err != nil {
		return nil, err
	}
	opt.Dtstart = dtstart
	return rrule.NewRRule(*opt)
}

// NextOccurrence returns the first occurrence strictly after `after`, or false if the series is over.
// One-off events (empty body) have no next occurrence.
func NextOccurrence(body string, dtstart, after time.Time) (time.Time, bool, error) {
	if body == "" {
		return time.Time{}, false, nil
	}
	r, err := Rule(body, dtstart)
	if err != nil {
		return time.Time{}, false, err
	}
	next := r.After(after, false)
	return next, !next.IsZero(), nil
}

// DescribeRecurrence renders a rule body for humans.
func DescribeRecurrence(body string) string {
	if body == "" {
		return "One-off"
	}
	for name, p := range presets {
		if p == body {
			for _, o := range repeatOptions {
				if o.value == name {
					return o.label
				}
			}
			return strings.ToUpper(name[:1]) + name[1:]
		}
	}
	if strings.HasPrefix(body, "FREQ=MONTHLY;BYDAY=") && !strings.Contains(body[len("FREQ=MONTHLY;BYDAY="):], ";") {
		return "Monthly on the " + describeNthWeekday(body[len("FREQ=MONTHLY;BYDAY="):])
	}
	return "`" + body + "`"
}

var weekdayNames = map[string]string{"SU": "Sunday", "MO": "Monday", "TU": "Tuesday", "WE": "Wednesday", "TH": "Thursday", "FR": "Friday", "SA": "Saturday"}

func describeNthWeekday(code string) string {
	if len(code) < 3 {
		return code
	}
	day := weekdayNames[code[len(code)-2:]]
	switch code[:len(code)-2] {
	case "+1", "1":
		return "first " + day
	case "+2", "2":
		return "second " + day
	case "+3", "3":
		return "third " + day
	case "+4", "4":
		return "fourth " + day
	case "-1":
		return "last " + day
	}
	return code
}

// ParseStart parses a wall-clock start time in loc.
func ParseStart(s string, loc *time.Location) (time.Time, error) {
	return app.ParseDateTime(s, loc, time.Now())
}
