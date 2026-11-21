//go:build cgo && darwin && arm64

package duckdb

import (
	"fmt"
	"math"
	"strings"

	db "github.com/duckdb/duckdb-go-bindings"
)

const secondsPerDay = 24 * 60 * 60

type temporalUnit struct {
	perSecond int64
	precision int
}

var (
	secondUnit      = temporalUnit{1, 0}
	millisecondUnit = temporalUnit{1_000, 3}
	microsecondUnit = temporalUnit{1_000_000, 6}
	nanosecondUnit  = temporalUnit{1_000_000_000, 9}
)

func rawTemporalValue(vec db.Vector, kind db.Type, index, extent uint64) (string, error) {
	switch kind {
	case db.TypeDate:
		value, err := rawAt[db.Date](vec, index, extent)
		if err != nil {
			return "", err
		}
		if !db.IsFiniteDate(*value) {
			return temporalInfinity(int64(db.DateMembers(value))), nil
		}
		return formatRawDate(*value), nil
	case db.TypeTimeTZ:
		value, err := rawAt[db.TimeTZ](vec, index, extent)
		if err != nil {
			return "", err
		}
		return formatRawZonedTime(*value)
	}
	// TIME and TIMESTAMP vectors use signed int64 counters in their stated unit.
	value, err := rawAt[int64](vec, index, extent)
	if err != nil {
		return "", err
	}
	switch kind {
	case db.TypeTime:
		return formatRawTime(*value, microsecondUnit)
	case db.TypeTimeNS:
		return formatRawTime(*value, nanosecondUnit)
	case db.TypeTimestampS:
		return formatRawTimestamp(*value, secondUnit, db.IsFiniteTimestampS(db.NewTimestampS(*value)), false)
	case db.TypeTimestampMS:
		return formatRawTimestamp(*value, millisecondUnit, db.IsFiniteTimestampMS(db.NewTimestampMS(*value)), false)
	case db.TypeTimestampNS, db.TypeTimestampTZNS:
		return formatRawTimestamp(*value, nanosecondUnit, db.IsFiniteTimestampNS(db.NewTimestampNS(*value)), kind == db.TypeTimestampTZNS)
	case db.TypeTimestamp, db.TypeTimestampTZ:
		return formatRawTimestamp(*value, microsecondUnit, db.IsFiniteTimestamp(db.NewTimestamp(*value)), kind == db.TypeTimestampTZ)
	default:
		return "", errRawShape
	}
}

func temporalInfinity(value int64) string {
	if value < 0 {
		return "-infinity"
	}
	return "infinity"
}

func formatRawDate(date db.Date) string {
	fields := db.FromDate(date)
	year, month, day := db.DateStructMembers(&fields)
	if year <= 0 {
		return fmt.Sprintf("%04d-%02d-%02d (BC)", 1-year, month, day)
	}
	return fmt.Sprintf("%04d-%02d-%02d", year, month, day)
}

func formatRawTimestamp(ticks int64, unit temporalUnit, finite, zoned bool) (string, error) {
	if !finite {
		return temporalInfinity(ticks), nil
	}
	perDay := secondsPerDay * unit.perSecond
	days, timeOfDay := ticks/perDay, ticks%perDay
	if timeOfDay < 0 {
		days--
		timeOfDay += perDay
	}
	if days <= math.MinInt32 || days >= math.MaxInt32 {
		return "", errRawShape
	}
	date := db.NewDate(int32(days))
	if !db.IsFiniteDate(date) {
		return "", errRawShape
	}
	clock, err := formatRawTime(timeOfDay, unit)
	if err != nil {
		return "", err
	}
	text := formatRawDate(date) + " " + clock
	// Zoned timestamps store an instant without the input's zone. Display UTC
	// so identical native values never depend on the viewer's local zone.
	if zoned {
		text += "+00"
	}
	return text, nil
}

func formatRawTime(ticks int64, unit temporalUnit) (string, error) {
	if ticks < 0 || ticks > secondsPerDay*unit.perSecond {
		return "", errRawShape
	}
	seconds, fraction := ticks/unit.perSecond, ticks%unit.perSecond
	text := fmt.Sprintf("%02d:%02d:%02d", seconds/3600, seconds/60%60, seconds%60)
	if fraction != 0 {
		text += "." + strings.TrimRight(fmt.Sprintf("%0*d", unit.precision, fraction), "0")
	}
	return text, nil
}

func formatRawZonedTime(value db.TimeTZ) (string, error) {
	fields := db.FromTimeTZ(value)
	clock, offset := db.TimeTZStructMembers(&fields)
	hours, minutes, seconds, micros := db.TimeStructMembers(&clock)
	if hours < 0 || hours > 24 || minutes < 0 || minutes >= 60 || seconds < 0 || seconds >= 60 ||
		micros < 0 || int64(micros) >= microsecondUnit.perSecond || offset <= -16*3600 || offset >= 16*3600 {
		return "", errRawShape
	}
	ticks := (int64(hours)*3600+int64(minutes)*60+int64(seconds))*microsecondUnit.perSecond + int64(micros)
	text, err := formatRawTime(ticks, microsecondUnit)
	if err != nil {
		return "", err
	}
	sign := "+"
	if offset < 0 {
		sign, offset = "-", -offset
	}
	text += fmt.Sprintf("%s%02d", sign, offset/3600)
	if offset%3600 != 0 {
		text += fmt.Sprintf(":%02d", offset/60%60)
	}
	if offset%60 != 0 {
		text += fmt.Sprintf(":%02d", offset%60)
	}
	return text, nil
}
