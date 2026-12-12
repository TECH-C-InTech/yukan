package summary

import (
	"testing"
	"time"
)

func TestEditionAt(t *testing.T) {
	tests := []struct {
		name      string
		now       time.Time
		wantDate  string
		wantStart time.Time
		wantEnd   time.Time
	}{
		{
			name:      "ちょうど 19:00 は当日の夕刊",
			now:       time.Date(2026, 12, 12, 19, 0, 0, 0, jst),
			wantDate:  "2026-12-12",
			wantStart: time.Date(2026, 12, 11, 19, 0, 0, 0, jst),
			wantEnd:   time.Date(2026, 12, 12, 19, 0, 0, 0, jst),
		},
		{
			name:      "19:00 の直前は前日の夕刊",
			now:       time.Date(2026, 12, 12, 18, 59, 59, 0, jst),
			wantDate:  "2026-12-11",
			wantStart: time.Date(2026, 12, 10, 19, 0, 0, 0, jst),
			wantEnd:   time.Date(2026, 12, 11, 19, 0, 0, 0, jst),
		},
		{
			name:      "22:55 の再起動も当日の夕刊",
			now:       time.Date(2026, 12, 12, 22, 55, 0, 0, jst),
			wantDate:  "2026-12-12",
			wantStart: time.Date(2026, 12, 11, 19, 0, 0, 0, jst),
			wantEnd:   time.Date(2026, 12, 12, 19, 0, 0, 0, jst),
		},
		{
			name:      "日付が変わった後は前日の夕刊",
			now:       time.Date(2026, 12, 13, 0, 30, 0, 0, jst),
			wantDate:  "2026-12-12",
			wantStart: time.Date(2026, 12, 11, 19, 0, 0, 0, jst),
			wantEnd:   time.Date(2026, 12, 12, 19, 0, 0, 0, jst),
		},
		{
			name:      "UTC で渡しても JST で判定する",
			now:       time.Date(2026, 12, 12, 10, 0, 1, 0, time.UTC),
			wantDate:  "2026-12-12",
			wantStart: time.Date(2026, 12, 11, 19, 0, 0, 0, jst),
			wantEnd:   time.Date(2026, 12, 12, 19, 0, 0, 0, jst),
		},
		{
			name:      "月初の 19:00 より前は前月末の夕刊",
			now:       time.Date(2027, 1, 1, 9, 0, 0, 0, jst),
			wantDate:  "2026-12-31",
			wantStart: time.Date(2026, 12, 30, 19, 0, 0, 0, jst),
			wantEnd:   time.Date(2026, 12, 31, 19, 0, 0, 0, jst),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := EditionAt(tt.now, 24*time.Hour)
			if got.Date() != tt.wantDate {
				t.Errorf("Date = %s, want %s", got.Date(), tt.wantDate)
			}
			if !got.Start.Equal(tt.wantStart) || !got.End.Equal(tt.wantEnd) {
				t.Errorf("window = [%s, %s), want [%s, %s)", got.Start, got.End, tt.wantStart, tt.wantEnd)
			}
		})
	}
}

func TestEditionAtUsesLookback(t *testing.T) {
	got := EditionAt(time.Date(2026, 12, 12, 20, 0, 0, 0, jst), 48*time.Hour)
	want := time.Date(2026, 12, 10, 19, 0, 0, 0, jst)
	if !got.Start.Equal(want) {
		t.Errorf("Start = %s, want %s", got.Start, want)
	}
}

func TestEditionContains(t *testing.T) {
	e := EditionAt(time.Date(2026, 12, 12, 20, 0, 0, 0, jst), 24*time.Hour)
	tests := []struct {
		name string
		t    time.Time
		want bool
	}{
		{"開始ちょうどは含む", e.Start, true},
		{"開始の直前は含まない", e.Start.Add(-time.Nanosecond), false},
		{"終了の直前は含む", e.End.Add(-time.Nanosecond), true},
		{"終了ちょうどは含まない", e.End, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := e.Contains(tt.t); got != tt.want {
				t.Errorf("Contains = %v, want %v", got, tt.want)
			}
		})
	}
}
