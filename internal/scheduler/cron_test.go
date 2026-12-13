package scheduler

import (
	"testing"
	"time"
)

func mustTime(t *testing.T, layout, value string, loc *time.Location) time.Time {
	t.Helper()
	ts, err := time.ParseInLocation(layout, value, loc)
	if err != nil {
		t.Fatalf("parse %q: %v", value, err)
	}
	return ts
}

// TestCronBasics：步长、列表、范围与"下一分钟"边界。
func TestCronBasics(t *testing.T) {
	loc := time.UTC
	cases := []struct {
		expr, from, want string
	}{
		{"*/15 * * * *", "2026-12-12 10:07:00", "2026-12-12 10:15:00"},
		{"0,30 * * * *", "2026-12-12 10:07:00", "2026-12-12 10:30:00"},
		{"0 9-17/4 * * *", "2026-12-12 10:00:00", "2026-12-12 13:00:00"},
		{"0 9 * * *", "2026-12-12 09:00:00", "2026-12-13 09:00:00"}, // from 不含自身
		{"30 8 * * *", "2026-12-12 10:00:00", "2026-12-13 08:30:00"},
	}
	for _, c := range cases {
		got, err := NextCronAfter(c.expr, mustTime(t, "2006-01-02 15:04:05", c.from, loc), loc)
		if err != nil {
			t.Fatalf("NextCronAfter(%q): %v", c.expr, err)
		}
		if want := mustTime(t, "2006-01-02 15:04:05", c.want, loc); !got.Equal(want) {
			t.Errorf("NextCronAfter(%q, %s) = %s, want %s", c.expr, c.from, got, want)
		}
	}
}

// TestCronWeekdayAndNames：工作日 9 点跳过周末；星期名/月份名可用；7 = 周日。
func TestCronWeekdayAndNames(t *testing.T) {
	loc := time.UTC
	// 2026-12-12 是周六 → 下一次工作日 9 点是周一 12-14。
	got, err := NextCronAfter("0 9 * * 1-5", mustTime(t, "2006-01-02 15:04:05", "2026-12-12 10:00:00", loc), loc)
	if err != nil {
		t.Fatalf("weekday: %v", err)
	}
	if want := mustTime(t, "2006-01-02 15:04:05", "2026-12-14 09:00:00", loc); !got.Equal(want) {
		t.Errorf("weekday cron = %s, want %s", got, want)
	}

	// 名字与数字等价：mon == 1、jan == 1。限定了月份，所以从 12 月起算
	// 下一次是 2027 年 1 月的第一个周一（1 月 4 日）。
	gotName, err := NextCronAfter("0 9 * jan mon", mustTime(t, "2006-01-02 15:04:05", "2026-12-12 10:00:00", loc), loc)
	if err != nil {
		t.Fatalf("names: %v", err)
	}
	gotNum, err := NextCronAfter("0 9 * 1 1", mustTime(t, "2006-01-02 15:04:05", "2026-12-12 10:00:00", loc), loc)
	if err != nil {
		t.Fatalf("numeric: %v", err)
	}
	if !gotName.Equal(gotNum) {
		t.Errorf("named cron = %s, numeric = %s（应等价）", gotName, gotNum)
	}
	if want := mustTime(t, "2006-01-02 15:04:05", "2027-01-04 09:00:00", loc); !gotName.Equal(want) {
		t.Errorf("named cron = %s, want %s", gotName, want)
	}

	// 7 与 0 都指周日：2026-12-13 是周日。
	for _, expr := range []string{"0 12 * * 0", "0 12 * * 7"} {
		got, err := NextCronAfter(expr, mustTime(t, "2006-01-02 15:04:05", "2026-12-12 10:00:00", loc), loc)
		if err != nil {
			t.Fatalf("%s: %v", expr, err)
		}
		if want := mustTime(t, "2006-01-02 15:04:05", "2026-12-13 12:00:00", loc); !got.Equal(want) {
			t.Errorf("%s = %s, want %s", expr, got, want)
		}
	}
}

// TestCronDomDowOr：日与周都被限定时取"或"（Vixie cron 语义）。
func TestCronDomDowOr(t *testing.T) {
	loc := time.UTC
	// 2026-12-15 是周二、不是 1 号：只有限定日段时不该触发，
	// 但周段也限定了，所以 12-15（周二）要触发。
	got, err := NextCronAfter("0 0 1 * 2", mustTime(t, "2006-01-02 15:04:05", "2026-12-12 00:00:00", loc), loc)
	if err != nil {
		t.Fatalf("dom/dow: %v", err)
	}
	if want := mustTime(t, "2006-01-02 15:04:05", "2026-12-15 00:00:00", loc); !got.Equal(want) {
		t.Errorf("dom/dow OR = %s, want %s", got, want)
	}

	// 只限定日段：下一个 1 号是 2027-01-01。
	got, err = NextCronAfter("0 0 1 * *", mustTime(t, "2006-01-02 15:04:05", "2026-12-12 00:00:00", loc), loc)
	if err != nil {
		t.Fatalf("dom only: %v", err)
	}
	if want := mustTime(t, "2006-01-02 15:04:05", "2027-01-01 00:00:00", loc); !got.Equal(want) {
		t.Errorf("dom only = %s, want %s", got, want)
	}
}

// TestCronLeapDay：最稀疏的合法表达式（2 月 29 日）也要能算出下一次。
func TestCronLeapDay(t *testing.T) {
	loc := time.UTC
	got, err := NextCronAfter("0 0 29 2 *", mustTime(t, "2006-01-02 15:04:05", "2026-03-01 00:00:00", loc), loc)
	if err != nil {
		t.Fatalf("leap: %v", err)
	}
	if want := mustTime(t, "2006-01-02 15:04:05", "2028-02-29 00:00:00", loc); !got.Equal(want) {
		t.Errorf("leap cron = %s, want %s", got, want)
	}
}

// TestCronRejectsBadExpressions：段数、步长、范围与取值都要报错，
// 而不是静默算出一个错的时刻。
func TestCronRejectsBadExpressions(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	for _, expr := range []string{
		"", "* * * *", "* * * * * *", "60 * * * *", "* 24 * * *",
		"* * 0 * *", "* * * 13 *", "* * * * 8", "*/0 * * * *", "5-1 * * * *",
		"a * * * *", "0 9 * * ,",
	} {
		if _, err := NextCronAfter(expr, now, time.UTC); err == nil {
			t.Errorf("NextCronAfter(%q) 应报错", expr)
		}
	}
}

// TestNextRunAfterInTimezone：cron/daily 按指定时区的墙上时间求值。
func TestNextRunAfterInTimezone(t *testing.T) {
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	// 2026-12-12 00:30 UTC = 上海 08:30 → 下一次上海 9 点 = 01:00 UTC。
	from := time.Date(2026, 12, 12, 0, 30, 0, 0, time.UTC)
	got, err := NextRunAfterIn("cron:0 9 * * *", from, shanghai)
	if err != nil {
		t.Fatalf("NextRunAfterIn: %v", err)
	}
	if want := time.Date(2026, 12, 12, 1, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("cron in Asia/Shanghai = %s, want %s", got, want)
	}
	if got.Location().String() != "Asia/Shanghai" {
		t.Errorf("返回时刻的时区 = %s, want Asia/Shanghai（调用方按本地墙上时间展示）", got.Location())
	}

	// daily 同样按时区。
	got, err = NextRunAfterIn("daily:09:00", from, shanghai)
	if err != nil {
		t.Fatalf("daily in tz: %v", err)
	}
	if want := time.Date(2026, 12, 12, 1, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("daily in Asia/Shanghai = %s, want %s", got, want)
	}

	// every: 是相对语义，时区不影响。
	got, err = NextRunAfterIn("every:30m", from, shanghai)
	if err != nil {
		t.Fatalf("every in tz: %v", err)
	}
	if want := from.Add(30 * time.Minute); !got.Equal(want) {
		t.Errorf("every:30m = %s, want %s", got, want)
	}

	// DescribeSchedule 认得 cron。
	if d := DescribeSchedule("cron:0 9 * * 1-5"); d != "cron 0 9 * * 1-5" {
		t.Errorf("DescribeSchedule = %q", d)
	}
}
