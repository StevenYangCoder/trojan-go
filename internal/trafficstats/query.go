package trafficstats

import (
	"context"
	"fmt"
	"sort"
	"time"
)

// Segment 是只覆盖完整桶的查询片段，片段间不重叠。
type Segment struct {
	// Grain 是该片段读取的物化汇总粒度。
	Grain int64
	// From 包含起点。
	From int64
	// To 不包含终点。
	To int64
}

// Plan 用日表覆盖完整天、小时表覆盖完整小时，边界回到分钟表。
func Plan(from, to, maxGrain int64) []Segment {
	if from >= to {
		return nil
	}
	if maxGrain <= 60 {
		return []Segment{{Grain: 60, From: from, To: to}}
	}
	grain := int64(3600)
	if maxGrain >= 86400 {
		grain = 86400
	}
	first := Bucket(from, grain)
	if first < from {
		first += grain
	}
	last := Bucket(to, grain)
	lower := int64(60)
	if grain == 86400 {
		lower = 3600
	}
	if first >= last {
		return Plan(from, to, lower)
	}
	result := Plan(from, first, lower)
	result = append(result, Segment{Grain: grain, From: first, To: last})
	return append(result, Plan(last, to, lower)...)
}

// Range 是已经按北京时间解释的查询区间与推荐图表粒度。
type Range struct {
	// From 包含范围开始时刻。
	From int64 `json:"from"`
	// To 包含当前分钟已采集部分，使用分钟结束的排他边界。
	To int64 `json:"to"`
	// Grain 是图表建议显示粒度，不改变分钟明细保存粒度。
	Grain int64 `json:"grain_seconds"`
}

// ParseRange 统一日期口径；按日的范围包含今天，按月的范围按日历月回推。
func ParseRange(name string, now time.Time) (Range, error) {
	local := now.In(time.FixedZone("Asia/Shanghai", 8*3600))
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, local.Location())
	from := today
	grain := int64(3600)
	switch name {
	case "today":
		grain = 60
	case "7d":
		from = today.AddDate(0, 0, -6)
	case "15d":
		from = today.AddDate(0, 0, -14)
	case "30d":
		from = today.AddDate(0, 0, -29)
	case "3m":
		from = calendarBefore(today, 3)
		grain = 86400
	case "6m":
		from = calendarBefore(today, 6)
		grain = 86400
	case "1y":
		from = calendarBefore(today, 12)
		grain = 86400
	default:
		return Range{}, fmt.Errorf("不支持的统计时间范围")
	}
	return Range{From: from.Unix(), To: Bucket(now.Unix(), 60) + 60, Grain: grain}, nil
}

// Series 使用预汇总读取范围，不对整年分钟记录执行全表汇总。
func (s Store) Series(ctx context.Context, userID uint64, from, to, grain int64) ([]Point, error) {
	points := make(map[int64]Point)
	for _, segment := range Plan(from, to, grain) {
		rows, err := s.DB.QueryContext(ctx, `SELECT bucket_start,upload_bytes,download_bytes FROM `+tableFor(segment.Grain)+` WHERE user_id=? AND bucket_start>=? AND bucket_start<? ORDER BY bucket_start`, userID, segment.From, segment.To)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var p Point
			if err = rows.Scan(&p.Start, &p.Upload, &p.Download); err != nil {
				rows.Close()
				return nil, err
			}
			start := Bucket(p.Start, grain)
			value := points[start]
			value.UserID = userID
			value.Start = start
			value.Upload += p.Upload
			value.Download += p.Download
			points[start] = value
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	result := make([]Point, 0, len(points))
	for _, p := range points {
		result = append(result, p)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Start < result[j].Start })
	return result, nil
}

// Minutes 用主键游标分页读取非零分钟，不执行昂贵的 OFFSET 或全量 COUNT。
func (s Store) Minutes(ctx context.Context, userID uint64, from, to, cursor int64, limit int) ([]Point, bool, error) {
	if limit < 1 || limit > 200 {
		return nil, false, fmt.Errorf("分页大小必须为 1 至 200")
	}
	if cursor > 0 && cursor < to {
		to = cursor
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT bucket_start,upload_bytes,download_bytes FROM trojan_traffic_minute WHERE user_id=? AND bucket_start>=? AND bucket_start<? ORDER BY bucket_start DESC LIMIT ?`, userID, from, to, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	result := make([]Point, 0, limit+1)
	for rows.Next() {
		p := Point{UserID: userID}
		if err = rows.Scan(&p.Start, &p.Upload, &p.Download); err != nil {
			return nil, false, err
		}
		result = append(result, p)
	}
	if err = rows.Err(); err != nil {
		return nil, false, err
	}
	more := len(result) > limit
	if more {
		result = result[:limit]
	}
	return result, more, nil
}

// calendarBefore 回推日历月，并将月末日期限制在目标月份的有效天数内。
func calendarBefore(day time.Time, months int) time.Time {
	first := time.Date(day.Year(), day.Month(), 1, 0, 0, 0, 0, day.Location()).AddDate(0, -months, 0)
	last := first.AddDate(0, 1, -1).Day()
	n := day.Day()
	if n > last {
		n = last
	}
	return first.AddDate(0, 0, n-1)
}
