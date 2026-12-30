package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/p4gefau1t/trojan-go/config"
	"github.com/p4gefau1t/trojan-go/internal/trafficstats"
	"github.com/p4gefau1t/trojan-go/statistic/memory"
)

// TestStableIdentityAndRetry 验证密码替换、旧连接尾流、失败重试和最后刷新。
func TestStableIdentityAndRetry(t *testing.T) {
	dsn := os.Getenv("TRAFFIC_TEST_DSN")
	if dsn == "" {
		t.Skip("需要本地 TRAFFIC_TEST_DSN")
	}
	admin, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	name := fmt.Sprintf("traffic_auth_%d", time.Now().UnixNano())
	if _, err = admin.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec("DROP DATABASE " + name)
	db, err := sql.Open("mysql", dsn+name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`CREATE TABLE users(id INT PRIMARY KEY,password VARCHAR(56),quota BIGINT,upload BIGINT UNSIGNED DEFAULT 0,download BIGINT UNSIGNED DEFAULT 0) ENGINE=InnoDB`); err != nil {
		t.Fatal(err)
	}
	db.Exec(`INSERT INTO users(id,password,quota) VALUES(1,'old',-1),(2,'second',-1)`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx = config.WithConfig(ctx, memory.Name, &memory.Config{})
	mem, _ := memory.NewAuthenticator(ctx)
	store := trafficstats.Store{DB: db}
	if err = store.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err = store.StartCollection(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	writer, _ := trafficstats.NewWriterID()
	a := &Authenticator{Authenticator: mem.(*memory.Authenticator), db: db, store: store, ctx: ctx, cancel: cancel, done: make(chan struct{}), writer: writer, bindings: map[string]uint64{}}
	if err = a.refresh(ctx); err != nil {
		t.Fatal(err)
	}
	_, old := a.AuthUser("old")
	old.AddTraffic(3, 5)
	db.Exec(`UPDATE users SET password='new' WHERE id=1`)
	if err = a.refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if valid, _ := a.AuthUser("old"); valid {
		t.Fatal("旧认证仍有效")
	}
	_, fresh := a.AuthUser("new")
	fresh.AddTraffic(7, 11)
	old.AddTraffic(13, 17)
	// 用户 2 复用旧凭据时，旧连接也必须继续归属用户 1。
	db.Exec(`UPDATE users SET password='old' WHERE id=2`)
	if err = a.refresh(ctx); err != nil {
		t.Fatal(err)
	}
	_, second := a.AuthUser("old")
	second.AddTraffic(19, 23)
	old.AddTraffic(29, 31)
	db.Exec(`CREATE TRIGGER fail_stats BEFORE INSERT ON trojan_traffic_minute FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='rollback'`)
	if err = a.flush(ctx); err == nil || len(a.pending) == 0 {
		t.Fatal("失败批次未保留")
	}
	db.Exec(`DROP TRIGGER fail_stats`)
	if err = a.flush(ctx); err != nil {
		t.Fatal(err)
	}
	var up, down uint64
	db.QueryRow(`SELECT upload,download FROM users WHERE id=1`).Scan(&up, &down)
	if up != 64 || down != 52 {
		t.Fatal("用户1归属错误", up, down)
	}
	db.QueryRow(`SELECT upload,download FROM users WHERE id=2`).Scan(&up, &down)
	if up != 23 || down != 19 {
		t.Fatal("用户2归属错误", up, down)
	}
	// Close 必须提交刚收到的增量；不再运行后台循环时用已关闭通道模拟退出。
	fresh.AddTraffic(37, 41)
	close(a.done)
	if err = a.Close(); err != nil {
		t.Fatal(err)
	}
	verify, _ := sql.Open("mysql", dsn+name)
	defer verify.Close()
	verify.QueryRow(`SELECT upload,download FROM users WHERE id=1`).Scan(&up, &down)
	if up != 105 || down != 89 {
		t.Fatal("关闭未刷新", up, down)
	}
}
