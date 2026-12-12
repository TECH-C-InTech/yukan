package summary

import "time"

var jst = time.FixedZone("JST", 9*60*60)

const editionHour = 19

// Edition は1回分の夕刊が対象にする期間を表す。
type Edition struct {
	Start time.Time
	End   time.Time
}

// EditionAt は now の時点で直近に過ぎた 19:00 (JST) を締めとする夕刊を返す。
func EditionAt(now time.Time, lookback time.Duration) Edition {
	local := now.In(jst)
	end := time.Date(local.Year(), local.Month(), local.Day(), editionHour, 0, 0, 0, jst)
	if local.Before(end) {
		end = end.AddDate(0, 0, -1)
	}
	return Edition{Start: end.Add(-lookback), End: end}
}

// Date は夕刊の日付 (JST) を YYYY-MM-DD で返す。
func (e Edition) Date() string {
	return e.End.In(jst).Format("2006-01-02")
}

// Contains は t が対象期間 (Start 以上 End 未満) に入るかを返す。
func (e Edition) Contains(t time.Time) bool {
	return !t.Before(e.Start) && t.Before(e.End)
}
