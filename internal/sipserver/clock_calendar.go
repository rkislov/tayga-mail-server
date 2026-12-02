package sipserver

import (
	"strconv"
	"time"
)

func clockNumber(words []string, number int, feminine bool) []string {
	if number > 20 {
		words = append(words, strconv.Itoa(number/10*10))
		number %= 10
		if number == 0 {
			return words
		}
	}
	switch {
	case feminine && number == 1:
		return append(words, "one_f")
	case feminine && number == 2:
		return append(words, "two_f")
	default:
		return append(words, strconv.Itoa(number))
	}
}

func clockUnit(unit string, number int, russian bool) string {
	switch {
	case !russian && number == 1:
		return unit + "_one"
	case russian && (number < 11 || number > 14):
		switch number % 10 {
		case 1:
			return unit + "_one"
		case 2, 3, 4:
			return unit + "_few"
		}
	}
	return unit + "_many"
}

func clockWords(language string, now time.Time) []string {
	words := clockDateWords(language, now)
	return append(words, clockTimeWords(language, now)...)
}

func clockDateWords(language string, now time.Time) []string {
	year, month, day := now.Date()
	words := []string{"weekday_" + strconv.Itoa(int(now.Weekday()))}
	monthClip, dayClip := "month_"+strconv.Itoa(int(month)), "day_"+strconv.Itoa(day)
	if language == "ru" {
		words = append(words, dayClip, monthClip)
		return append(russianClockYear(words, year), "year_end")
	}
	words = append(words, monthClip, dayClip)
	return englishClockYear(words, year)
}

func russianClockYear(words []string, year int) []string {
	thousands, remainder := year/1000, year%1000
	if thousands > 0 {
		if remainder == 0 {
			return append(words, "year_"+strconv.Itoa(year))
		}
		if thousands != 1 {
			words = clockNumber(words, thousands, true)
		}
		words = append(words, clockUnit("thousand", thousands, true))
	}
	if remainder >= 100 && remainder%100 != 0 {
		words = append(words, strconv.Itoa(remainder/100*100))
		remainder %= 100
	}
	if remainder > 20 && remainder < 100 && remainder%10 != 0 {
		words = append(words, strconv.Itoa(remainder/10*10))
		remainder %= 10
	}
	return append(words, "year_"+strconv.Itoa(remainder))
}

func englishClockYear(words []string, year int) []string {
	if thousands := year / 1000; thousands > 0 {
		words = clockNumber(words, thousands, false)
		words = append(words, "thousand")
		year %= 1000
	}
	if hundreds := year / 100; hundreds > 0 {
		words = clockNumber(words, hundreds, false)
		words = append(words, "hundred")
		year %= 100
	}
	if year > 0 {
		words = clockNumber(words, year, false)
	}
	return words
}

func clockTimeWords(language string, now time.Time) []string {
	hour, minute, second := now.Clock()
	russian := language == "ru"
	words := clockNumber([]string{"intro"}, hour, false)
	words = append(words, clockUnit("hour", hour, russian))
	words = clockNumber(words, minute, russian)
	words = append(words, clockUnit("minute", minute, russian))
	if !russian {
		words = append(words, "and")
	}
	words = clockNumber(words, second, russian)
	return append(words, clockUnit("second", second, russian))
}
