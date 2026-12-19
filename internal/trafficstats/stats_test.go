package trafficstats

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"reflect"
	"sync"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
)

// TestCalendarAndPlan 验证月末、闰年、北京时间和全年查询的无重叠分段。
func TestCalendarAndPlan(t *testing.T) {
	now := time.Date(2024, 5, 31, 12, 34, 0, 0, time.FixedZone("CN", 28800))
	period, err := ParseRange("3m", now)
	if err != nil {
		t.Fatal(err)
	}
	if got := time.Unix(period.From, 0).In(now.Location()).Format("2006-01-02"); got != "2024-02-29" {
		t.Fatal(got)
	}
	leap, _ := ParseRange("1y", time.Date(2024, 2, 29, 12, 0, 0, 0, now.Location()))
	if time.Unix(leap.From, 0).In(now.Location()).Day() != 28 {
		t.Fatal("闰年回推日期错误")
	}
	year, _ := ParseRange("1y", now)
	from := year.From + 23*60
	to := year.To
	segments := Plan(from, to, 86400)
	cursor := from
	count := int64(0)
	for _, s := range segments {
		if s.From != cursor || Bucket(s.From, s.Grain) != s.From || s.To%s.Grain != Bucket(s.To, s.Grain)%s.Grain {
			t.Fatalf("片段错误：%+v", s)
		}
		count += (s.To - s.From) / s.Grain
		cursor = s.To
	}
	if cursor != to || count > 550 {
		t.Fatalf("全年读取记录上限过大：%d %+v", count, segments)
	}
	if _, err := ParseRange("invalid", now); err == nil {
		t.Fatal("接受了非法范围")
	}
}

// TestRecorderSparseConcurrent 验证并发采集和清空期间不会丢失增量，零流量不产生记录。
func TestRecorderSparseConcurrent(t *testing.T) {
	var recorder Recorder
	at := time.Unix(1700000040, 0)
	recorder.Add(1, at, 0, 0)
	if len(recorder.Drain()) != 0 {
		t.Fatal("写入零流量")
	}
	var wg sync.WaitGroup
	wg.Add(8)
	for i := 0; i < 8; i++ {
		go func() {
			defer wg.Done()
			for j := 0; j < 1000; j++ {
				recorder.Add(42, at, 2, 3)
			}
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	var upload, download uint64
	for {
		for _, p := range recorder.Drain() {
			upload += p.Upload
			download += p.Download
		}
		select {
		case <-done:
			for _, p := range recorder.Drain() {
				upload += p.Upload
				download += p.Download
			}
			if upload != 16000 || download != 24000 {
				t.Fatalf("%d %d", upload, download)
			}
			return
		default:
		}
	}
}

// testStore 创建随机独立测试库；未显式提供测试服务器时跳过真实数据库测试。
func testStore(t *testing.T) Store {
	t.Helper()
	dsn := os.Getenv("TRAFFIC_TEST_DSN")
	if dsn == "" {
		t.Skip("需要 TRAFFIC_TEST_DSN 指向可建临时库的本地测试服务器")
	}
	admin, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	name := fmt.Sprintf("traffic_test_%d", time.Now().UnixNano())
	if _, err = admin.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("mysql", dsn+name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close(); admin.Exec("DROP DATABASE " + name) })
	_, err = db.Exec(`CREATE TABLE users(id INT UNSIGNED PRIMARY KEY, password CHAR(56),upload BIGINT UNSIGNED NOT NULL DEFAULT 0,download BIGINT UNSIGNED NOT NULL DEFAULT 0,quota BIGINT NOT NULL DEFAULT -1) ENGINE=InnoDB`)
	if err != nil {
		t.Fatal(err)
	}
	store := Store{DB: db}
	if err = store.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	return store
}

// TestMySQLTransactionsArchivesRetention 在真实 MySQL 验证幂等、回滚、归档边界及保存策略。
func TestMySQLTransactionsArchivesRetention(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 19, 14, 22, 0, 0, time.FixedZone("CN", 28800))
	exec := func(q string, args ...interface{}) {
		t.Helper()
		if _, err := store.DB.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO users(id,password,upload,download) VALUES(1,'old',100,200),(2,'other',3,4)`)
	writer, _ := NewWriterID()
	start := now.AddDate(0, 0, -10).Unix() + 180
	if err := store.StartCollection(ctx, time.Unix(start, 0)); err != nil {
		t.Fatal(err)
	}
	rows := []Point{{UserID: 1, Start: Bucket(start, 60), Upload: 7, Download: 11}, {UserID: 1, Start: Bucket(start+3600, 60), Upload: 13, Download: 17}, {UserID: 1, Start: Bucket(now.AddDate(0, 0, -2).Unix(), 60), Upload: 19, Download: 23}, {UserID: 2, Start: Bucket(now.Unix(), 60), Upload: 29, Download: 31}}
	if err := store.WriteBatch(ctx, writer, 1, rows, now); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteBatch(ctx, writer, 1, rows, now); err != nil {
		t.Fatal(err)
	}
	var up, down uint64
	store.DB.QueryRow(`SELECT upload,download FROM users WHERE id=1`).Scan(&up, &down)
	if up != 139 || down != 251 {
		t.Fatalf("重复累计：%d %d", up, down)
	}
	// 强制某汇总写入失败，累计量及较早写入的分钟、小时表必须一起回滚。
	exec(`CREATE TRIGGER fail_day BEFORE INSERT ON trojan_traffic_day FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='test rollback'`)
	failed := []Point{{UserID: 1, Start: Bucket(now.Unix(), 60), Upload: 1000, Download: 2000}}
	if err := store.WriteBatch(ctx, writer, 2, failed, now); err == nil {
		t.Fatal("未触发写入失败")
	}
	store.DB.QueryRow(`SELECT upload,download FROM users WHERE id=1`).Scan(&up, &down)
	if up != 139 || down != 251 {
		t.Fatal("累计量未回滚")
	}
	exec(`DROP TRIGGER fail_day`)
	if err := store.WriteBatch(ctx, writer, 2, failed, now); err != nil {
		t.Fatal(err)
	}
	// 归档结果与原始分钟结果的各显示桶逐一比较，覆盖首尾不完整小时和天。
	from := Bucket(start, 60)
	to := Bucket(now.Unix(), 60) + 60
	for _, grain := range []int64{3600, 86400} {
		actual, err := store.Series(ctx, 1, from, to, grain)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := store.Series(ctx, 1, from, to, 60)
		if err != nil {
			t.Fatal(err)
		}
		expected := map[int64]Point{}
		for _, p := range raw {
			b := Bucket(p.Start, grain)
			v := expected[b]
			v.UserID = 1
			v.Start = b
			v.Upload += p.Upload
			v.Download += p.Download
			expected[b] = v
		}
		for _, p := range actual {
			if p != expected[p.Start] {
				t.Fatalf("归档错误：%+v %+v", p, expected[p.Start])
			}
			delete(expected, p.Start)
		}
		if len(expected) != 0 {
			t.Fatal("归档遗漏", expected)
		}
	}
	// 非零分钟游标分页不能重叠。
	page, more, err := store.Minutes(ctx, 1, from, to, 0, 2)
	if err != nil || !more || len(page) != 2 {
		t.Fatalf("分页失败：%v %+v", err, page)
	}
	next, _, err := store.Minutes(ctx, 1, from, to, page[1].Start, 2)
	if err != nil || len(next) != 2 || next[0].Start >= page[1].Start {
		t.Fatal("游标分页重叠")
	}
	cfg, _ := store.Settings(ctx)
	if cfg.Days != 365 {
		t.Fatal("默认保存期错误")
	}
	cfg, err = store.SaveSettings(ctx, 1, cfg.Version, now)
	if err != nil {
		t.Fatal(err)
	}
	watermark := cfg.Purged
	if _, err = store.SaveSettings(ctx, 2, cfg.Version-1, now); err != ErrConflict {
		t.Fatal("未阻止并发覆盖", err)
	}
	cfg, err = store.SaveSettings(ctx, 730, cfg.Version, now)
	if err != nil || cfg.Purged != watermark {
		t.Fatal("延长保存期恢复了历史水位", err)
	}
	if _, err = store.Cleanup(ctx, now, 10); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"minute", "hour", "day"} {
		var count int
		store.DB.QueryRow("SELECT COUNT(*) FROM trojan_traffic_"+table+" WHERE bucket_start<?", watermark).Scan(&count)
		if count != 0 {
			t.Fatal("未清理过期数据", table)
		}
	}
	store.DB.QueryRow(`SELECT upload,download FROM users WHERE id=1`).Scan(&up, &down)
	if up != 1139 || down != 2251 {
		t.Fatal("清理改变了累计量", up, down)
	}
	// 改密码后仍用同一数据库 ID，零流量不新增任何历史记录。
	exec(`UPDATE users SET password='new' WHERE id=1`)
	var before, after int
	store.DB.QueryRow(`SELECT COUNT(*) FROM trojan_traffic_minute`).Scan(&before)
	if err = store.WriteBatch(ctx, writer, 3, []Point{{UserID: 1, Start: to}}, now); err != nil {
		t.Fatal(err)
	}
	store.DB.QueryRow(`SELECT COUNT(*) FROM trojan_traffic_minute`).Scan(&after)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("零流量写入历史")
	}
}
