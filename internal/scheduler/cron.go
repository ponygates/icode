package scheduler

// cron 表达式支持（5 段：分 时 日 月 周）。
//
// 为什么自己写而不是引库：仓库里已经有 every:/daily:/rrule: 三种写法，
// 再引一个 cron 依赖只为一个"工作日 9 点"的能力买单；而 cron 的语义
// （列表、范围、步长、DOM/DOW 或关系）用一百多行就能完整实现并测透。
//
// 时区：cron 说的是"墙上时间"，必须能在指定时区里求值。Windows 上没有
// /usr/share/zoneinfo，不嵌入 tzdata 的话 time.LoadLocation 直接失败，
// 时区就成了摆设——所以这里 blank import time/tzdata。

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	_ "time/tzdata"
)

// cronField 是一个解析后的 cron 段：它匹配哪些取值。
type cronField struct {
	min, max int
	set      map[int]bool
}

func (f cronField) match(v int) bool { return f.set[v] }

// cronSpec 是一条解析后的 cron 表达式。
type cronSpec struct {
	minute, hour, dom, month, dow cronField
	// domRestricted/dowRestricted 记录该段是否写了具体值（不是 *）。
	// Vixie cron 语义：日与周都被限定时，两者满足其一即触发。
	domRestricted, dowRestricted bool
}

var cronMonthNames = map[string]int{
	"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
	"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
}

var cronDowNames = map[string]int{
	"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6,
}

// cronValue 解析单个取值：数字或三字母名字（月份/星期）。
func cronValue(s string, names map[string]int) (int, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if v, ok := names[s]; ok {
		return v, nil
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("无法解析 cron 取值 %q", s)
	}
	return v, nil
}

// parseCronField 解析一段：支持 *、a、a-b、a-b/n、*/n 与逗号列表。
// dow 段额外接受 7（= 周日），归一到 0。
func parseCronField(spec string, min, max int, names map[string]int) (cronField, error) {
	f := cronField{min: min, max: max, set: map[int]bool{}}
	if strings.TrimSpace(spec) == "" {
		return f, fmt.Errorf("cron 段为空")
	}
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(strings.ToLower(part))
		if part == "" {
			return f, fmt.Errorf("cron 列表里有空项")
		}
		step := 1
		if i := strings.Index(part, "/"); i >= 0 {
			n, err := strconv.Atoi(strings.TrimSpace(part[i+1:]))
			if err != nil || n <= 0 {
				return f, fmt.Errorf("cron 步长非法：%q", part)
			}
			step = n
			part = strings.TrimSpace(part[:i])
		}
		lo, hi := min, max
		if part != "*" {
			if i := strings.Index(part, "-"); i >= 0 {
				a, err1 := cronValue(part[:i], names)
				b, err2 := cronValue(part[i+1:], names)
				if err1 != nil || err2 != nil {
					return f, fmt.Errorf("cron 范围非法：%q", part)
				}
				lo, hi = a, b
			} else {
				v, err := cronValue(part, names)
				if err != nil {
					return f, err
				}
				lo, hi = v, v
			}
		}
		if lo < min || hi > max || lo > hi {
			return f, fmt.Errorf("cron 取值超出范围（%d-%d）：%q", min, max, spec)
		}
		for v := lo; v <= hi; v += step {
			key := v
			if min == 0 && max == 7 && key == 7 {
				key = 0 // 周日：cron 传统里 0 和 7 都指周日
			}
			f.set[key] = true
		}
	}
	if len(f.set) == 0 {
		return f, fmt.Errorf("cron 段 %q 不匹配任何取值", spec)
	}
	return f, nil
}

// parseCron 解析 5 段 cron 表达式（分 时 日 月 周）。
func parseCron(expr string) (*cronSpec, error) {
	fields := strings.Fields(strings.ToLower(strings.TrimSpace(expr)))
	if len(fields) != 5 {
		return nil, fmt.Errorf("cron 需要 5 段（分 时 日 月 周），得到 %d 段：%q", len(fields), expr)
	}
	c := &cronSpec{}
	var err error
	if c.minute, err = parseCronField(fields[0], 0, 59, nil); err != nil {
		return nil, fmt.Errorf("分钟段：%w", err)
	}
	if c.hour, err = parseCronField(fields[1], 0, 23, nil); err != nil {
		return nil, fmt.Errorf("小时段：%w", err)
	}
	if c.dom, err = parseCronField(fields[2], 1, 31, nil); err != nil {
		return nil, fmt.Errorf("日段：%w", err)
	}
	if c.month, err = parseCronField(fields[3], 1, 12, cronMonthNames); err != nil {
		return nil, fmt.Errorf("月段：%w", err)
	}
	if c.dow, err = parseCronField(fields[4], 0, 7, cronDowNames); err != nil {
		return nil, fmt.Errorf("周段：%w", err)
	}
	c.domRestricted = strings.TrimSpace(fields[2]) != "*"
	c.dowRestricted = strings.TrimSpace(fields[4]) != "*"
	return c, nil
}

// dayMatch 实现 Vixie cron 的日/周语义：两段都限定时取"或"。
func (c *cronSpec) dayMatch(t time.Time) bool {
	domOK, dowOK := c.dom.match(t.Day()), c.dow.match(int(t.Weekday()))
	switch {
	case c.domRestricted && c.dowRestricted:
		return domOK || dowOK
	case c.domRestricted:
		return domOK
	case c.dowRestricted:
		return dowOK
	default:
		return true
	}
}

// next 返回 from 之后（不含 from）的第一次触发时刻；4 年内没有则零值
// （足够覆盖闰年 2 月 29 这类最稀疏的合法表达式）。
func (c *cronSpec) next(from time.Time) time.Time {
	loc := from.Location()
	// 从下一分钟整点开始找，秒与纳秒一律丢弃——cron 的最小粒度是分钟。
	t := time.Date(from.Year(), from.Month(), from.Day(), from.Hour(), from.Minute(), 0, 0, loc).Add(time.Minute)
	limit := t.AddDate(4, 0, 0)
	for t.Before(limit) {
		if !c.month.match(int(t.Month())) {
			t = time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, loc).AddDate(0, 1, 0)
			continue
		}
		if !c.dayMatch(t) {
			t = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, 1)
			continue
		}
		if !c.hour.match(t.Hour()) {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), 0, 0, 0, loc).Add(time.Hour)
			continue
		}
		if !c.minute.match(t.Minute()) {
			t = t.Add(time.Minute)
			continue
		}
		return t
	}
	return time.Time{}
}

// NextCronAfter 计算 expr 在 from 之后的下一次触发时刻，按 loc 的墙上时间。
func NextCronAfter(expr string, from time.Time, loc *time.Location) (time.Time, error) {
	c, err := parseCron(expr)
	if err != nil {
		return time.Time{}, err
	}
	if loc == nil {
		loc = time.Local
	}
	next := c.next(from.In(loc))
	if next.IsZero() {
		return time.Time{}, fmt.Errorf("cron %q 在 4 年内没有下一次触发", expr)
	}
	return next, nil
}

// DescribeCron 给人看的 cron 渲染（面板/TUI 用）。
func DescribeCron(expr string) string {
	return "cron " + strings.Join(strings.Fields(expr), " ")
}
